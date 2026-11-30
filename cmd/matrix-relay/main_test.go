package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sethvargo/go-envconfig/v2"
	"maunium.net/go/mautrix/id"
)

func TestConfig(t *testing.T) {
	var cfg config
	err := envconfig.ProcessWith(t.Context(), &envconfig.Config{
		Target: &cfg,
		Lookuper: envconfig.MapLookuper(map[string]string{
			"HOMESERVER_URL": "https://matrix.example.org",
			"STS_URL":        "http://matrix:8080/",
			"STS_AUDIENCE":   "tuwunel-svid-sts",
			"ALLOWED_USERS":  "@phil:example.org,@other:example.org",
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []id.UserID{"@phil:example.org", "@other:example.org"}; !slices.Equal(cfg.AllowedUsers, want) {
		t.Errorf("allowed users %v, want %v", cfg.AllowedUsers, want)
	}
	if cfg.Addr != "127.0.0.1:8090" {
		t.Errorf("addr %q, want loopback", cfg.Addr)
	}
	if cfg.InboundURL != "" {
		t.Errorf("inbound URL %q, want none", cfg.InboundURL)
	}
}

func TestRetry(t *testing.T) {
	calls := 0
	got, err := retry(t.Context(), time.Millisecond, 2*time.Millisecond, func() (int, error) {
		calls++
		if calls < 4 {
			return 0, errors.New("connection refused")
		}
		return 42, nil
	})
	if err != nil || got != 42 || calls != 4 {
		t.Errorf("retry = %d, %v after %d calls, want 42 after 4", got, err, calls)
	}
}

func TestRetryCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	refused := errors.New("connection refused")
	_, err := retry(ctx, time.Millisecond, time.Millisecond, func() (int, error) {
		cancel()
		return 0, refused
	})
	if !errors.Is(err, refused) || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the last error and the cancellation", err)
	}
}
