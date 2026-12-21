package gamdl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBuildArgsUsesHighestQualityAndPrivateCookiePath(t *testing.T) {
	args := BuildArgs(Config{
		CookiePath:    "/tmp/cookies.txt",
		OutputDir:     "/tmp/out",
		TempDir:       "/tmp/work",
		CodecPriority: "alac,aac-web",
		Storefront:    "cn",
	}, "https://music.apple.com/cn/album/x/1?i=2")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--no-config-file",
		"--cookies-path /tmp/cookies.txt",
		"--output-path /tmp/out",
		"--temp-path /tmp/work",
		"--song-codec-priority alac,aac-web",
		"--synced-lyrics-format lrc",
		"--log-level ERROR",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	if args[len(args)-1] != "https://music.apple.com/cn/album/x/1?i=2" {
		t.Fatalf("url must be last: %v", args)
	}
	if strings.Contains(joined, "secret-token") {
		t.Fatal("cookie value must never be on the command line")
	}
}

func TestNormalizeCodecPriorityFallsBackToALAC(t *testing.T) {
	if got := NormalizeCodecPriority(""); got != "alac" {
		t.Fatalf("empty=%q", got)
	}
	if got := NormalizeCodecPriority("bogus, aac-web , alac,alac"); got != "aac-web,alac" {
		t.Fatalf("got=%q", got)
	}
}

func TestClassifyFailureDetectsExpiredLogin(t *testing.T) {
	cases := []string{
		"HTTP 401 Unauthorized",
		"403 Forbidden",
		"cookies expired",
		"Invalid cookies",
		"please login required",
		"media-user-token is missing",
		"no active subscription",
	}
	for _, text := range cases {
		err := ClassifyFailure(text, errors.New("exit status 1"))
		if !errors.Is(err, ErrAuthExpired) {
			t.Fatalf("%q was not classified as auth: %v", text, err)
		}
	}
	err := ClassifyFailure("network reset while reading segment", errors.New("exit status 2"))
	if errors.Is(err, ErrAuthExpired) || !strings.Contains(err.Error(), "network reset") {
		t.Fatalf("unrelated failure misclassified: %v", err)
	}
}

func TestRunInvokesFakeGamdlAndFindsAudio(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	cookie := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(cookie, []byte("cookie"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "gamdl")
	body := "#!/bin/sh\nout=\"\"\nwhile [ $# -gt 0 ]; do case \"$1\" in --output-path) out=\"$2\"; shift 2;; *) shift;; esac; done\nmkdir -p \"$out/Artist/Album\"\nprintf 'fLaC' > \"$out/Artist/Album/track.flac\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), Config{
		Bin: script, CookiePath: cookie, OutputDir: out, TempDir: filepath.Join(dir, "work"),
	}, "https://music.apple.com/cn/album/x/1?i=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) != 1 || !strings.HasSuffix(result.Files[0], "track.flac") {
		t.Fatalf("files=%v", result.Files)
	}
}

func TestRunRedactsSecretsFromFailureOutput(t *testing.T) {
	dir := t.TempDir()
	cookie := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(cookie, []byte("cookie"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "gamdl")
	body := "#!/bin/sh\necho 'cookies expired: secret-token-value'\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), Config{
		Bin: script, CookiePath: cookie, OutputDir: filepath.Join(dir, "out"), TempDir: dir,
	}, "https://music.apple.com/cn/album/x/1?i=2", []string{"secret-token-value"})
	if !errors.Is(err, ErrAuthExpired) {
		t.Fatalf("err=%v", err)
	}
	if strings.Contains(result.Output, "secret-token-value") || strings.Contains(err.Error(), "secret-token-value") {
		t.Fatalf("secret leaked: output=%q err=%v", result.Output, err)
	}
}

func TestValidateOutputURL(t *testing.T) {
	if err := ValidateOutputURL("https://music.apple.com/cn/album/x/1?i=2"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"http://music.apple.com/x", "https://evil.example/x", "https://127.0.0.1/x"} {
		if err := ValidateOutputURL(raw); err == nil {
			t.Fatalf("%q accepted", raw)
		}
	}
}

func TestWrapperEnvPassesOnlyConfiguredSettings(t *testing.T) {
	env := WrapperEnv(Config{
		WrapperURL:        "http://127.0.0.1:8090",
		WrapperAccountURL: "https://account.example.test/me",
		CodecPriority:     "alac,aac-web",
	})
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"MUSICOPS_GAMDL_WRAPPER_URL=http://127.0.0.1:8090",
		"MUSICOPS_WRAPPER_ACCOUNT_URL=https://account.example.test/me",
		"MUSICOPS_GAMDL_CODEC_PRIORITY=alac,aac-web",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %v", want, env)
		}
	}
	empty := WrapperEnv(Config{})
	if len(empty) != 1 || empty[0] != "MUSICOPS_GAMDL_CODEC_PRIORITY=alac" {
		t.Fatalf("empty wrapper env=%v", empty)
	}
}

func TestRunPassesWrapperEnvToSubprocess(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	cookie := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(cookie, []byte("cookie"), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "gamdl")
	body := "#!/bin/sh\nout=\"\"\nwhile [ $# -gt 0 ]; do case \"$1\" in --output-path) out=\"$2\"; shift 2;; *) shift;; esac; done\nprintf '%s\\n' \"$MUSICOPS_GAMDL_WRAPPER_URL\" \"$MUSICOPS_WRAPPER_ACCOUNT_URL\" \"$MUSICOPS_GAMDL_CODEC_PRIORITY\" > \"" + envFile + "\"\nmkdir -p \"$out/Artist/Album\"\nprintf 'fLaC' > \"$out/Artist/Album/track.flac\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), Config{
		Bin: script, CookiePath: cookie, OutputDir: out, TempDir: filepath.Join(dir, "work"),
		WrapperURL: "http://127.0.0.1:8090", WrapperAccountURL: "https://account.example.test/me",
		CodecPriority: "alac,aac-web",
	}, "https://music.apple.com/cn/album/x/1?i=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"http://127.0.0.1:8090",
		"https://account.example.test/me",
		"alac,aac-web",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("subprocess env missing %q: %q", want, got)
		}
	}
}

func TestValidateWrapperURLRejectsPublicHosts(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:8090", "http://localhost:8090", "http://10.0.0.5:8090",
		"http://apple-music-wrapper:8090", "http://host.docker.internal:8090",
	} {
		if err := ValidateWrapperURL(raw); err != nil {
			t.Fatalf("%q rejected: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://8.8.8.8:8090", "https://wrapper.example.com", "ftp://127.0.0.1:8090",
		"http://user:pass@127.0.0.1:8090",
	} {
		if err := ValidateWrapperURL(raw); err == nil {
			t.Fatalf("%q accepted", raw)
		}
	}
}

func TestProbeWrapperHealthAndAccount(t *testing.T) {
	var authorized atomic.Bool
	authorized.Store(true)
	var sawHealth atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			sawHealth.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"configured":true,"account_configured":true,"alac_ready":true}`))
		case "/v1/account":
			if authorized.Load() {
				_, _ = w.Write([]byte(`{"ok":true,"logged_in":true,"alac_ready":true,"code":"WRAPPER_ACCOUNT_VALID"}`))
			} else {
				_, _ = w.Write([]byte(`{"ok":false,"logged_in":false,"alac_ready":false,"code":"APPLEMUSIC_WRAPPER_AUTH_FAILED","message":"HTTP 401"}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	status, err := ProbeWrapper(context.Background(), server.URL, server.Client())
	if err != nil || !status.Healthy || !status.ALACReady || !status.LoggedIn || status.Code != "WRAPPER_ACCOUNT_VALID" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	authorized.Store(false)
	status, err = ProbeWrapper(context.Background(), server.URL, server.Client())
	if err != nil || !status.Healthy || status.ALACReady || status.LoggedIn || status.Code != "APPLEMUSIC_WRAPPER_AUTH_FAILED" {
		t.Fatalf("expired status=%+v err=%v", status, err)
	}
	if _, err := ProbeWrapper(context.Background(), "https://wrapper.example.com", server.Client()); err == nil {
		t.Fatal("public wrapper URL was probed")
	}
	if sawHealth.Load() < 2 {
		t.Fatalf("health probes=%d", sawHealth.Load())
	}
}

func TestSanitizeEnvRemovesMusicOpsSecrets(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"MUSICOPS_GAMDL_WRAPPER_URL=http://127.0.0.1:8090",
		"MUSICOPS_WRAPPER_ACCOUNT_TOKEN=secret-token",
		"MUSICOPS_GAMDL_COOKIES_PATH=/tmp/cookie.txt",
		"HOME=/tmp",
	}
	clean := SanitizeEnv(base)
	joined := strings.Join(clean, "\n")
	if strings.Contains(joined, "MUSICOPS_") || strings.Contains(joined, "secret-token") {
		t.Fatalf("secret env leaked: %v", clean)
	}
	if !strings.Contains(joined, "PATH=/usr/bin") || !strings.Contains(joined, "HOME=/tmp") {
		t.Fatalf("safe env removed: %v", clean)
	}
}
