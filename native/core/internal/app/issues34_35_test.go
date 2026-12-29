package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestQueueSubscriptionAlbumCJKSubjectIDValid(t *testing.T) {
	a := newApp(t)
	tracks := []playlistTrack{
		{Artist: "宇多田 ヒカル", Title: "First Love", Album: "First Love (2014 Remaster)", Duration: "257"},
		{Artist: "宇多田 ヒカル", Title: "Automatic", Album: "First Love (2014 Remaster)", Duration: "312"},
	}
	jobID := "sub-qqmusic-cjk-test-1"
	if err := a.queueSubscriptionAlbum(jobID, "qqmusic-12345", "First Love (2014 Remaster)", tracks, true); err != nil {
		t.Fatalf("queueSubscriptionAlbum failed: %v", err)
	}
	job, err := a.flows.Job(jobID)
	if err != nil || job == nil {
		t.Fatalf("flows.Job failed: %v", err)
	}
	raw, found, err := a.tasks.Data(job.ActiveTaskID, "arguments", 0)
	if err != nil || !found {
		t.Fatalf("tasks.Data failed: found=%v err=%v", found, err)
	}
	plan, err := decodePlan(raw)
	if err != nil {
		t.Fatalf("decodePlan failed: %v", err)
	}
	if !plan.Identity.IdentityConfirmed {
		t.Fatal("expected IdentityConfirmed=true")
	}
	if !workflow.ValidID(plan.Identity.SubjectID) {
		t.Fatalf("SubjectID %q is not a valid workflow ID", plan.Identity.SubjectID)
	}
	if !strings.HasPrefix(plan.Identity.SubjectID, "playlist:album:") {
		t.Fatalf("unexpected SubjectID prefix: %q", plan.Identity.SubjectID)
	}
	// Wait for the real identify worker to complete without ErrInvalidRequest/recovery_required.
	deadline := time.Now().Add(5 * time.Second)
	for {
		task, err := a.tasks.Get(job.ActiveTaskID)
		if err != nil || task == nil {
			t.Fatalf("tasks.Get(%q) failed: %v", job.ActiveTaskID, err)
		}
		if task.State == "completed" {
			if task.ErrorClass != "" {
				t.Fatalf("identify completed with unexpected error class %q: %s", task.ErrorClass, task.Message)
			}
			if task.FollowupCount < 1 {
				t.Fatalf("expected identify to queue search followup, got FollowupCount=%d", task.FollowupCount)
			}
			break
		}
		if task.State == "failed" || task.State == "recovery_required" {
			t.Fatalf("identify failed with state=%q error_class=%q message=%q", task.State, task.ErrorClass, task.Message)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for identify to complete: state=%q exec=%q msg=%q", task.State, task.Execution, task.Message)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWebJSFixesIssue34(t *testing.T) {
	if !strings.Contains(appJS, "var libraryAutomation = null;") {
		t.Fatal("appJS missing explicit 'var libraryAutomation = null;' declaration")
	}
	if !strings.Contains(appJS, `(reqView === "tasks" && taskFilter === "review")`) {
		t.Fatal("appJS missing tasks+review filter check for /v1/jobs?review=1&counts=1")
	}
}

func TestAppleMusicWrapperLoginVerifyAcceptsAwaitingTwoFactor(t *testing.T) {
	wrapper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/login/verify", "/v1/auth/verify", "/session/verify":
			_, _ = w.Write([]byte(`{"ok":true,"session_id":"w-sess-1","state":"authenticated","message":"verified"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"healthy":true,"state":"authenticated","account_email":"test@example.com"}`))
		}
	}))
	defer wrapper.Close()
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", wrapper.URL)

	a := newApp(t)
	a.appleMusicLoginMu.Lock()
	if a.appleMusicLoginSessions == nil {
		a.appleMusicLoginSessions = map[string]*appleMusicLoginSession{}
	}
	a.appleMusicLoginSessions["sess-2fa"] = &appleMusicLoginSession{
		ID:               "sess-2fa",
		WrapperSessionID: "w-sess-1",
		State:            applemusicwrapper.LoginStateAwaitingTwoFactor,
		ExpiresAt:        a.currentNow().Add(5 * time.Minute),
	}
	a.appleMusicLoginMu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/api/applemusic/wrapper/login/verify", bytes.NewBufferString(`{"session_id":"sess-2fa","code":"123456"}`))
	req.SetBasicAuth("musicops", "test-password-16b")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusConflict {
		t.Fatalf("verify rejected LoginStateAwaitingTwoFactor with 409: %s", rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("verify status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
}

func TestListeningServicePerAppIsolation(t *testing.T) {
	a1 := newApp(t)
	a2 := newApp(t)
	s1 := a1.listeningService()
	s2 := a2.listeningService()
	if s1 == s2 {
		t.Fatal("expected distinct listening.Service instances per App")
	}
	if s1 != a1.listeningService() {
		t.Fatal("expected same listening.Service on repeated calls to same App")
	}
	if s1.Tokens == s2.Tokens {
		t.Fatal("expected isolated TokenStore per App")
	}
}

func TestSameOriginMutationAllowedUsesAPIKey(t *testing.T) {
	const apiKey = "super-secret-api-key-123456"
	t.Setenv("MUSICOPS_API_KEY", apiKey)

	// Cross-origin with legacy unused X-MusicOps-Key must be rejected
	reqLegacy := httptest.NewRequest(http.MethodPost, "/v1/search", nil)
	reqLegacy.Host = "127.0.0.1:8080"
	reqLegacy.Header.Set("Origin", "https://evil.example")
	reqLegacy.Header.Set("X-MusicOps-Key", apiKey)
	if sameOriginMutationAllowed(reqLegacy) {
		t.Fatal("sameOriginMutationAllowed must not exempt unused X-MusicOps-Key")
	}

	// Cross-origin with wrong X-API-Key must be rejected
	reqWrong := httptest.NewRequest(http.MethodPost, "/v1/search", nil)
	reqWrong.Host = "127.0.0.1:8080"
	reqWrong.Header.Set("Origin", "https://evil.example")
	reqWrong.Header.Set("X-API-Key", "wrong-key-value-123456")
	if sameOriginMutationAllowed(reqWrong) {
		t.Fatal("sameOriginMutationAllowed must reject wrong X-API-Key")
	}

	// Cross-origin with valid X-API-Key must be allowed
	reqValid := httptest.NewRequest(http.MethodPost, "/v1/search", nil)
	reqValid.Host = "127.0.0.1:8080"
	reqValid.Header.Set("Origin", "https://evil.example")
	reqValid.Header.Set("X-API-Key", apiKey)
	if !sameOriginMutationAllowed(reqValid) {
		t.Fatal("sameOriginMutationAllowed must allow valid X-API-Key")
	}
}

func TestAppleMusicCookiesRefreshReportsRealSubscriptionActive(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	a := newApp(t)
	t.Setenv("MUSICOPS_APPLE_DEVELOPER_TOKEN", "test-developer-token")
	amp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/me/account" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"attributes":{"storefront":"jp","subscription":{"active":false}}}}`))
	}))
	defer amp.Close()
	a.appleMusicBases = map[string]string{"amp": amp.URL, "web": amp.URL}

	payload := map[string]any{
		"content": `[{"name":"media-user-token","value":"apple-refresh-token-inactive","domain":"music.apple.com","path":"/","secure":true,"httpOnly":true,"expirationDate":2000000000}]`,
		"format":  "auto",
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/applemusic/cookies/refresh", bytes.NewReader(raw))
	req.SetBasicAuth("musicops", "test-password-16b")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK                 bool   `json:"ok"`
		Valid              bool   `json:"valid"`
		SubscriptionActive bool   `json:"subscription_active"`
		Storefront         string `json:"storefront"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || !resp.Valid {
		t.Fatalf("expected ok=true valid=true, got %+v", resp)
	}
	if resp.SubscriptionActive {
		t.Fatalf("expected subscription_active=false, got true: %s", rec.Body.String())
	}
}

func TestFetchPlaylistIncludeTracksContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"cdlist":[{"dissname":"Test List","songlist":[
			{"songname":"Track One","singer":[{"name":"Artist A"}],"albumname":"Album X","interval":215},
			{"songname":"Track Two","singer":[{"name":"Artist B"}],"albumname":"Album Y","interval":180}
		]}]}`))
	}))
	defer server.Close()

	a := newApp(t)
	// Default (include_tracks omitted) must not include "tracks"
	defaultResp := post(t, a, "/v1/playlists/fetch", map[string]any{
		"platform":    "qqmusic",
		"playlist_id": "123456",
		"base_url":    server.URL,
	})
	if _, exists := defaultResp["tracks"]; exists {
		t.Fatalf("expected tracks to be omitted when include_tracks is false/omitted, got %v", defaultResp["tracks"])
	}

	// include_tracks: true must return tracks array with title, artist, album, duration_ms
	withTracks := post(t, a, "/v1/playlists/fetch", map[string]any{
		"platform":       "qqmusic",
		"playlist_id":    "123456",
		"base_url":       server.URL,
		"include_tracks": true,
	})
	rawTracks, ok := withTracks["tracks"].([]any)
	if !ok || len(rawTracks) != 2 {
		t.Fatalf("expected 2 tracks, got %#v", withTracks["tracks"])
	}
	first, ok := rawTracks[0].(map[string]any)
	if !ok {
		t.Fatalf("unexpected track element: %#v", rawTracks[0])
	}
	if first["title"] != "Track One" || first["artist"] != "Artist A" || first["album"] != "Album X" {
		t.Fatalf("unexpected first track metadata: %#v", first)
	}
	if first["duration_ms"] != float64(215000) {
		t.Fatalf("expected duration_ms=215000, got %#v", first["duration_ms"])
	}
}
