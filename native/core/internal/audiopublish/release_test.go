package audiopublish

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func minimalWAV() []byte {
	buf := make([]byte, 48)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 40)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 2)
	binary.LittleEndian.PutUint32(buf[24:28], 44100)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], 4)
	return buf
}

func TestPublishTrackPaddingMatchesAudioRelease(t *testing.T) {
	wav := minimalWAV()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	lib := filepath.Join(t.TempDir(), "library")
	cases := []struct {
		track int
		want  string
	}{
		{9, "09 Song.wav"},
		{10, "10 Song.wav"},
		{99, "99 Song.wav"},
		{100, "100 Song.wav"},
	}
	for _, tc := range cases {
		res, err := Publish(context.Background(), engine, Request{
			RequestID: fmt.Sprintf("req-%d", tc.track),
			Artist:    "Artist",
			Album:     "Album",
			Title:     "Song",
			Track:     tc.track,
			Library:   lib,
			SourceURL: srv.URL,
			Now:       time.Now(),
		})
		if err != nil {
			t.Fatalf("track %d publish failed: %v", tc.track, err)
		}
		if got := filepath.Base(res.Path); got != tc.want {
			t.Fatalf("track %d filename = %q, want %q", tc.track, got, tc.want)
		}
	}
}

func TestPublishReclaimsStalePathKey(t *testing.T) {
	wav := minimalWAV()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	lib := filepath.Join(t.TempDir(), "library")
	first, err := Publish(context.Background(), engine, Request{
		RequestID: "req-first",
		Artist:    "Artist",
		Album:     "Album",
		Title:     "Song",
		Track:     10,
		Library:   lib,
		SourceURL: srv.URL,
		Now:       time.Now(),
	})
	if err != nil {
		t.Fatalf("first publish failed: %v", err)
	}
	// 模拟外部清理了已发布文件，但 library/path 键仍残留。
	if err := os.Remove(first.Path); err != nil {
		t.Fatal(err)
	}
	second, err := Publish(context.Background(), engine, Request{
		RequestID: "req-second",
		Artist:    "Artist",
		Album:     "Album",
		Title:     "Song",
		Track:     10,
		Library:   lib,
		SourceURL: srv.URL,
		Now:       time.Now(),
	})
	if err != nil {
		t.Fatalf("second publish after file removal should succeed, got: %v", err)
	}
	if second.Path != first.Path {
		t.Fatalf("second path = %q, want %q", second.Path, first.Path)
	}
}
