package smoke

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeManifestFor(t *testing.T, root string, paths ...string) {
	t.Helper()
	entries := []map[string]any{}
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		entries = append(entries, map[string]any{
			"path": filepath.ToSlash(rel), "size": len(data),
			"sha256": hex.EncodeToString(sum[:]),
		})
	}
	raw, _ := json.Marshal(entries)
	writeFile(t, filepath.Join(root, "manifest.json"), string(raw))
}

func TestCheckManifestAllowsNestedBundleCodeSignatures(t *testing.T) {
	for _, sigDir := range []string{
		"Contents/_CodeSignature",
		filepath.Join("Nested.app", "Contents", "_CodeSignature"),
		filepath.Join("Foo.framework", "_CodeSignature"),
		filepath.Join("Foo.framework", "Versions", "A", "_CodeSignature"),
	} {
		t.Run(filepath.ToSlash(sigDir), func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "musicops"), "core-binary")
			writeFile(t, filepath.Join(root, "manifest.json"), "placeholder")
			writeFile(t, filepath.Join(root, sigDir, "CodeResources"), "signature")
			writeManifestFor(t, root, "musicops")
			if err := CheckManifest(root, "manifest.json", true); err != nil {
				t.Fatalf("valid macOS signature dir %s was rejected: %v", sigDir, err)
			}
		})
	}
}

func TestCheckManifestRejectsOrdinaryCodeSignatureDirs(t *testing.T) {
	for _, sigDir := range []string{
		filepath.Join("assets", "_CodeSignature"),
		filepath.Join("tools", "_CodeSignature"),
	} {
		t.Run(filepath.ToSlash(sigDir), func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "musicops"), "core-binary")
			writeFile(t, filepath.Join(root, sigDir, "hidden.txt"), "hidden")
			writeManifestFor(t, root, "musicops")
			if err := CheckManifest(root, "manifest.json", true); err == nil {
				t.Fatalf("ordinary %s directory hid an unlisted file", sigDir)
			}
		})
	}
}

func TestCheckManifestAllowsInternalDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "musicops"), "core-binary")
	target := filepath.Join("Contents", "Frameworks", "Foo.framework", "Versions", "A", "Resources")
	writeFile(t, filepath.Join(root, target, "data.txt"), "resource")
	link := filepath.Join(root, "Contents", "Frameworks", "Foo.framework", "Versions", "Current")
	if err := os.Symlink("A", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeManifestFor(t, root, "musicops", filepath.Join(target, "data.txt"))
	if err := CheckManifest(root, "manifest.json", true); err != nil {
		t.Fatalf("internal directory symlink was rejected: %v", err)
	}
}

func TestCheckManifestRejectsEscapingDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(root, "musicops"), "core-binary")
	writeFile(t, filepath.Join(outside, "hidden.dll"), "hidden")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeManifestFor(t, root, "musicops")
	if err := CheckManifest(root, "manifest.json", true); err == nil {
		t.Fatal("directory symlink escaping the bundle was accepted")
	}
}

func TestCheckManifestRejectsBrokenDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "musicops"), "core-binary")
	if err := os.Symlink("missing-target", filepath.Join(root, "broken")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeManifestFor(t, root, "musicops")
	if err := CheckManifest(root, "manifest.json", true); err == nil {
		t.Fatal("broken directory symlink was accepted")
	}
}
