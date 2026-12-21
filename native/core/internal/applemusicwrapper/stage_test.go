package applemusicwrapper

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func fakeELF(machine byte) []byte {
	buf := make([]byte, 64)
	copy(buf, []byte{0x7f, 'E', 'L', 'F', 2, 1})
	buf[18] = machine
	return buf
}

func writeTestFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func makeZip(t *testing.T, path string, entries map[string][]byte) {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, data := range entries {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, buf.Bytes(), 0o600)
}

func sha256String(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestStageWrapperV2RootFSVerifiesAPKAndPreservesSession(t *testing.T) {
	t.Setenv("MUSICOPS_WRAPPER_V2_ARCH", "")
	assets := t.TempDir()
	worker := fakeELF(62)
	libcxx := append(fakeELF(62), []byte("libcxx")...)
	corelib := append(fakeELF(62), []byte("core")...)
	linker := append(fakeELF(62), []byte("linker")...)
	libc := append(fakeELF(62), []byte("libc")...)
	baseManifest := []byte("base-manifest")
	splitManifest := []byte("split-manifest")
	profile := WrapperV2Profile{
		Architecture:        "x86_64",
		Profile:             "apple-music-test-x86_64",
		ContextProfile:      "apple-music-test-x86_64",
		ContextSupported:    true,
		ELFMachine:          62,
		APKSplit:            "split_config.x86_64.apk",
		BaseManifestSHA256:  sha256String(baseManifest),
		SplitManifestSHA256: sha256String(splitManifest),
		AppleLibraries: map[string]string{
			"libc++_shared.so": sha256String(libcxx),
			"libCoreLSKD.so":   sha256String(corelib),
		},
		AndroidSystem: map[string]string{
			"bin/linker64":  sha256String(linker),
			"lib64/libc.so": sha256String(libc),
		},
	}
	profileRaw, _ := json.Marshal(profile)
	writeTestFile(t, filepath.Join(assets, "profiles", "apple-music-1109-x86_64.json"), profileRaw, 0o600)
	writeTestFile(t, filepath.Join(assets, "wrapperd"), []byte("wrapperd"), 0o755)
	writeTestFile(t, filepath.Join(assets, "worker-launch"), []byte("launcher"), 0o755)
	writeTestFile(t, filepath.Join(assets, "apple-music-worker"), worker, 0o755)
	writeTestFile(t, filepath.Join(assets, "ca-certificates.crt"), []byte("-----BEGIN CERTIFICATE-----\n"), 0o644)
	systemDir := filepath.Join(assets, "vendor", "android-system", "x86_64")
	writeTestFile(t, filepath.Join(systemDir, "bin", "linker64"), linker, 0o755)
	writeTestFile(t, filepath.Join(systemDir, "lib64", "libc.so"), libc, 0o644)

	apkPath := filepath.Join(t.TempDir(), "apple-music.apk")
	makeZip(t, apkPath, map[string][]byte{
		"AndroidManifest.xml":         baseManifest,
		"lib/x86_64/libc++_shared.so": libcxx,
		"lib/x86_64/libCoreLSKD.so":   corelib,
		"assets/extra-padding.bin":    []byte("one"),
	})
	rootfs := filepath.Join(filepath.Dir(apkPath), "rootfs")
	if !WrapperV2RuntimeReady(assets) {
		t.Fatal("runtime not ready before staging")
	}
	if err := StageWrapperV2RootFS(apkPath, rootfs, assets); err != nil {
		t.Fatalf("stage: %v", err)
	}
	for _, rel := range []string{
		"system/bin/apple-music-worker",
		"system/lib64/libc++_shared.so",
		"system/lib64/libCoreLSKD.so",
		"system/bin/linker64",
		"system/lib64/libc.so",
		"etc/ssl/certs/ca-certificates.crt",
		"worker-profile.json",
		"data/data/com.apple.android.music/files",
	} {
		if _, err := os.Stat(filepath.Join(rootfs, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	if !WrapperV2Ready(apkPath, rootfs, assets) {
		t.Fatal("wrapper-v2 not ready after staging")
	}
	sessionFile := filepath.Join(rootfs, "data", "data", "com.apple.android.music", "files", "session.json")
	writeTestFile(t, sessionFile, []byte("keep-me"), 0o600)

	// Re-stage a new APK (different digest): the session/device state must survive.
	makeZip(t, apkPath, map[string][]byte{
		"AndroidManifest.xml":         splitManifest,
		"lib/x86_64/libc++_shared.so": libcxx,
		"lib/x86_64/libCoreLSKD.so":   corelib,
		"assets/extra-padding.bin":    []byte("two"),
	})
	if err := StageWrapperV2RootFS(apkPath, rootfs, assets); err != nil {
		t.Fatalf("restage: %v", err)
	}
	data, err := os.ReadFile(sessionFile)
	if err != nil || string(data) != "keep-me" {
		t.Fatalf("session data not preserved: %q err=%v", data, err)
	}

	// Wrong library hash must fail closed and keep the existing rootfs intact.
	badAPK := filepath.Join(t.TempDir(), "bad.apk")
	makeZip(t, badAPK, map[string][]byte{
		"AndroidManifest.xml":         splitManifest,
		"lib/x86_64/libc++_shared.so": append(fakeELF(62), []byte("wrong")...),
		"lib/x86_64/libCoreLSKD.so":   corelib,
	})
	if err := StageWrapperV2RootFS(badAPK, rootfs, assets); err == nil {
		t.Fatal("tampered APK accepted")
	}
	if data, err := os.ReadFile(sessionFile); err != nil || string(data) != "keep-me" {
		t.Fatalf("existing rootfs damaged after rejected APK: %q err=%v", data, err)
	}
}
