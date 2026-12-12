package jellyfinsso

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hangar/internal/jellyfin"
)

// received is what the fake Jellyfin got.
type received struct {
	Authorization string
	EmbyToken     string
	Query         string
	Host          string
	ForwardedFor  string
}

// echo is a fake Jellyfin answering with what it received.
func echo(t *testing.T) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(received{
			Authorization: r.Header.Get("Authorization"),
			EmbyToken:     r.Header.Get("X-Emby-Token"),
			Query:         r.URL.RawQuery,
			Host:          r.Host,
			ForwardedFor:  r.Header.Get("X-Forwarded-For"),
		})
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

func TestProxy(t *testing.T) {
	ctx := context.Background()
	s, c := openStore(t)
	session := newSession(t, s, Browser)
	token, err := s.IssueToken(ctx, session.ID, 8*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := s.IssueToken(ctx, session.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	p := NewProxy(echo(t), NewApps(s, nil))

	web := jellyfin.Device{Client: "Jellyfin Web", Name: "Firefox Nightly", ID: "browser-says", Version: "10.11.1"}
	for _, tc := range []struct {
		name    string
		url     string
		headers map[string]string
		want    received
	}{{
		name:    "a jellyfin-sso token in authorization",
		url:     "/Users/Me",
		headers: map[string]string{"Authorization": web.Header(token)},
		// The session's device ID, the client's name and version.
		want: received{Authorization: jellyfin.Device{Client: "Jellyfin Web", Name: "Firefox Nightly", ID: "dev1", Version: "10.11.1"}.Header("real")},
	}, {
		name: "a jellyfin-sso token in the query",
		url:  "/Videos/1/stream?static=true&ApiKey=" + token,
		want: received{Authorization: session.Device.Header("real"), Query: "static=true&ApiKey=real"},
	}, {
		name:    "a jellyfin-sso token in a legacy header",
		url:     "/Users/Me",
		headers: map[string]string{"X-Emby-Token": token},
		want:    received{Authorization: session.Device.Header("real")},
	}, {
		name:    "a Jellyfin token",
		url:     "/Users/Me?api_key=real",
		headers: map[string]string{"Authorization": web.Header("real"), "X-Emby-Token": "real"},
		want:    received{Authorization: web.Header("")},
	}, {
		name:    "an expired jellyfin-sso token",
		url:     "/Users/Me",
		headers: map[string]string{"Authorization": web.Header(expired)},
		want:    received{Authorization: web.Header("")},
	}, {
		name: "a jellyfin-sso token twice",
		url:  "/Users/Me?ApiKey=" + token + "&ApiKey=" + token,
		want: received{},
	}, {
		name: "anonymous",
		url:  "/System/Info/Public",
		want: received{},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://jellyfin.example.com"+tc.url, nil)
			r.Header.Set("X-Forwarded-For", "203.0.113.7")
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			var got received
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			tc.want.Host = "jellyfin.example.com"
			tc.want.ForwardedFor = "203.0.113.7"
			if got != tc.want {
				t.Errorf("Jellyfin received %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestProxyAddsScript(t *testing.T) {
	const page = `<!DOCTYPE html><html><head><title>Jellyfin</title></head><body></body></html>`
	const headless = `<html><body></body></html>`
	// Like Jellyfin, it compresses what it can, and lets a browser keep its
	// copy.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Etag", `"abc"`)
		if r.Header.Get("If-None-Match") == `"abc"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		body := page
		if r.URL.Query().Has("headless") {
			body = headless
		}
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			io.WriteString(w, body)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, body)
		gz.Close()
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	s, _ := openStore(t)
	p := NewProxy(target, NewApps(s, nil))
	// A browser with a session: one without is sent to sign in.
	device := &http.Cookie{Name: deviceCookie, Value: newSession(t, s, Browser).Device.ID}

	withScript := `<!DOCTYPE html><html><head><title>Jellyfin</title>` + scriptTag + `</head><body></body></html>`
	for _, tc := range []struct {
		name, path, want string
		changed          bool
		encoding         string
		// cached is the ETag of a copy the browser holds.
		cached string
	}{
		{"page", "/web/", withScript, true, "", ""},
		{"index", "/web/index.html", withScript, true, "", ""},
		// A copy from before jellyfin-sso: the whole page again, with the
		// script.
		{"cached page", "/web/", withScript, true, "", `"abc"`},
		{"headless", "/web/index.html?headless", headless, false, "", ""},
		// Anything else passes as it came, compressed.
		{"another", "/web/other.html", page, false, "gzip", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			r.Header.Set("Accept-Encoding", "gzip")
			r.AddCookie(device)
			if tc.cached != "" {
				r.Header.Set("If-None-Match", tc.cached)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			resp := w.Result()
			if got := resp.Header.Get("Content-Encoding"); got != tc.encoding {
				t.Fatalf("Content-Encoding %q, want %q", got, tc.encoding)
			}
			var body io.Reader = resp.Body
			if tc.encoding == "gzip" {
				gz, err := gzip.NewReader(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				body = gz
			}
			b, _ := io.ReadAll(body)
			if string(b) != tc.want {
				t.Errorf("body %s, want %s", b, tc.want)
			}
			if got := resp.Header.Get("Content-Length"); tc.changed && got != fmt.Sprint(len(tc.want)) {
				t.Errorf("Content-Length %s, want %d", got, len(tc.want))
			}
			if cc := resp.Header.Get("Cache-Control"); (cc == "no-cache") != tc.changed {
				t.Errorf("Cache-Control %q, changed %v", cc, tc.changed)
			}
			if etag := resp.Header.Get("Etag"); (etag == "") != tc.changed {
				t.Errorf("Etag %q, changed %v", etag, tc.changed)
			}
		})
	}
}

func TestProxyAddsMenuLink(t *testing.T) {
	configs := map[string]string{
		"/web/config.json":      `{"multiserver":false,"menuLinks":[{"name":"Wiki","url":"https://wiki.example"}],"plugins":["a"]}`,
		"/web/none/config.json": `{"multiserver":false}`,
	}
	// Like Jellyfin, it compresses what it can, and lets a browser keep its
	// copy.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Etag", `"abc"`)
		if r.Header.Get("If-None-Match") == `"abc"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		config := configs[r.URL.Path]
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			io.WriteString(w, config)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, config)
		gz.Close()
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	s, _ := openStore(t)
	p := NewProxy(target, NewApps(s, nil))

	get := func(path, cached string) (*http.Response, map[string]json.RawMessage) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		if cached != "" {
			r.Header.Set("If-None-Match", cached)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		resp := w.Result()
		var config map[string]json.RawMessage
		if resp.Header.Get("Content-Encoding") == "" {
			json.Unmarshal(w.Body.Bytes(), &config)
		}
		return resp, config
	}
	link := `{"icon":"devices","name":"My devices","url":"/sso/"}`
	for _, tc := range []struct {
		name, path, cached, links string
	}{
		{"with links", "/web/config.json", "", `[{"name":"Wiki","url":"https://wiki.example"},` + link + `]`},
		{"cached", "/web/config.json", `"abc"`, `[{"name":"Wiki","url":"https://wiki.example"},` + link + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, config := get(tc.path, tc.cached)
			if resp.StatusCode != http.StatusOK || string(config["menuLinks"]) != tc.links || string(config["plugins"]) != `["a"]` {
				t.Errorf("%d, config %s", resp.StatusCode, config)
			}
			if resp.Header.Get("Etag") != "" || resp.Header.Get("Cache-Control") != "no-cache" {
				t.Errorf("Etag %q, Cache-Control %q on a changed config", resp.Header.Get("Etag"), resp.Header.Get("Cache-Control"))
			}
		})
	}
	if _, config := get("/web/none/config.json", ""); config != nil {
		t.Errorf("a config.json elsewhere changed: %s", config)
	}
	if resp, _ := get("/web/none/config.json", ""); resp.Header.Get("Content-Encoding") != "gzip" {
		t.Error("a config.json elsewhere lost its encoding")
	}
}

func TestAddMenuLink(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"multiserver":false}`, `{"menuLinks":[{"icon":"devices","name":"My devices","url":"/sso/"}],"multiserver":false}`},
		{`{"menuLinks":null}`, `{"menuLinks":[{"icon":"devices","name":"My devices","url":"/sso/"}]}`},
		{`{"menuLinks":`, `{"menuLinks":`},
		{`[1]`, `[1]`},
	} {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(tc.in)),
			Request:    httptest.NewRequest(http.MethodGet, "/web/config.json", nil),
		}
		if err := addMenuLink(resp); err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(resp.Body); string(b) != tc.want {
			t.Errorf("addMenuLink(%s) = %s, want %s", tc.in, b, tc.want)
		}
	}
}

func TestProxyHidesTokenInPlaybackInfo(t *testing.T) {
	// Like Jellyfin, it writes the request's token into TranscodingUrl, and
	// compresses what the client accepts. With ?br, it claims an encoding
	// Go's Transport leaves as it is.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := parseAuthorization(r.Header.Get("Authorization"))["Token"]
		body := `{"MediaSources":[{"Id":"abc","TranscodingUrl":"/videos/1/master.m3u8?DeviceId=dev1&MediaSourceId=abc&ApiKey=` + tok + `"}],"PlaySessionId":"p1"}`
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("huge") {
			body += strings.Repeat(" ", maxStreamURLs)
		}
		switch {
		case r.URL.Query().Has("br"):
			w.Header().Set("Content-Encoding", "br")
			io.WriteString(w, body)
		case strings.Contains(r.Header.Get("Accept-Encoding"), "gzip"):
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			io.WriteString(gz, body)
			gz.Close()
		default:
			io.WriteString(w, body)
		}
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	ctx := context.Background()
	s, _ := openStore(t)
	session := newSession(t, s, Browser)
	token, err := s.IssueToken(ctx, session.ID, 8*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(target, NewApps(s, nil))

	for _, tc := range []struct {
		name, method, path string
		// header sends the token in Authorization rather than the query.
		header bool
		code   int
		// apiKey is TranscodingUrl's ApiKey.
		apiKey string
	}{
		{"get", http.MethodGet, "/Items/1/PlaybackInfo", true, http.StatusOK, token},
		{"post", http.MethodPost, "/Items/1/PlaybackInfo", true, http.StatusOK, token},
		{"query token", http.MethodPost, "/items/1/playbackinfo/?ApiKey=" + token, false, http.StatusOK, token},
		{"live stream", http.MethodPost, "/LiveStreams/Open", true, http.StatusOK, token},
		// Not a PlaybackInfo: forwarded as it came.
		{"another", http.MethodGet, "/Items/1/Other", true, http.StatusOK, "real"},
		{"encoded", http.MethodPost, "/Items/1/PlaybackInfo?br", true, http.StatusBadGateway, ""},
		{"huge", http.MethodPost, "/Items/1/PlaybackInfo?huge", true, http.StatusBadGateway, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Accept-Encoding", "gzip")
			if tc.header {
				r.Header.Set("Authorization", session.Device.Header(token))
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			resp := w.Result()
			if resp.StatusCode != tc.code {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.code, w.Body)
			}
			if tc.code != http.StatusOK {
				return
			}
			var body io.Reader = resp.Body
			if resp.Header.Get("Content-Encoding") == "gzip" {
				gz, err := gzip.NewReader(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				body = gz
			}
			raw, err := io.ReadAll(body)
			if err != nil {
				t.Fatal(err)
			}
			if got := resp.Header.Get("Content-Length"); tc.apiKey == token && got != fmt.Sprint(len(raw)) {
				t.Errorf("Content-Length %s, want %d", got, len(raw))
			}
			var info struct {
				MediaSources []struct{ TranscodingUrl string }
			}
			if err := json.Unmarshal(raw, &info); err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(info.MediaSources[0].TranscodingUrl)
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Query().Get("ApiKey"); got != tc.apiKey {
				t.Errorf("TranscodingUrl's ApiKey %q, want %q", got, tc.apiKey)
			}
		})
	}
}

func TestProxyHLS(t *testing.T) {
	// Like Jellyfin, it copies the request's query into its playlists' URLs,
	// and names subtitles by a URL with the request's token.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := parseAuthorization(r.Header.Get("Authorization"))["Token"]
		// Refused with 403 rather than Jellyfin's 401, which would have the
		// proxy ask a Jellyfin this test doesn't have about the session.
		if tok != "real" || r.URL.Query().Get("ApiKey") != "real" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/x-mpegURL")
		switch r.URL.Path {
		case "/videos/1/master.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=SUBTITLES,URI=\"/videos/1/1/Subtitles/2/subtitles.m3u8?ApiKey=%s\"\n#EXT-X-STREAM-INF:BANDWIDTH=1\nmain.m3u8?%s\n", tok, r.URL.RawQuery)
		case "/videos/1/main.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:3,\nhls1/main/0.mp4?%s\n", r.URL.RawQuery)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	ctx := context.Background()
	s, _ := openStore(t)
	session := newSession(t, s, Browser)
	token, err := s.IssueToken(ctx, session.ID, 8*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(target, NewApps(s, nil))

	// get fetches a playlist through p, as hls.js does, and returns the URLs
	// it names.
	get := func(u *url.URL) []*url.URL {
		t.Helper()
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, u.String(), nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", u, w.Code)
		}
		if strings.Contains(w.Body.String(), "real") {
			t.Errorf("GET %s: Jellyfin's token in %s", u, w.Body)
		}
		var urls []*url.URL
		for line := range strings.Lines(w.Body.String()) {
			line = strings.TrimSpace(line)
			if _, uri, ok := strings.Cut(line, `URI="`); ok {
				line = strings.TrimSuffix(uri, `"`)
			} else if strings.HasPrefix(line, "#") {
				continue
			}
			ref, err := url.Parse(line)
			if err != nil {
				t.Fatal(err)
			}
			urls = append(urls, u.ResolveReference(ref))
		}
		return urls
	}
	master, _ := url.Parse("/videos/1/master.m3u8?MediaSourceId=abc&ApiKey=" + token)
	urls := get(master)
	if len(urls) != 2 {
		t.Fatalf("master playlist names %v", urls)
	}
	for _, u := range urls {
		if got := u.Query().Get("ApiKey"); got != token {
			t.Errorf("%s: ApiKey %q, want the client's", u, got)
		}
	}
	segments := get(urls[1])
	if len(segments) != 1 || segments[0].Query().Get("ApiKey") != token || segments[0].Query().Get("MediaSourceId") != "abc" {
		t.Errorf("main playlist names %v", segments)
	}
}

func TestProxySendsToSignIn(t *testing.T) {
	// A fake jellyfin-web, answering its page.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<html><head></head><body></body></html>`)
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	s, c := openStore(t)
	live := newSession(t, s, Browser)
	app := newSession(t, s, App)
	if err := s.db.Model(&app).Update("device_id", "app1").Error; err != nil {
		t.Fatal(err)
	}
	idle := newSession(t, s, Browser)
	if err := s.db.Model(&idle).Updates(map[string]any{"device_id": "idle1", "last_used": c.t.Add(-46 * 24 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	p := NewProxy(target, NewApps(s, nil))

	device := func(id string) *http.Cookie { return &http.Cookie{Name: deviceCookie, Value: id} }
	signedOut := &http.Cookie{Name: signedOutCookie, Value: "1"}
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		cookies []*http.Cookie
		// to is where it's sent, or "" for jellyfin-web's page.
		to string
	}{
		{"a session", http.MethodGet, "/web/", []*http.Cookie{device(live.Device.ID)}, ""},
		{"a session, index", http.MethodGet, "/web/index.html", []*http.Cookie{device(live.Device.ID)}, ""},
		{"a session, signed out before", http.MethodGet, "/web/", []*http.Cookie{device(live.Device.ID), signedOut}, ""},
		{"no cookie", http.MethodGet, "/web/", nil, "/sso/login"},
		{"no cookie, index", http.MethodGet, "/web/index.html", nil, "/sso/login"},
		{"no cookie, HEAD", http.MethodHead, "/web/", nil, "/sso/login"},
		{"an unknown device", http.MethodGet, "/web/", []*http.Cookie{device("nobody")}, "/sso/login"},
		{"an idle session", http.MethodGet, "/web/", []*http.Cookie{device("idle1")}, "/sso/login"},
		{"an app's session", http.MethodGet, "/web/", []*http.Cookie{device("app1")}, "/sso/login"},
		{"an empty device", http.MethodGet, "/web/", []*http.Cookie{device("")}, "/sso/login"},
		{"signed out", http.MethodGet, "/web/", []*http.Cookie{signedOut}, "/sso/logout"},
		// Only jellyfin-web's page: its files, and the API, go to Jellyfin.
		{"another file", http.MethodGet, "/web/main.js", nil, ""},
		{"the API", http.MethodGet, "/System/Info/Public", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			for _, c := range tc.cookies {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if tc.to == "" {
				if w.Code != http.StatusOK {
					t.Fatalf("status %d, want 200: %s", w.Code, w.Body)
				}
				return
			}
			if w.Code != http.StatusFound || w.Header().Get("Location") != tc.to {
				t.Fatalf("%d to %q, want 302 to %q", w.Code, w.Header().Get("Location"), tc.to)
			}
			if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control %q, want no-store", cc)
			}
			cleared := false
			for _, c := range w.Result().Cookies() {
				cleared = cleared || c.Name == signedOutCookie && c.MaxAge < 0
			}
			if want := tc.to == "/sso/logout"; cleared != want {
				t.Errorf("cleared %s: %v, want %v", signedOutCookie, cleared, want)
			}
		})
	}
}

// TestRouteOfResolvesDotSegments checks that a path with dot segments, which
// the proxy forwards and Jellyfin resolves, routes as the path Jellyfin
// serves.
func TestRouteOfResolvesDotSegments(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         route
	}{
		{http.MethodPost, "/x/../Users/AuthenticateByName", passwordLogin},
		{http.MethodPost, "/x/../Users/AuthenticateWithQuickConnect", quickConnectLogin},
		{http.MethodGet, "/x/../Items/abc/PlaybackInfo", streamURLs},
		{http.MethodPost, "/Users/./ForgotPassword", refused},
		{http.MethodPost, "/x/%2e%2e/Users/abc/Authenticate", refused},
		{http.MethodGet, "/Items/abc/PlaybackInfo/", streamURLs},
		{http.MethodGet, "/Items/Latest", forward},
	} {
		r := httptest.NewRequest(tc.method, "http://jellyfin"+tc.path, nil)
		if got := routeOf(r); got != tc.want {
			t.Errorf("routeOf(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}
