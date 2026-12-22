package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/gamdl"
	"github.com/wsdbb72/MusicOps/native/core/internal/testutil/gamdlfake"
)

const appleMusicTestCookie = `[
 {"name":"media-user-token","value":"apple-secret-token","domain":"music.apple.com","path":"/","secure":true,"httpOnly":true,"expirationDate":2000000000},
 {"name":"dsid","value":"123456","domain":"music.apple.com","path":"/","secure":true,"expirationDate":2000000000}
]`

// setAppleMusicTestCookieFile uses MUSICOPS_GAMDL_COOKIES_PATH so the feature
// tests do not depend on the macOS Keychain used by the Vault.
func setAppleMusicTestCookieFile(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cookies.json")
	if err := os.WriteFile(path, []byte(appleMusicTestCookie), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", path)
}

func enableAppleMusicTestSource(t *testing.T, application *App) {
	t.Helper()
	recorder := postCode(t, application, "/v1/settings/streaming/applemusic", map[string]any{"enabled": true})
	if recorder.Code != http.StatusOK {
		t.Fatalf("enable status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func appleMusicProbeServer(t *testing.T, authorized *atomic.Bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/me/account"):
			if !authorized.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Media-User-Token") != "apple-secret-token" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><script>window.__data={"token":"%s"}</script></html>`, strings.Repeat("a", 80))
		}
	}))
}

func TestAppleMusicCookieStatusAlertsOnceAndRecovers(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	authorized := &atomic.Bool{}
	authorized.Store(true)
	server := appleMusicProbeServer(t, authorized)
	defer server.Close()
	application.appleMusicBases = map[string]string{"amp": server.URL, "web": server.URL}

	recorder := getAuth(t, application, "/v1/settings/streaming/applemusic/status")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := decodeBody(t, recorder)
	if body["saved"] != true || body["logged_in"] != true || body["verified"] != true || body["expired"] != false {
		t.Fatalf("valid status=%v", body)
	}
	if strings.Contains(recorder.Body.String(), "apple-secret-token") {
		t.Fatal("cookie value leaked in status response")
	}

	authorized.Store(false)
	body = decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["expired"] != true || body["alert"] != true || body["alert_emitted"] != true {
		t.Fatalf("expired status=%v", body)
	}
	events := decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(1) {
		t.Fatalf("events after first failure=%v", events)
	}
	first := events["events"].([]any)[0].(map[string]any)
	if first["name"] != gamdl.EventCookieInvalid || first["code"] != gamdl.CodeCookieExpired {
		t.Fatalf("event=%v", first)
	}

	// A second poll inside the cooldown must not produce another event.
	body = decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["alert_emitted"] != false {
		t.Fatalf("cooldown did not suppress: %v", body)
	}
	events = decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(1) {
		t.Fatalf("cooldown produced a duplicate: %v", events)
	}

	authorized.Store(true)
	body = decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["logged_in"] != true || body["alert"] != false {
		t.Fatalf("recovered status=%v", body)
	}
	events = decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(2) {
		t.Fatalf("recovery event missing: %v", events)
	}
	last := events["events"].([]any)[1].(map[string]any)
	if last["name"] != gamdl.EventCookieRecovered || last["level"] != "info" {
		t.Fatalf("recovery event=%v", last)
	}
}

func TestAppleMusicCookieWithoutMediaUserTokenIsExpired(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	path := filepath.Join(t.TempDir(), "cookies.json")
	export := `[{"name":"dsid","value":"1","domain":"music.apple.com","path":"/","secure":true}]`
	if err := os.WriteFile(path, []byte(export), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", path)
	body := decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["saved"] != true || body["expired"] != true || body["has_media_user_token"] != false {
		t.Fatalf("status=%v", body)
	}
	if body["code"] != gamdl.CodeCookieExpired {
		t.Fatalf("code=%v", body["code"])
	}
}

func TestAppleMusicMissingCookieReportsMissing(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	body := decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["saved"] != false || body["logged_in"] != false || body["code"] != gamdl.CodeCookieMissing {
		t.Fatalf("status=%v", body)
	}
	events := decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(0) {
		t.Fatalf("missing cookie must not alert: %v", events)
	}
}

func TestGamdlStreamStagesHiResFLAC(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	enableAppleMusicTestSource(t, application)

	fixture := filepath.Join(t.TempDir(), "fixture.flac")
	if err := os.WriteFile(fixture, append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gamdlfake.ModeEnv, gamdlfake.ModeStage)
	t.Setenv(gamdlfake.FixtureEnv, fixture)
	t.Setenv(gamdlfake.FileEnv, "Artist/Album/01 Track.flac")
	t.Setenv("MUSICOPS_GAMDL_BIN", fakeGamdlExecutable(t))

	itunes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"trackId":42,"trackName":"Test Track","artistName":"Test Artist","collectionName":"Test Album","trackTimeMillis":200000,"trackViewUrl":"https://music.apple.com/cn/album/test/1?i=42","artworkUrl100":"https://is1.mzstatic.com/image/thumb/x.jpg"}]}`))
	}))
	defer itunes.Close()
	application.appleMusicBases = map[string]string{"itunes": itunes.URL}

	previousDecoder := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return nil }
	t.Cleanup(func() { streamAudioDecoder = previousDecoder })

	path, note, class, handled := application.tryGamdlStream(context.Background(), SearchPlan{
		RootJobID: "root-gamdl", Query: "Test Artist Test Track",
		ExpectedTitle: "Test Track", ExpectedArtist: "Test Artist",
	})
	if !handled || path == "" {
		t.Fatalf("handled=%v path=%q note=%q class=%q", handled, path, note, class)
	}
	if class != "download" {
		t.Fatalf("class=%q note=%q", class, note)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("staged file missing: %v", err)
	}
	tags, err := readFLACTagsPrefix(path)
	if err != nil || tags == nil {
		t.Fatalf("read staged tags: %v", err)
	}
	if tags.StreamInfo.BitsPerSample != 24 || tags.StreamInfo.SampleRate != 96000 {
		t.Fatalf("staged quality=%d/%d", tags.StreamInfo.BitsPerSample, tags.StreamInfo.SampleRate)
	}
	if !strings.Contains(firstTagValue(tags.Raw, "COMMENT"), "source=applemusic") {
		t.Fatalf("source comment missing: %v", tags.Raw)
	}
}

func TestGamdlAuthFailureMarksCookieInvalid(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	enableAppleMusicTestSource(t, application)

	t.Setenv(gamdlfake.ModeEnv, gamdlfake.ModeAuthFail)
	t.Setenv(gamdlfake.OutputEnv, "cookies expired: 401")
	t.Setenv("MUSICOPS_GAMDL_BIN", fakeGamdlExecutable(t))

	itunes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"trackId":42,"trackName":"Test Track","artistName":"Test Artist","collectionName":"Test Album","trackTimeMillis":200000,"trackViewUrl":"https://music.apple.com/cn/album/test/1?i=42"}]}`))
	}))
	defer itunes.Close()
	application.appleMusicBases = map[string]string{"itunes": itunes.URL}

	path, note, class, handled := application.tryGamdlStream(context.Background(), SearchPlan{
		RootJobID: "root-auth", Query: "Test Artist Test Track",
		ExpectedTitle: "Test Track", ExpectedArtist: "Test Artist",
	})
	if !handled || path != "" || class != "auth" {
		t.Fatalf("handled=%v path=%q class=%q note=%q", handled, path, class, note)
	}
	if strings.Contains(note, "apple-secret-token") {
		t.Fatalf("cookie value leaked in note: %q", note)
	}
	events := decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(1) {
		t.Fatalf("gamdl auth failure did not emit alert: %v", events)
	}
	event := events["events"].([]any)[0].(map[string]any)
	if event["name"] != gamdl.EventCookieInvalid || event["code"] != gamdl.CodeCookieExpired {
		t.Fatalf("event=%v", event)
	}
	health, _ := application.appleMusicHealthSnapshot()
	if !health.State.Invalid {
		t.Fatalf("health state=%+v", health.State)
	}
}

func TestGamdlStreamSkipsSilentlyWhenNotConfigured(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	t.Setenv("MUSICOPS_GAMDL_BIN", "")
	if _, _, _, handled := application.tryGamdlStream(context.Background(), SearchPlan{RootJobID: "root"}); handled {
		t.Fatal("unconfigured gamdl must be skipped")
	}
	status := decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic"))
	if status["ready"] != false || status["saved"] != false {
		t.Fatalf("view=%v", status)
	}
}

func TestAppleMusicSaveEndpointStoresEncryptedCookie(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	recorder := postCode(t, application, "/v1/settings/streaming/applemusic", map[string]any{"cookie_json": appleMusicTestCookie})
	if recorder.Code == http.StatusServiceUnavailable {
		t.Skip("vault keychain is unavailable in this environment")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "apple-secret-token") {
		t.Fatal("cookie value echoed")
	}
	view := decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic"))
	if view["saved"] != true || view["enabled"] != true {
		t.Fatalf("view=%v", view)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
}

func TestAppleMusicWrapperStatusFieldsAlertsAndRecovers(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	enableAppleMusicTestSource(t, application)

	var wrapperHealthy atomic.Bool
	var wrapperAuthorized atomic.Bool
	wrapperHealthy.Store(true)
	wrapperAuthorized.Store(true)
	wrapper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !wrapperHealthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"configured":true,"account_configured":true,"alac_ready":true}`))
		case "/v1/account":
			if !wrapperAuthorized.Load() {
				_, _ = w.Write([]byte(`{"ok":false,"logged_in":false,"alac_ready":false,"code":"APPLEMUSIC_WRAPPER_AUTH_FAILED","message":"wrapper 账号认证失败（HTTP 401）"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"logged_in":true,"alac_ready":true,"code":"WRAPPER_ACCOUNT_VALID"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer wrapper.Close()
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", wrapper.URL)
	t.Setenv("MUSICOPS_WRAPPER_ACCOUNT_URL", "https://account.example.test/me")

	appleAuthorized := &atomic.Bool{}
	appleAuthorized.Store(true)
	appleServer := appleMusicProbeServer(t, appleAuthorized)
	defer appleServer.Close()
	application.appleMusicBases = map[string]string{"amp": appleServer.URL, "web": appleServer.URL}

	view := decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic"))
	if view["wrapper_configured"] != true || view["wrapper_healthy"] != true || view["alac_ready"] != true || view["wrapper_logged_in"] != true {
		t.Fatalf("wrapper view=%v", view)
	}

	wrapperAuthorized.Store(false)
	body := decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["wrapper_healthy"] != true || body["alac_ready"] != false || body["wrapper_code"] != gamdl.CodeWrapperAuthFailed {
		t.Fatalf("expired wrapper status=%v", body)
	}
	events := decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(1) {
		t.Fatalf("wrapper alert events=%v", events)
	}
	first := events["events"].([]any)[0].(map[string]any)
	if first["name"] != gamdl.EventWrapperAuthInvalid || first["code"] != gamdl.CodeWrapperAuthFailed {
		t.Fatalf("wrapper alert=%v", first)
	}
	// Cooldown suppresses duplicate alerts.
	_ = decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	events = decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(1) {
		t.Fatalf("wrapper cooldown duplicate events=%v", events)
	}

	wrapperAuthorized.Store(true)
	body = decodeBody(t, getAuth(t, application, "/v1/settings/streaming/applemusic/status"))
	if body["alac_ready"] != true || body["wrapper_health"].(map[string]any)["invalid"] != false {
		t.Fatalf("recovered wrapper status=%v", body)
	}
	events = decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(2) {
		t.Fatalf("wrapper recovery events=%v", events)
	}
	last := events["events"].([]any)[1].(map[string]any)
	if last["name"] != gamdl.EventWrapperRecovered || last["level"] != "info" {
		t.Fatalf("wrapper recovery=%v", last)
	}

	wrapperHealthy.Store(false)
}

func TestGamdlStreamUsesWrapperV2AuthWithoutCookie(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	enableAppleMusicTestSource(t, application)

	wrapper := newFakeWrapperV2(t)
	wrapper.loggedIn = true
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", wrapper.server.URL)
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", "")
	t.Setenv("MUSICOPS_GAMDL_CODEC_PRIORITY", "")

	fixture := filepath.Join(t.TempDir(), "fixture.flac")
	if err := os.WriteFile(fixture, append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(t.TempDir(), "gamdl-args.txt")
	t.Setenv(gamdlfake.ModeEnv, gamdlfake.ModeStage)
	t.Setenv(gamdlfake.ArgsFileEnv, argsFile)
	t.Setenv(gamdlfake.FixtureEnv, fixture)
	t.Setenv(gamdlfake.FileEnv, "Artist/Album/01 Track.flac")
	t.Setenv("MUSICOPS_GAMDL_BIN", fakeGamdlExecutable(t))

	itunes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"trackId":42,"trackName":"Test Track","artistName":"Test Artist","collectionName":"Test Album","trackTimeMillis":200000,"trackViewUrl":"https://music.apple.com/cn/album/test/1?i=42"}]}`))
	}))
	defer itunes.Close()
	application.appleMusicBases = map[string]string{"itunes": itunes.URL}

	previousDecoder := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return nil }
	t.Cleanup(func() { streamAudioDecoder = previousDecoder })

	path, note, class, handled := application.tryGamdlStream(context.Background(), SearchPlan{
		RootJobID: "root-wrapper-v2", Query: "Test Artist Test Track",
		ExpectedTitle: "Test Track", ExpectedArtist: "Test Artist",
	})
	if !handled || path == "" || class != "download" || !strings.Contains(note, "经 wrapper") {
		t.Fatalf("handled=%v path=%q class=%q note=%q", handled, path, class, note)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		"--auth-mode wrapper",
		"--wrapper-url " + wrapper.server.URL,
		"--song-codec-priority alac-hires,alac-lossless,alac",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("wrapper-v2 args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--cookies-path") || strings.Contains(joined, "--auth-mode cookies") {
		t.Fatalf("wrapper-v2 must not require cookies: %s", joined)
	}
}

func TestGamdlStreamPassesWrapperEnvAndFallsBackWhenUnavailable(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	enableAppleMusicTestSource(t, application)

	var wrapperHealthy atomic.Bool
	wrapperHealthy.Store(true)
	wrapper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !wrapperHealthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"configured":true,"account_configured":true,"alac_ready":true}`))
		case "/v1/account":
			_, _ = w.Write([]byte(`{"ok":true,"logged_in":true,"alac_ready":true,"code":"WRAPPER_ACCOUNT_VALID"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer wrapper.Close()
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", wrapper.URL)
	t.Setenv("MUSICOPS_WRAPPER_ACCOUNT_URL", "https://account.example.test/me")
	t.Setenv("MUSICOPS_GAMDL_CODEC_PRIORITY", "alac,aac-web")

	fixture := filepath.Join(t.TempDir(), "fixture.flac")
	if err := os.WriteFile(fixture, append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "gamdl-env.txt")
	t.Setenv(gamdlfake.ModeEnv, gamdlfake.ModeStage)
	t.Setenv(gamdlfake.FixtureEnv, fixture)
	t.Setenv(gamdlfake.FileEnv, "Artist/Album/01 Track.flac")
	t.Setenv(gamdlfake.EnvFileEnv, envFile)
	t.Setenv("MUSICOPS_GAMDL_BIN", fakeGamdlExecutable(t))

	itunes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"trackId":42,"trackName":"Test Track","artistName":"Test Artist","collectionName":"Test Album","trackTimeMillis":200000,"trackViewUrl":"https://music.apple.com/cn/album/test/1?i=42"}]}`))
	}))
	defer itunes.Close()
	application.appleMusicBases = map[string]string{"itunes": itunes.URL}

	previousDecoder := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return nil }
	t.Cleanup(func() { streamAudioDecoder = previousDecoder })

	path, note, class, handled := application.tryGamdlStream(context.Background(), SearchPlan{
		RootJobID: "root-wrapper", Query: "Test Artist Test Track",
		ExpectedTitle: "Test Track", ExpectedArtist: "Test Artist",
	})
	if !handled || path == "" || class != "download" {
		t.Fatalf("handled=%v path=%q class=%q note=%q", handled, path, class, note)
	}
	if !strings.Contains(note, "经 wrapper") {
		t.Fatalf("note missing wrapper: %q", note)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{wrapper.URL, "https://account.example.test/me", "alac,aac-web"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("gamdl env missing %q: %q", want, raw)
		}
	}

	wrapperHealthy.Store(false)
	path, note, class, handled = application.tryGamdlStream(context.Background(), SearchPlan{
		RootJobID: "root-wrapper-fallback", Query: "Test Artist Test Track",
		ExpectedTitle: "Test Track", ExpectedArtist: "Test Artist",
	})
	if !handled || path == "" || class != "download" {
		t.Fatalf("fallback handled=%v path=%q class=%q note=%q", handled, path, class, note)
	}
	if strings.Contains(note, "经 wrapper") {
		t.Fatalf("fallback note still claims wrapper: %q", note)
	}
	raw, err = os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 3 || lines[0] != "" {
		t.Fatalf("fallback wrapper env was still passed: %q", raw)
	}
	if lines[1] != "" || lines[2] != "alac,aac-web" {
		t.Fatalf("fallback env=%q", raw)
	}
}
