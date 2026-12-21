package gamdl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
