package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
)

type listeningRuntime struct {
	service *listening.Service
}

var (
	listeningMu       sync.Mutex
	listeningInstance *listeningRuntime
)

// listeningService is the single process-wide personal-token/statistics service.
// The token store lives inside the profile state directory with 0600 permissions;
// no plaintext token or listening credential is written to settings or logs.
func (a *App) listeningService() *listening.Service {
	listeningMu.Lock()
	defer listeningMu.Unlock()
	if listeningInstance != nil {
		return listeningInstance.service
	}
	dir := ""
	if a != nil {
		dir = a.Dir
	}
	if dir == "" {
		dir = os.Getenv("MUSICOPS_STATE_DIR")
	}
	if dir == "" {
		dir = "."
	}
	now := a.currentNow
	if now == nil {
		now = defaultNow
	}
	svc := &listening.Service{
		Tokens: listening.NewTokenStore(filepath.Join(dir, "listening-tokens.json"), now),
		Events: &listening.EventStore{
			Path:     os.Getenv("MUSICOPS_LISTENING_EVENTS_PATH"),
			Upstream: strings.TrimSpace(os.Getenv("MUSICOPS_LISTENING_UPSTREAM")),
			Key:      os.Getenv("MUSICOPS_LISTENING_UPSTREAM_KEY"),
			Now:      now,
		},
		Limit: listening.NewRateLimiter(now),
		Now:   now,
	}
	if svc.Events.Path == "" {
		svc.Events.Path = filepath.Join(dir, "listening-events.json")
	}
	listeningInstance = &listeningRuntime{service: svc}
	return svc
}

func defaultNow() (t time.Time) { return time.Now() }

// listeningBearerAuthorized authenticates a personal read-only token for the
// /v1/open/listening/me* surface only. It never grants access to admin routes.
func (a *App) listeningBearerAuthorized(r *http.Request) (listening.Profile, bool) {
	if !strings.HasPrefix(r.URL.Path, "/v1/open/listening/me") {
		return listening.Profile{}, false
	}
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(value), "bearer ") {
		return listening.Profile{}, false
	}
	token := strings.TrimSpace(value[7:])
	profile, _, ok := a.listeningService().Tokens.Authenticate(token)
	return profile, ok
}
