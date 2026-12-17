package artwork

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArtworkDimensionsRejectMalformedAndReadWebP(t *testing.T) {
	if width, height := dimensions([]byte{0xff, 0xd8, 0xff}, "image/jpeg"); width != 0 || height != 0 {
		t.Fatalf("malformed JPEG dimensions = %dx%d", width, height)
	}
	webp := make([]byte, 30)
	copy(webp[:4], "RIFF")
	copy(webp[8:12], "WEBP")
	copy(webp[12:16], "VP8X")
	webp[24], webp[27] = 1, 2
	if width, height := dimensions(webp, "image/webp"); width != 2 || height != 3 {
		t.Fatalf("WebP dimensions = %dx%d, want 2x3", width, height)
	}
}

func TestSafeStorageKeyOnlyAcceptsContentAddressedNames(t *testing.T) {
	hashed := strings.Repeat("a1", 32) + ".png"
	for _, key := range []string{hashed, "catalog-cover.webp", "original-cover.png", "a_b-c.JPEG", strings.Repeat("x", 255)} {
		if !safeStorageKey(key) {
			t.Errorf("safeStorageKey(%q) = false, want true", key)
		}
	}
	for _, key := range []string{
		"", ".", "..", strings.Repeat("x", 256), "a/b.png", `a\b.png`, "../escape.png", `quote".png`, "with space.png", "tab\t.png",
		"new\nline.png", "名字.png", "nul\x00.png", "colon:name.png",
	} {
		if safeStorageKey(key) {
			t.Errorf("safeStorageKey(%q) = true, want false", key)
		}
	}
}

func TestPublishReadAndDiscard(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 7, 5))); err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir())
	stored, wrote, err := store.Publish(data.Bytes())
	if err != nil || !wrote || stored.Width != 7 || stored.Height != 5 || stored.MIMEType != "image/png" {
		t.Fatalf("Publish = %+v, %v, %v", stored, wrote, err)
	}
	resource, err := store.Lookup(stored.Key)
	if err != nil || resource.MIMEType != "image/png" {
		t.Fatalf("Lookup = %+v, %v", resource, err)
	}
	got, err := store.Read(resource)
	if err != nil || !bytes.Equal(got, data.Bytes()) {
		t.Fatalf("Read mismatch: %v", err)
	}
	if _, wroteAgain, err := store.Publish(data.Bytes()); err != nil || wroteAgain {
		t.Fatalf("second Publish should reuse: wrote=%t err=%v", wroteAgain, err)
	}
	if _, err := store.Lookup("../escape"); err == nil {
		t.Fatal("unsafe key must fail")
	}
	if err := store.Discard(stored.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.directory, stored.Key)); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
}
