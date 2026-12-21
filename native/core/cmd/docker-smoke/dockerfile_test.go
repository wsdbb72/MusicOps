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
