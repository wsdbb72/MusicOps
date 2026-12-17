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
