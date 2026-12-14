package releasegate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	dir := filepath.Dir(file)
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, ".github", "workflows", "desktop-release.yml")
		if _, err := os.Stat(candidate); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("desktop release workflow not found")
	return ""
}

func readWorkflow(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(repoRoot(t), ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func requireText(t *testing.T, body, fragment string) {
	t.Helper()
	if !strings.Contains(body, fragment) {
		t.Fatalf("missing %q", fragment)
	}
}

func TestDesktopReleasePublishesOnlyAfterAllThreePlatforms(t *testing.T) {
	desktop := readWorkflow(t, "desktop-release.yml")
	macos := readWorkflow(t, "macos-release.yml")
	docker := readWorkflow(t, "docker-release.yml")
	nativeCore := readWorkflow(t, "native-core.yml")
	requireText(t, desktop, "branches: ['codex/release-*']")
	requireText(t, desktop, "workflow_dispatch:")
	requireText(t, desktop, "pull_request:")
	publishIf := "if: (github.event_name == 'push' || (github.event_name == 'workflow_dispatch' && inputs.publish)) && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/heads/codex/release-'))"
	if strings.Count(desktop, publishIf) != 2 {
		t.Fatalf("publish and Docker latest must both be limited to main or release-branch publication, count=%d", strings.Count(desktop, publishIf))
	}
	requireText(t, desktop, "uses: ./.github/workflows/native-core.yml")
	requireText(t, desktop, "needs: [native_core, windows, macos, linux]")
	requireText(t, desktop, "name: Publish only the complete verified desktop release")
	requireText(t, desktop, "needs: [publish, linux]")
	requireText(t, desktop, "name: Advance Docker latest after the complete release")
	requireText(t, desktop, "musicops-desktop-publication")
	requireText(t, desktop, "cancel-in-progress: ${{ github.event_name == 'pull_request' }}")
	requireText(t, desktop, "push_image: ${{ (github.event_name == 'push' || (github.event_name == 'workflow_dispatch' && inputs.publish)) && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/heads/codex/release-')) }}")
	requireText(t, desktop, "'MusicOps '+version")
	requireText(t, desktop, "A release with this version already exists")
	requireText(t, desktop, "draft = api('/releases', {")
	requireText(t, desktop, "release_id = str(draft['id'])")
	if strings.Contains(desktop, "Could not identify the newly created draft") {
		t.Fatal("draft identity must come from the create response, not an eventual-consistency lookup")
	}
	requireText(t, desktop, "name: MusicOps-macOS-arm64")
	requireText(t, desktop, "name: MusicOps-macOS-amd64")
	requireText(t, desktop, "len(core) != 9")
	requireText(t, desktop, "Guard monotonic Docker latest promotion")
	requireText(t, macos, "arch: arm64")
	requireText(t, macos, "arch: amd64")
	requireText(t, macos, "shasum -a 256 -c")
	if strings.Contains(macos, "com.apple.quarantine") {
		t.Fatal("macOS release must not strip Gatekeeper quarantine from unverified binaries")
	}
	requireText(t, macos, "architecture: ${{ matrix.python_arch }}")
	requireText(t, nativeCore, "workflow_call:")
	requireText(t, nativeCore, "'codex/release-*'")
	requireText(t, docker, "platforms: linux/amd64")
	requireText(t, docker, "refusing to overwrite")
	if strings.Contains(docker, "Replacing an unpublished orphan image tag") {
		t.Fatal("docker release must not overwrite existing image tags")
	}
	requireText(t, docker, "push_image:")
	if strings.Count(docker, "if: inputs.push_image") < 2 {
		t.Fatal("Docker login and push must both stay behind push_image")
	}
	requireText(t, docker, "!inputs.push_image")
}
