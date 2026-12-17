package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMediaScrobbleLastFM(t *testing.T) {
	var method, track, track0 string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method = r.PostForm.Get("method")
		track = r.PostForm.Get("track")
		track0 = r.PostForm.Get("track[0]")
		if method == "track.updateNowPlaying" {
			io.WriteString(w, `{"nowplaying":{"artist":"周杰伦"}}`)
			return
		}
		io.WriteString(w, `{"scrobbles":{"scrobble":[{"ignoredMessage":{"code":"0"}}]}}`)
	}))
	defer upstream.Close()
	application := newApp(t)
	application.mediaScrobbleHTTPClient = upstream.Client()
	application.mediaLastFMBase = upstream.URL

	body := post(t, application, "/v1/media/scrobble/lastfm", map[string]any{
		"api_key": "test-key", "shared_secret": "test-secret", "session_key": "test-session",
		"tracks": []map[string]any{{"artist": "周杰伦", "title": "晴天", "album": "叶惠美", "duration_ms": 269000}},
	})
	if body["ok"] != true || body["service"] != "lastfm" || body["submitted"] != float64(1) || method != "track.scrobble" || track0 != "晴天" {
		t.Fatalf("unexpected scrobble response: %v method=%s track=%s", body, method, track)
	}
	delivered, _ := body["delivered"].([]any)
	if len(delivered) != 1 {
		t.Fatalf("unexpected delivered: %v", body)
	}

	body = post(t, application, "/v1/media/scrobble/lastfm", map[string]any{
		"playing": true, "api_key": "test-key", "shared_secret": "test-secret", "session_key": "test-session",
		"tracks": []map[string]any{{"artist": "周杰伦", "title": "晴天"}},
	})
	if body["ok"] != true || body["playing"] != true || method != "track.updateNowPlaying" {
		t.Fatalf("unexpected nowplaying response: %v method=%s", body, method)
	}
	// Missing credentials must be refused before any request.
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/scrobble/lastfm", strings.NewReader(`{"tracks":[{"artist":"A","title":"T"}]}`))
	req.SetBasicAuth("musicops", "test-password-16b")
	req.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("missing credentials should be 400: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMediaScrobbleListenBrainz(t *testing.T) {
	var payload map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token lbtoken" {
			t.Errorf("unexpected auth: %q", r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &payload)
		io.WriteString(w, `{"status":"ok"}`)
	}))
	defer upstream.Close()
	application := newApp(t)
	application.mediaScrobbleHTTPClient = upstream.Client()
	application.mediaListenBrainzBase = upstream.URL
	body := post(t, application, "/v1/media/scrobble/listenbrainz", map[string]any{
		"token": "lbtoken", "tracks": []map[string]any{{"artist": "周杰伦", "title": "晴天"}},
	})
	if body["ok"] != true || body["submitted"] != float64(1) || payload["listen_type"] != "single" {
		t.Fatalf("unexpected listenbrainz response: %v payload=%v", body, payload)
	}
	recorder := getAuth(t, application, "/v1/media/scrobble/status")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "listenbrainz") {
		t.Fatalf("unexpected status: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMediaScrobbleClientUsesEgressClient(t *testing.T) {
	application := newApp(t)
	client := application.mediaScrobbleClient()
	if client == nil || client == http.DefaultClient {
		t.Fatalf("scrobble client must use the egress client, got %v", client)
	}
	if client.Timeout <= 0 {
		t.Fatalf("scrobble client should have a timeout, got %v", client.Timeout)
	}
	if again := application.mediaScrobbleClient(); again != client {
		t.Fatal("egress client should be cached on the App")
	}
}

func TestMediaScrobbleThresholdFilter(t *testing.T) {
	requests := 0
	var submittedTitle string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_ = r.ParseForm()
		submittedTitle = r.PostForm.Get("track[0]")
		io.WriteString(w, `{"scrobbles":{"scrobble":[{"ignoredMessage":{"code":"0"}}]}}`)
	}))
	defer upstream.Close()
	application := newApp(t)
	application.mediaScrobbleHTTPClient = upstream.Client()
	application.mediaLastFMBase = upstream.URL

	body := post(t, application, "/v1/media/scrobble/lastfm", map[string]any{
		"api_key": "k", "shared_secret": "s", "session_key": "u", "require_threshold": true,
		"tracks": []map[string]any{
			{"artist": "A", "title": "太短", "duration_ms": 200000, "played_seconds": 50},
			{"artist": "A", "title": "合格", "duration_ms": 200000, "played_seconds": 100},
		},
	})
	if body["ok"] != true || body["submitted"] != float64(1) || body["skipped_count"] != float64(1) {
		t.Fatalf("unexpected filtered response: %v", body)
	}
	if submittedTitle != "合格" {
		t.Fatalf("upstream received %q instead of qualified track", submittedTitle)
	}
	if delivered, _ := body["delivered"].([]any); len(delivered) != 1 || delivered[0] != "1" {
		t.Fatalf("delivered key should keep original index 1: %v", body)
	}
	skipped, _ := body["skipped"].([]any)
	if len(skipped) != 1 {
		t.Fatalf("unexpected skipped list: %v", body)
	}
	if row, _ := skipped[0].(map[string]any); row["reason"] != "below_threshold" || row["key"] != "0" {
		t.Fatalf("unexpected skipped row: %v", row)
	}

	// 缺少 played_seconds 且要求门槛时跳过，不触发上游请求。
	before := requests
	body = post(t, application, "/v1/media/scrobble/lastfm", map[string]any{
		"api_key": "k", "shared_secret": "s", "session_key": "u", "require_threshold": true,
		"tracks": []map[string]any{{"artist": "A", "title": "无秒数", "duration_ms": 200000}},
	})
	if body["ok"] != true || body["submitted"] != float64(0) || requests != before {
		t.Fatalf("missing played seconds should be skipped without upstream call: %v requests=%d", body, requests)
	}
	if skipped, _ := body["skipped"].([]any); len(skipped) != 1 {
		t.Fatalf("unexpected skipped list: %v", body)
	}

	// 非法 played_seconds 明确返回 400。
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/media/scrobble/lastfm", strings.NewReader(`{"api_key":"k","shared_secret":"s","session_key":"u","tracks":[{"artist":"A","title":"T","played_seconds":0}]}`))
	req.SetBasicAuth("musicops", "test-password-16b")
	req.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid played_seconds should be 400: %d %s", recorder.Code, recorder.Body.String())
	}
}
