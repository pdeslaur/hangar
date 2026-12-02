package jellyfin_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/pdeslaur/hangar/internal/jellyfin"
	"github.com/pdeslaur/hangar/internal/jellyfin/jellyfintest"
)

// TestJellyfin gives alice and bob tokens from a real Jellyfin with an API
// key written into its database, and ends them.
func TestJellyfin(t *testing.T) {
	s := jellyfintest.Start(t)
	ctx := context.Background()
	c := &jellyfin.Client{URL: s.URL, Key: jellyfintest.Key, HTTP: http.DefaultClient}

	alice, err := c.UserID(ctx, "ALICE")
	if err != nil || alice != s.Users["alice"] {
		t.Fatalf("UserID(ALICE) = %q, %v, want %q", alice, err, s.Users["alice"])
	}
	if _, err := c.UserID(ctx, "carol"); err == nil {
		t.Error("UserID found carol")
	}

	// carol, created with Jellyfin's defaults: no administrator.
	carol, err := c.CreateUser(ctx, "carol")
	if err != nil {
		t.Fatalf("CreateUser(carol): %v", err)
	}
	if found, err := c.UserID(ctx, "carol"); err != nil || found != carol {
		t.Errorf("UserID(carol) = %q, %v, want %q", found, err, carol)
	}
	var created struct {
		Name   string
		Policy struct{ IsAdministrator bool }
	}
	if err := c.Do(ctx, http.MethodGet, "/Users/"+carol, jellyfin.TokenHeader(jellyfintest.Key), nil, &created); err != nil {
		t.Fatal(err)
	}
	if created.Name != "carol" || created.Policy.IsAdministrator {
		t.Errorf("carol is %+v, want a user called carol, not an administrator", created)
	}
	if _, err := c.CreateUser(ctx, "carol"); err == nil {
		t.Error("CreateUser created carol twice")
	}

	device := jellyfin.Device{Client: "Jellyfin Web", Name: "Firefox", ID: "sso-test-1", Version: "10.11.0"}
	// login logs device in as userID, called name, returning its token.
	login := func(userID, name string) string {
		t.Helper()
		result, err := c.Login(ctx, userID, device)
		if err != nil {
			t.Fatalf("Login %s: %v", name, err)
		}
		if result.UserID != userID || result.Username != name || result.Device != device {
			t.Errorf("Login %s: user %s %q on %+v", name, result.UserID, result.Username, result.Device)
		}
		return result.AccessToken
	}

	first := login(alice, "alice")
	if status, name := jellyfintest.Me(t, s.URL, first); status != http.StatusOK || name != "alice" {
		t.Fatalf("/Users/Me with alice's token: %d %q", status, name)
	}

	// Logging the same device in again ends its first token.
	second := login(alice, "alice")
	if status, _ := jellyfintest.Me(t, s.URL, first); status != http.StatusUnauthorized {
		t.Errorf("/Users/Me with the first token after the second login: %d", status)
	}
	if status, name := jellyfintest.Me(t, s.URL, second); status != http.StatusOK || name != "alice" {
		t.Errorf("/Users/Me with the second token: %d %q", status, name)
	}

	// bob on the same browser: his own token, which alice's logout keeps.
	bobs := login(s.Users["bob"], "bob")
	if status, name := jellyfintest.Me(t, s.URL, second); status != http.StatusOK || name != "alice" {
		t.Errorf("/Users/Me with alice's token after bob's login: %d %q", status, name)
	}

	if err := c.Logout(ctx, second); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if status, _ := jellyfintest.Me(t, s.URL, second); status != http.StatusUnauthorized {
		t.Errorf("/Users/Me after Logout: %d", status)
	}
	if status, name := jellyfintest.Me(t, s.URL, bobs); status != http.StatusOK || name != "bob" {
		t.Errorf("/Users/Me with bob's token after alice's Logout: %d %q", status, name)
	}
	if err := c.Logout(ctx, second); err != nil {
		t.Errorf("Logout again: %v", err)
	}
}

// TestServiceUser creates a service's administrator in a real Jellyfin,
// finds it again, and refuses a user that isn't an administrator.
func TestServiceUser(t *testing.T) {
	s := jellyfintest.Start(t)
	ctx := context.Background()
	c := &jellyfin.Client{URL: s.URL, Key: jellyfintest.Key, HTTP: http.DefaultClient}

	id, err := c.ServiceUser(ctx, "serviceAccount")
	if err != nil {
		t.Fatalf("ServiceUser(serviceAccount): %v", err)
	}
	if admin, err := c.IsAdministrator(ctx, id); err != nil || !admin {
		t.Errorf("the created user: administrator %v, %v", admin, err)
	}
	// It reads as an administrator.
	device := jellyfin.Device{Client: "jellyfin-sso", Name: "service", ID: "service-test", Version: "1"}
	login, err := c.Login(ctx, id, device)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, s.URL+"/Library/MediaFolders", nil)
	req.Header.Set("Authorization", device.Header(login.AccessToken))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/Library/MediaFolders as the created user: %d", resp.StatusCode)
	}

	// The next start finds it, without case.
	if again, err := c.ServiceUser(ctx, "SERVICEACCOUNT"); err != nil || again != id {
		t.Errorf("ServiceUser again = %q, %v, want %q", again, err, id)
	}

	// alice exists, and isn't made an administrator.
	if _, err := c.ServiceUser(ctx, "alice"); !errors.Is(err, jellyfin.ErrNotAdministrator) {
		t.Errorf("ServiceUser(alice) = %v, want ErrNotAdministrator", err)
	}
	if admin, err := c.IsAdministrator(ctx, s.Users["alice"]); err != nil || admin {
		t.Errorf("alice after ServiceUser: administrator %v, %v", admin, err)
	}
	// The administrator of the startup wizard is one already.
	if got, err := c.ServiceUser(ctx, "admin"); err != nil || got != s.Users["admin"] {
		t.Errorf("ServiceUser(admin) = %q, %v", got, err)
	}
}
