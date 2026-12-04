//go:build windows

package desktop

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestEmbeddedWindowIconSelectsRequestedFrame(t *testing.T) {
	small, err := embeddedIconBits(windowIconICO, 16)
	if err != nil {
		t.Fatal(err)
	}
	// 16px frame is a standard 32-bit DIB (BITMAPINFOHEADER size == 40) so
	// Win32 title-bar rendering never drifts on high-DPI displays.
	if len(small) < 40 || binary.LittleEndian.Uint32(small[0:4]) != 40 {
		t.Fatalf("small icon is not a 32-bit DIB frame: len=%d header=%x", len(small), small[:min(8, len(small))])
	}
	if w := binary.LittleEndian.Uint32(small[4:8]); w != 16 {
		t.Fatalf("small icon width=%d, want 16", w)
	}
	for _, wantSize := range []int{20, 24, 32, 40, 48, 64} {
		frame, err := embeddedIconBits(windowIconICO, wantSize)
		if err != nil {
			t.Fatalf("size %d error: %v", wantSize, err)
		}
		if len(frame) < 40 || binary.LittleEndian.Uint32(frame[4:8]) != uint32(wantSize) {
			t.Fatalf("size %d frame width=%d", wantSize, binary.LittleEndian.Uint32(frame[4:8]))
		}
	}
	large, err := embeddedIconBits(windowIconICO, 256)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(large, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("256px icon is not PNG data")
	}
	img, err := png.Decode(bytes.NewReader(large))
	if err != nil || img.Bounds().Dx() != 256 || img.Bounds().Dy() != 256 {
		t.Fatalf("256px PNG invalid: err=%v bounds=%v", err, img.Bounds())
	}
}

func TestEmbeddedWindowIconRejectsInvalidData(t *testing.T) {
	if _, err := embeddedIconBits([]byte("bad"), 32); err == nil {
		t.Fatal("invalid ICO data was accepted")
	}
}

func TestEmbeddedTaskbarIconKeepsACrispHighContrastGlyph(t *testing.T) {
	bits, err := embeddedIconBits(windowIconICO, 16)
	if err != nil {
		t.Fatal(err)
	}
	if len(bits) < 40+16*16*4 {
		t.Fatalf("small DIB frame truncated: %d bytes", len(bits))
	}
	bright := 0
	for i := 0; i < 16*16; i++ {
		off := 40 + i*4
		b, g, r, a := bits[off], bits[off+1], bits[off+2], bits[off+3]
		if a >= 200 && r >= 220 && g >= 220 && b >= 220 {
			bright++
		}
	}
	if bright < 20 {
		t.Fatalf("taskbar icon has only %d crisp bright glyph pixels; it may blur into the taskbar tile", bright)
	}
}
