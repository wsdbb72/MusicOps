package audiorelease

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestLockReleasePathCleansUp(t *testing.T) {
	p := filepath.Join(t.TempDir(), "track.flac")
	unlock := lockReleasePath(p)
	unlock()
	releasePathLocksMu.Lock()
	remaining := len(releasePathLocks)
	releasePathLocksMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 lock entries after unlock, got %d", remaining)
	}
}

func TestRecoverAndDedupeRejectEmptyLibrary(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	_, err = RecoverPublished(context.Background(), engine, RecoverInput{
		RequestID: "req-empty-lib",
		RootID:    "root-1",
		Track:     1,
		SHA256:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Library:   "   ",
	})
	if !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest, got %v", err)
	}

	_, err = restoreAliasedRelease(engine, "missing-req", "/tmp/a.flac", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "flac", "decoded", "/tmp")
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("expected ErrMissing, got %v", err)
	}
}
