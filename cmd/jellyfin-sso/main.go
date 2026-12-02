// Command jellyfin-sso puts Jellyfin behind single sign-on. It runs in
// Jellyfin's pod, between the reverse proxy doing the sign-on and Jellyfin:
// it signs browsers in as the user the sign-on names, hands clients tokens
// of its own, and forwards their requests to Jellyfin with the Jellyfin
// token of each one's session, which never leaves it.
package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/pdeslaur/hangar/internal/jellyfin"
	"github.com/pdeslaur/hangar/internal/jellyfinsso"
	"github.com/pdeslaur/hangar/internal/systemd"
	"github.com/sethvargo/go-envconfig/v2"
)

type config struct {
	// Addr is where it listens: the reverse proxy's upstream.
	Addr string `env:"ADDR,default=127.0.0.1:8097"`
	// InternalAddr, if set, is where the services trusted to sign their
	// users in reach it, like through an mTLS tunnel, and only they:
	// /internal/ alone. A host:port, or unix:PATH for a socket, which only
	// what shares its directory reaches.
	InternalAddr string `env:"INTERNAL_ADDR"`
	// ServiceAddr, if set, is where a service reaches Jellyfin as
	// ServiceUser, like through an mTLS tunnel, and only it: a GET or HEAD
	// there with a token that is no live jellyfin-sso token's reads as
	// ServiceUser. A host:port, or unix:PATH for a socket.
	ServiceAddr string `env:"SERVICE_ADDR"`
	// ServiceUser is the Jellyfin administrator ServiceAddr reads as,
	// required with it: created at start if Jellyfin has no user of that
	// name, and refused if it has one that isn't an administrator.
	ServiceUser string `env:"SERVICE_USER"`
	// JellyfinURL is Jellyfin's, which nothing else should reach.
	JellyfinURL string `env:"JELLYFIN_URL,default=http://127.0.0.1:8096"`
	// JellyfinDB is Jellyfin's database, where it writes its API key, a
	// random one each time it starts.
	JellyfinDB string `env:"JELLYFIN_DB,required"`
	// APIKeyName is its API key's name in Jellyfin.
	APIKeyName string `env:"API_KEY_NAME,default=jellyfin-sso"`
	// State is its own database, of sessions: jellyfin-sso.db beside
	// JellyfinDB unless set, kept and backed up with Jellyfin's.
	State string `env:"STATE"`
	// UserHeader is the header the reverse proxy names the signed-in user
	// in, on requests to /sso/.
	UserHeader string `env:"USER_HEADER,default=X-SSO-User"`
	// Users maps a signed-in user to their Jellyfin username, like
	// "phil:Phil,anna:Anna", and only they sign in. Without it, a signed-in
	// user's name is their Jellyfin username.
	Users map[string]string `env:"USERS"`
	// CreateUsers creates a Jellyfin user, with Jellyfin's defaults, for a
	// signed-in user it doesn't have.
	CreateUsers bool `env:"CREATE_USERS,default=false"`
	// BrowserTTL is how long a browser's token lasts.
	BrowserTTL time.Duration `env:"BROWSER_TTL,default=8h"`
	// RefreshBefore is how long before its token expires a browser
	// refreshes it, at most half of BrowserTTL.
	RefreshBefore time.Duration `env:"REFRESH_BEFORE,default=1h"`
	// Idle is how long a session lasts without use.
	Idle time.Duration `env:"IDLE,default=1080h"`
	// SweepEvery is how often it ends idle sessions.
	SweepEvery time.Duration `env:"SWEEP_EVERY,default=1h"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := envconfig.MustProcess(ctx, &config{})
	if err := run(ctx, cfg); err != nil {
		clog.ErrorContext(ctx, "serving", "error", err)
		os.Exit(1)
	}
}

// waitForJellyfin returns once Jellyfin has started, and with it its
// database.
func waitForJellyfin(ctx context.Context, client *jellyfin.Client) error {
	for {
		err := client.Ready(ctx)
		if err == nil {
			return nil
		}
		clog.InfoContext(ctx, "waiting for jellyfin", "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func run(ctx context.Context, cfg *config) error {
	if (cfg.ServiceAddr == "") != (cfg.ServiceUser == "") {
		return errors.New("SERVICE_ADDR and SERVICE_USER go together")
	}
	target, err := url.Parse(cfg.JellyfinURL)
	if err != nil {
		return err
	}
	// A key of its own, replacing the one it wrote before: it never leaves
	// jellyfin-sso, and sessions don't depend on it.
	key := make([]byte, 16)
	rand.Read(key)
	client := &jellyfin.Client{
		URL:  cfg.JellyfinURL,
		Key:  hex.EncodeToString(key),
		HTTP: &http.Client{Timeout: 30 * time.Second},
	}
	if err := waitForJellyfin(ctx, client); err != nil {
		return err
	}
	if err := jellyfin.EnsureAPIKey(ctx, cfg.JellyfinDB, cfg.APIKeyName, client.Key); err != nil {
		return err
	}
	serverID, err := client.ServerID(ctx)
	if err != nil {
		return err
	}
	// Check the key, and that each user mapped exists.
	for user, username := range cfg.Users {
		if _, err := client.UserID(ctx, username); err != nil {
			clog.WarnContext(ctx, "a mapped user isn't in Jellyfin", "user", user, "username", username, "error", err)
		}
	}

	state := cmp.Or(cfg.State, filepath.Join(filepath.Dir(cfg.JellyfinDB), "jellyfin-sso.db"))
	sessions, err := jellyfinsso.Open(ctx, state, cfg.Idle)
	if err != nil {
		return err
	}
	defer sessions.Close()
	go func() {
		for {
			if err := jellyfinsso.Sweep(ctx, sessions, client); err != nil {
				clog.WarnContext(ctx, "ending idle sessions", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(cfg.SweepEvery):
			}
		}
	}()

	mux := http.NewServeMux()
	apps := jellyfinsso.NewApps(sessions, client)
	sso := &jellyfinsso.SSO{
		Apps:          apps,
		ServerID:      serverID,
		UserHeader:    cfg.UserHeader,
		Users:         cfg.Users,
		CreateUsers:   cfg.CreateUsers,
		BrowserTTL:    cfg.BrowserTTL,
		RefreshBefore: cfg.RefreshBefore,
	}
	proxy := jellyfinsso.NewProxy(target, apps)
	mux.Handle("/sso/", sso)
	mux.Handle("/sso-static/", sso)
	mux.Handle("/", proxy)
	handlers := map[string]http.Handler{cfg.Addr: mux}
	if cfg.InternalAddr != "" {
		handlers[cfg.InternalAddr] = sso.Internal()
	}
	if cfg.ServiceAddr != "" {
		userID, err := client.ServiceUser(ctx, cfg.ServiceUser)
		if err != nil {
			return fmt.Errorf("SERVICE_USER %s: %w", cfg.ServiceUser, err)
		}
		service := &jellyfinsso.Service{
			Jellyfin: client,
			UserID:   userID,
			Username: cfg.ServiceUser,
			// The same ID at each start, which ends the last start's token.
			Device: jellyfin.Device{Client: "jellyfin-sso", Name: "jellyfin-sso service", ID: "jellyfin-sso-service", Version: "1"},
		}
		handlers[cfg.ServiceAddr] = jellyfinsso.NewServiceProxy(target, apps, service)
	}

	errs := make(chan error, len(handlers))
	for addr, handler := range handlers {
		lis, err := listen(addr)
		if err != nil {
			return err
		}
		go func() { errs <- serve(ctx, lis, handler) }()
	}
	if err := systemd.Ready(); err != nil {
		return err
	}
	clog.InfoContext(ctx, "listening", "addr", cfg.Addr, "internal", cfg.InternalAddr, "service", cfg.ServiceAddr,
		"service_user", cfg.ServiceUser, "jellyfin", cfg.JellyfinURL, "server", serverID)
	for range handlers {
		if err := <-errs; err != nil {
			return err
		}
	}
	return nil
}

// listen listens on addr, a host:port, or unix:PATH for a socket, replacing
// one left at PATH.
func listen(addr string) (net.Listener, error) {
	path, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		return net.Listen("tcp", addr)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return net.Listen("unix", path)
}

// serve serves handler on lis until ctx is done.
func serve(ctx context.Context, lis net.Listener, handler http.Handler) error {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	if err := srv.Serve(lis); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
