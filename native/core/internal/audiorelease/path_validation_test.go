package audiorelease

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestReleaseValidatesUnsafeComponents(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", "bad\x00name", "\xff", strings.Repeat("x", 81)} {
		if _, _, _, err := cleanNames(name, "Album", "Title"); err == nil {
			t.Fatalf("cleanNames accepted unsafe component %q", name)
		}
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"AC:DC", "CON", "NUL", "Bad.", "Bad. ", "Trailing ", "a?b"} {
			if _, _, _, err := cleanNames(name, "Album", "Title"); err == nil {
				t.Fatalf("windows cleanNames accepted unsafe component %q", name)
			}
		}
	} else {
		for _, name := range []string{"AC:DC", "Why?", "CON"} {
			if _, _, _, err := cleanNames(name, "Album", "Title"); err != nil {
				t.Fatalf("posix cleanNames rejected valid component %q: %v", name, err)
			}
		}
	}
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(24))
	request := sample(incoming, library, "song.wav")
	request.FolderArtist = "a/b"
	if _, err := Release(context.Background(), engine, request); err == nil {
		t.Fatal("Release accepted unsafe FolderArtist")
	}
	request = sample(incoming, library, "song.wav")
	request.TargetPath = filepath.Join(library, "Album", "bad\x00x.wav")
	if _, err := Release(context.Background(), engine, request); err == nil {
		t.Fatal("Release accepted unsafe TargetPath component")
	}
	if runtime.GOOS != "windows" {
		request = sample(incoming, library, "song.wav")
		request.Artist = "AC:DC"
		request.Title = "Why?"
		result, err := Release(context.Background(), engine, request)
		if err != nil {
			t.Fatalf("posix Release rejected colon/question title: %v", err)
		}
		placed, found, pathErr := PathFor(engine, result.RequestID)
		if pathErr != nil || !found {
			t.Fatalf("released colon/question title path missing: found=%v err=%v", found, pathErr)
		}
		if _, err := os.Stat(placed); err != nil {
			t.Fatalf("released colon/question title missing: %v", err)
		}
	} else {
		request = sample(incoming, library, "song.wav")
		request.Artist = "AC:DC"
		if _, err := Release(context.Background(), engine, request); err != dataengine.ErrInvalidRequest {
			t.Fatalf("error = %v, want ErrInvalidRequest", err)
		}
	}
}
