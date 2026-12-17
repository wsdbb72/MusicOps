package audiopublish

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestPublishRejectsWindowsUnsafeNames(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	lib := filepath.Join(t.TempDir(), "library")
	for _, artist := range []string{"AC:DC", "CON", "Bad.", "Bad. ", "Trailing "} {
		_, err := Publish(context.Background(), engine, Request{
			RequestID: "req-unsafe", Artist: artist, Album: "Album", Title: "Song", Track: 1,
			Library: lib, SourceURL: "http://127.0.0.1:1/", Now: time.Now(),
		})
		if err != dataengine.ErrInvalidRequest {
			t.Fatalf("artist %q: err=%v, want ErrInvalidRequest", artist, err)
		}
	}
}
