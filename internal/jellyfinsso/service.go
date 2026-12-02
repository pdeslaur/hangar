package jellyfinsso

import (
	"context"
	"sync"

	"github.com/chainguard-dev/clog"
	"github.com/pdeslaur/hangar/internal/jellyfin"
)

// Service is the Jellyfin user a service acts as, by the listener it
// reaches, like through an mTLS tunnel only it may open, rather than by a
// token it holds: Seerr's library sync, say, which has no user behind it.
//
// Its Jellyfin token, logged in when first needed, stays in memory and never
// leaves jellyfin-sso. It is no session: no one revokes it on /sso/, and no
// sweep ends it. Each start logs Device in again, which ends the token of
// the start before, as Jellyfin ends a user's earlier tokens on the same
// device ID.
type Service struct {
	Jellyfin *jellyfin.Client
	// UserID and Username are the Jellyfin user's.
	UserID   string
	Username string
	// Device is the device it logs in as, its ID the same at each start.
	Device jellyfin.Device

	mu sync.Mutex
	// token is its Jellyfin token, empty until logged in.
	token string
}

// Token returns its Jellyfin token, logging in for one when it has none.
func (s *Service) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" {
		return s.token, nil
	}
	result, err := s.Jellyfin.Login(ctx, s.UserID, s.Device)
	if err != nil {
		return "", err
	}
	s.token = result.AccessToken
	clog.InfoContext(ctx, "logged a service in", "username", s.Username, "device", s.Device.Name)
	return s.token, nil
}

// Check forgets token, if it is still its token and Jellyfin no longer
// takes it, which Jellyfin answering 401 to a request with it suggests: an
// administrator deleted its device, say. The next request logs in again.
func (s *Service) Check(ctx context.Context, token string) {
	valid, err := s.Jellyfin.Valid(ctx, token)
	if err != nil || valid {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == token {
		s.token = ""
		clog.WarnContext(ctx, "Jellyfin no longer takes a service's token", "username", s.Username)
	}
}
