package main

import (
	"os"
	"strings"
	"testing"
)

// TestDockerfileDoesNotPrecreateStateDirChildren guards against the 1.1.5
// regression: the image created /config/profile/state/native/applemusic-wrapper
// before the core ran, so the first-open data engine saw a non-empty directory
// without its owner marker and refused it as foreign, leaving the container
// unhealthy. The APK subdirectory must be created at runtime after open.
func TestDockerfileBuildsRealWrapperV2OnLoopback(t *testing.T) {
	raw, err := os.ReadFile("../../../../docker/Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"glomatico/wrapper-v2.git",
		"c87379dc611e48d92d7dbd55d70ec337b0b12dab",
		"/src/target/x86_64-unknown-linux-gnu/release/wrapperd",
		"/opt/musicops/wrapper-v2/apple-music-worker",
		"worker-launch",
		"MUSICOPS_WRAPPER_LISTEN=127.0.0.1:18080",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("Dockerfile is missing real wrapper-v2 packaging marker %q", want)
		}
	}
}

func TestDockerfileDoesNotPrecreateStateDirChildren(t *testing.T) {
	raw, err := os.ReadFile("../../../../docker/Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	for i, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, "mkdir") {
			continue
		}
		if strings.Contains(trimmed, "/config/profile/state/native/") {
			t.Fatalf("Dockerfile line %d pre-creates a child of the data engine state directory: %s", i+1, trimmed)
		}
	}
}
