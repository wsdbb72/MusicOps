package audiorelease

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestReleaseRejectsWindowsUnsafeComponents(t *testing.T) {
	for _, name := range []string{"AC:DC", "CON", "NUL", "Bad.", "Bad. ", "Trailing ", "Trailing ", "a?b"} {
		if _, _, _, err := cleanNames(name, "Album", "Title"); err == nil {
			t.Fatalf("cleanNames accepted unsafe component %q", name)
		}
	}
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(24))
	request := sample(incoming, library, "song.wav")
	request.FolderArtist = "CON"
	if _, err := Release(context.Background(), engine, request); err == nil {
		t.Fatal("Release accepted reserved FolderArtist")
	}
	request = sample(incoming, library, "song.wav")
	request.TargetPath = filepath.Join(library, "CON", "01 Title.wav")
	if err := os.MkdirAll(filepath.Dir(request.TargetPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Release(context.Background(), engine, request); err == nil {
		t.Fatal("Release accepted unsafe TargetPath component")
	}
	request = sample(incoming, library, "song.wav")
	request.Artist = "AC:DC"
	if _, err := Release(context.Background(), engine, request); err != dataengine.ErrInvalidRequest {
		t.Fatalf("error = %v, want ErrInvalidRequest", err)
	}
}
