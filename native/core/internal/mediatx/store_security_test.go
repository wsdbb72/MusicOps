package mediatx

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestConcurrentPublishSameNameSerializes(t *testing.T) {
	store, _, parent := openStore(t)
	if _, err := store.Stage(fixture("race-1", "same.flac", []byte("one"), false)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stage(fixture("race-2", "same.flac", []byte("two"), false)); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make([]Result, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, id := range []string{"race-1", "race-2"} {
		i, id := i, id
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = store.Publish(id)
		}()
	}
	close(start)
	wg.Wait()
	successes := 0
	winner := -1
	for i, err := range errs {
		if err == nil {
			successes++
			winner = i
		} else if !errors.Is(err, ErrConflict) {
			t.Fatalf("unexpected publish error: %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("publish successes = %d, want 1 (errs=%v)", successes, errs)
	}
	got, err := os.ReadFile(filepath.Join(parent, "media", "library", "same.flac"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("one")
	if winner == 1 {
		want = []byte("two")
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("library content = %q, want %q", got, want)
	}
	if results[winner].State != "published" {
		t.Fatalf("winner state = %q", results[winner].State)
	}
}

func TestReplaceConflictDoesNotOverwriteExternalFileWhileRestoringHold(t *testing.T) {
	store, _, parent := openStore(t)
	if _, err := store.Stage(fixture("rep-old", "same.flac", []byte("old"), false)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish("rep-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stage(fixture("rep-new", "same.flac", []byte("new"), true)); err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(parent, "media", "library", "same.flac")
	previous := linkFile
	calls := 0
	linkFile = func(oldPath, newPath string) error {
		calls++
		if calls == 1 {
			if err := os.WriteFile(library, []byte("external-new"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return os.Link(oldPath, newPath)
	}
	t.Cleanup(func() { linkFile = previous })
	if _, err := store.Publish("rep-new"); !errors.Is(err, ErrConflict) {
		t.Fatalf("Publish error = %v, want ErrConflict", err)
	}
	got, err := os.ReadFile(library)
	if err != nil || string(got) != "external-new" {
		t.Fatalf("external file was overwritten: %q err=%v", got, err)
	}
	hold := filepath.Join(parent, "media", "library", ".musicops-rep-new.restore")
	if preserved, err := os.ReadFile(hold); err != nil || string(preserved) != "old" {
		t.Fatalf("hold file should be preserved on conflict: %q err=%v", preserved, err)
	}
}

func TestRollbackRefusesWhenLibraryFileDigestChanged(t *testing.T) {
	store, _, parent := openStore(t)
	if _, err := store.Stage(fixture("rb-1", "track.flac", []byte("original"), false)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish("rb-1"); err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(parent, "media", "library", "track.flac")
	if err := os.WriteFile(library, []byte("manual-replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Rollback("rb-1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("Rollback error = %v, want ErrConflict", err)
	}
	got, err := os.ReadFile(library)
	if err != nil || string(got) != "manual-replacement" {
		t.Fatalf("Rollback modified replaced file: %q err=%v", got, err)
	}
}
