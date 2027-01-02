package relay

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPickleKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pickle.key")
	first, err := pickleKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 32 {
		t.Errorf("generated %d bytes, want 32", len(first))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode %v, want 0600", mode)
	}
	again, err := pickleKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, first) {
		t.Error("read another key than it generated")
	}

	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pickleKey(path); err == nil || !strings.Contains(err.Error(), "holds 5 bytes") {
		t.Errorf("err = %v for a short key", err)
	}
}

// TestBearer checks that a request refused while the access token is renewed
// is sent again with the new one, and one refused otherwise isn't.
func TestBearer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		renew    bool
		status   int
		requests int32
	}{
		{name: "renewed", renew: true, status: http.StatusOK, requests: 2},
		{name: "not renewed", status: http.StatusUnauthorized, requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var token atomic.Pointer[string]
			var renewing sync.Mutex
			before, after := "before", "after"
			token.Store(&before)
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if body, err := io.ReadAll(r.Body); err != nil || string(body) != "body" {
					t.Errorf("body %q (%v), want %q", body, err, "body")
				}
				if r.Header.Get("Authorization") == "Bearer "+after {
					return
				}
				if tc.renew {
					// The renewal stores the new token after
					// the homeserver ends the one before.
					renewing.Lock()
					go func() {
						defer renewing.Unlock()
						time.Sleep(50 * time.Millisecond)
						token.Store(&after)
					}()
				}
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer srv.Close()

			cli := &http.Client{Transport: &bearer{token: &token, renewing: &renewing, next: http.DefaultTransport}}
			resp, err := cli.Post(srv.URL, "text/plain", strings.NewReader("body"))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.status || requests.Load() != tc.requests {
				t.Errorf("status %d after %d requests, want %d after %d", resp.StatusCode, requests.Load(), tc.status, tc.requests)
			}
		})
	}
}

// TestSendRefuses checks the requests the relay refuses before calling the
// homeserver.
func TestSendRefuses(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	for _, tc := range []struct {
		name    string
		method  string
		headers map[string]string
		body    string
		ready   chan struct{}
		status  int
	}{{
		name:   "GET",
		method: http.MethodGet,
		ready:  ready,
		status: http.StatusMethodNotAllowed,
	}, {
		name:    "cross-origin browser",
		method:  http.MethodPost,
		headers: map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"},
		body:    `{"room": "!a:example.org", "body": "hi"}`,
		ready:   ready,
		status:  http.StatusForbidden,
	}, {
		// A page on a domain rebound to loopback is same-origin.
		name:    "same-origin browser",
		method:  http.MethodPost,
		headers: map[string]string{"Origin": "http://rebound.example:8090"},
		body:    `{"room": "!a:example.org", "body": "hi"}`,
		ready:   ready,
		status:  http.StatusForbidden,
	}, {
		name:    "browser without Origin",
		method:  http.MethodPost,
		headers: map[string]string{"Sec-Fetch-Site": "same-origin"},
		body:    `{"room": "!a:example.org", "body": "hi"}`,
		ready:   ready,
		status:  http.StatusForbidden,
	}, {
		name:   "not synced",
		method: http.MethodPost,
		body:   `{"room": "!a:example.org", "body": "hi"}`,
		ready:  make(chan struct{}),
		status: http.StatusServiceUnavailable,
	}, {
		name:   "not JSON",
		method: http.MethodPost,
		body:   "hi",
		ready:  ready,
		status: http.StatusBadRequest,
	}, {
		name:   "unknown field",
		method: http.MethodPost,
		body:   `{"room": "!a:example.org", "body": "hi", "format": "html"}`,
		ready:  ready,
		status: http.StatusBadRequest,
	}, {
		name:   "empty body",
		method: http.MethodPost,
		body:   `{"room": "!a:example.org"}`,
		ready:  ready,
		status: http.StatusBadRequest,
	}, {
		name:   "user as room",
		method: http.MethodPost,
		body:   `{"room": "@phil:example.org", "body": "hi"}`,
		ready:  ready,
		status: http.StatusBadRequest,
	}, {
		name:   "too large",
		method: http.MethodPost,
		body:   `{"room": "!a:example.org", "body": "` + strings.Repeat("a", maxSend) + `"}`,
		ready:  ready,
		status: http.StatusBadRequest,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Relay{ready: tc.ready}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body))
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			r.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
		})
	}
}
