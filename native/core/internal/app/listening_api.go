package app

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
)

// listeningService returns the per-App personal-token/statistics service.
// The token store lives inside the profile state directory with 0600 permissions;
// no plaintext token or listening credential is written to settings or logs.
func (a *App) listeningService() *listening.Service {
	if a != nil {
		a.listeningMu.Lock()
		defer a.listeningMu.Unlock()
		if a.listeningSvc != nil {
			return a.listeningSvc
		}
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
	var now func() time.Time
	if a != nil {
		now = a.currentNow
	}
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
	if a != nil {
		a.listeningSvc = svc
	}
	return svc
}

func defaultNow() (t time.Time) { return time.Now() }

var personalArtworkKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}\.jpg$`)

// isPersonalArtworkPath reports whether path targets a safe, content-addressed
// SHA-256 JPEG cover under /v1/media/artwork/{key}.
func isPersonalArtworkPath(path string) bool {
	if !strings.HasPrefix(path, "/v1/media/artwork/") {
		return false
	}
	key := strings.TrimPrefix(path, "/v1/media/artwork/")
	return personalArtworkKeyPattern.MatchString(key)
}

// isPersonalOpenRoute reports whether path belongs to the personal bearer-token
// open API surface (/v1/open/listening/me*, /v1/open/track-requests*,
// /v1/open/track-request-batches*, or safe /v1/media/artwork/{64hex}.jpg).
// These routes never grant admin access.
func isPersonalOpenRoute(path string) bool {
	return strings.HasPrefix(path, "/v1/open/listening/me") ||
		path == "/v1/open/track-requests" ||
		strings.HasPrefix(path, "/v1/open/track-requests/") ||
		strings.HasPrefix(path, "/v1/open/track-request-batches/") ||
		isPersonalArtworkPath(path)
}

// listeningBearerAuthorized authenticates a personal bearer token for the
// personal open API routes only. It never grants access to admin routes.
func (a *App) listeningBearerAuthorized(r *http.Request) (listening.Profile, bool) {
	if !isPersonalOpenRoute(r.URL.Path) {
		return listening.Profile{}, false
	}
	if isPersonalArtworkPath(r.URL.Path) && r.Method != http.MethodGet {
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
