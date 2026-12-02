package jellyfinsso

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/pdeslaur/hangar/internal/jellyfin"
	"github.com/pdeslaur/hangar/internal/jellyfin/jellyfintest"
)

// TestServiceProxy checks who a request through a service's listener acts
// as.
func TestServiceProxy(t *testing.T) {
	ctx := context.Background()
	s, _ := openStore(t)
	session := newSession(t, s, App)
	token, err := s.IssueToken(ctx, session.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	device := jellyfin.Device{Client: "jellyfin-sso", Name: "jellyfin-sso service", ID: "jellyfin-sso-service", Version: "1"}
	service := &Service{UserID: "seerr-id", Username: "seerr", Device: device, token: "service-real"}
	p := NewServiceProxy(echo(t), NewApps(s, nil), service)

	seerr := jellyfin.Device{Client: "Seerr", Name: "Seerr", ID: "seerr-says", Version: "3.0.0"}
	for _, tc := range []struct {
		name    string
		method  string
		url     string
		headers map[string]string
		want    *received
	}{{
		name:    "any other token acts as the service",
		url:     "/Items/Latest",
		headers: map[string]string{"Authorization": seerr.Header("placeholder")},
		// The service's device ID, the client's name and version.
		want: &received{Authorization: jellyfin.Device{Client: "Seerr", Name: "Seerr", ID: "jellyfin-sso-service", Version: "3.0.0"}.Header("service-real")},
	}, {
		name: "a token in the query acts as the service there too",
		url:  "/Items?api_key=placeholder",
		want: &received{Authorization: device.Header("service-real"), Query: "ApiKey=service-real"},
	}, {
		name:    "a jellyfin-sso token acts as its session",
		url:     "/Users/Me",
		headers: map[string]string{"Authorization": seerr.Header(token)},
		want:    &received{Authorization: jellyfin.Device{Client: "Seerr", Name: "Seerr", ID: "dev1", Version: "3.0.0"}.Header("real")},
	}, {
		name:    "no token is anonymous, for users signing in",
		method:  http.MethodPost,
		url:     "/QuickConnect/Initiate",
		headers: map[string]string{"Authorization": seerr.Header("")},
		want:    &received{Authorization: seerr.Header("")},
	}, {
		name:    "a request other than a read with another token is anonymous",
		method:  http.MethodPost,
		url:     "/Auth/Keys?App=Seerr",
		headers: map[string]string{"Authorization": seerr.Header("placeholder")},
		want:    &received{Authorization: seerr.Header(""), Query: "App=Seerr"},
	}, {
		name:    "a logout with another token never logs the service out",
		method:  http.MethodPost,
		url:     "/Sessions/Logout",
		headers: map[string]string{"Authorization": seerr.Header("placeholder")},
		want:    &received{Authorization: seerr.Header("")},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(cmp.Or(tc.method, http.MethodGet), "http://jellyfin"+tc.url, nil)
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
			tc.want.Host = "jellyfin"
			if got != *tc.want {
				t.Errorf("Jellyfin received %+v\nwant %+v", got, *tc.want)
			}
		})
	}

	// Through the main listener, the same token is anonymous.
	r := httptest.NewRequest(http.MethodGet, "http://jellyfin/Items/Latest", nil)
	r.Header.Set("Authorization", seerr.Header("placeholder"))
	w := httptest.NewRecorder()
	NewProxy(echo(t), NewApps(s, nil)).ServeHTTP(w, r)
	var got received
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Authorization != seerr.Header("") {
		t.Errorf("Jellyfin received %q through the main listener, want no token", got.Authorization)
	}
}

// TestServiceJellyfin acts as a real Jellyfin's administrator through a
// service's listener, with a token Jellyfin never gave.
func TestServiceJellyfin(t *testing.T) {
	js := jellyfintest.Shared(t)
	ctx := context.Background()
	c := &jellyfin.Client{URL: js.URL, Key: jellyfintest.Key, HTTP: http.DefaultClient}
	store, _ := openStore(t)
	store.now = time.Now
	target, _ := url.Parse(js.URL)
	device := jellyfin.Device{Client: "jellyfin-sso", Name: "jellyfin-sso service", ID: "jellyfin-sso-service", Version: "1"}
	newService := func() *Service {
		return &Service{Jellyfin: c, UserID: js.Users["admin"], Username: "admin", Device: device}
	}
	service := newService()
	apps := NewApps(store, c)
	sp := httptest.NewServer(NewServiceProxy(target, apps, service))
	defer sp.Close()
	mp := httptest.NewServer(NewProxy(target, apps))
	defer mp.Close()

	if status, name := jellyfintest.Me(t, sp.URL, "placeholder"); status != http.StatusOK || name != "admin" {
		t.Fatalf("/Users/Me through the service's listener: %d %q", status, name)
	}
	// An administrator's: Seerr lists the libraries with it.
	if status, _ := call(t, http.MethodGet, sp.URL+"/Library/MediaFolders", seerrHeader("placeholder"), nil); status != http.StatusOK {
		t.Errorf("/Library/MediaFolders through the service's listener: %d", status)
	}
	// It only reads: making an API key, as Seerr's setup tries, is anonymous.
	if status, _ := call(t, http.MethodPost, sp.URL+"/Auth/Keys?App=Seerr", seerrHeader("placeholder"), nil); status != http.StatusUnauthorized {
		t.Errorf("POST /Auth/Keys through the service's listener: %d", status)
	}
	if status, _ := jellyfintest.Me(t, mp.URL, "placeholder"); status != http.StatusUnauthorized {
		t.Errorf("/Users/Me through the main listener with the same token: %d", status)
	}

	// A user's jellyfin-sso token stays theirs there.
	login, err := c.Login(ctx, js.Users["alice"], jellyfin.Device{Client: "Seerr", Name: "Seerr", ID: "seerr-alice", Version: "1"})
	if err != nil {
		t.Fatal(err)
	}
	alices, err := apps.Adopt(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	var adopted struct{ AccessToken string }
	json.Unmarshal(alices, &adopted)
	if status, name := jellyfintest.Me(t, sp.URL, adopted.AccessToken); status != http.StatusOK || name != "alice" {
		t.Errorf("/Users/Me with alice's jellyfin-sso token through the service's listener: %d %q", status, name)
	}

	// Its token ended, as by deleting its device, one request fails and the
	// next logs in again.
	first, err := service.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Logout(ctx, first); err != nil {
		t.Fatal(err)
	}
	if status, _ := jellyfintest.Me(t, sp.URL, "placeholder"); status != http.StatusUnauthorized {
		t.Errorf("/Users/Me after its token ended: %d", status)
	}
	if status, name := jellyfintest.Me(t, sp.URL, "placeholder"); status != http.StatusOK || name != "admin" {
		t.Errorf("/Users/Me after logging in again: %d %q", status, name)
	}

	// A new start, on the same device ID, ends the last start's token.
	last, _ := service.Token(ctx)
	if _, err := newService().Token(ctx); err != nil {
		t.Fatal(err)
	}
	if valid, err := c.Valid(ctx, last); err != nil || valid {
		t.Errorf("the last start's token after a new start: valid %v, %v", valid, err)
	}
}

// seerrHeader is Seerr's Authorization header, with token.
func seerrHeader(token string) string {
	return jellyfin.Device{Client: "Seerr", Name: "Seerr", ID: "seerr", Version: "1"}.Header(token)
}
