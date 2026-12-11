package audiorelease

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Issue #22: cancelling one root must not delete a file another root adopted.
func TestRollbackKeepsFileAdoptedByAnotherRoot(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(48))
	first, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil || !first.Created {
		t.Fatal("first publish must create the file", first, err)
	}
	second := sample(incoming, library, "song.wav")
	second.RequestID, second.RootID = "rel-2", "root-2"
	adopted, err := Release(context.Background(), engine, second)
	if err != nil || adopted.Created {
		t.Fatal("adopting identical bytes must not count as created", adopted, err)
	}
	published, found, err := PathFor(engine, "rel-2")
	if err != nil || !found {
		t.Fatal(found, err)
	}
	// Cancel root-2: its record goes, root-1's file must stay.
	if err := RemoveIndexed(engine, "rel-2", "root-2", 1); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveRolledBackFile(engine, published, adopted.SHA256); err != nil || removed {
		t.Fatal("file still referenced by root-1 was removed", removed, err)
	}
	if _, err := os.Stat(published); err != nil {
		t.Fatal("root-1 file missing", err)
	}
	if _, err := Verify(engine, "rel-1"); err != nil {
		t.Fatal("root-1 record no longer verifies", err)
	}

	// Reverse order: root-1 created the file, root-2 adopted it, cancel root-1.
	if _, err := Release(context.Background(), engine, second); err != nil {
		t.Fatal(err)
	}
	if err := RemoveIndexed(engine, "rel-1", "root-1", 1); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveRolledBackFile(engine, published, first.SHA256); err != nil || removed {
		t.Fatal("file adopted by root-2 was removed", removed, err)
	}
	if _, err := Verify(engine, "rel-2"); err != nil {
		t.Fatal("root-2 record no longer verifies", err)
	}

	// Once nobody references it, the creator's rollback may delete it.
	if err := RemoveIndexed(engine, "rel-2", "root-2", 1); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveRolledBackFile(engine, published, first.SHA256); err != nil || !removed {
		t.Fatal("unreferenced created file was kept", removed, err)
	}
}

func TestRollbackKeepsFileWithDifferentBytes(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(48))
	got, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(library, "Artist", "Album", "01 Title.wav")
	if err := RemoveIndexed(engine, "rel-1", "root-1", 1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, wav(64), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveRolledBackFile(engine, path, got.SHA256); err != nil || removed {
		t.Fatal("file with foreign bytes was removed", removed, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackKeepsFileWhileOwnRecordRemains(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(48))
	got, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(library, "Artist", "Album", "01 Title.wav")
	if removed, err := RemoveRolledBackFile(engine, path, got.SHA256); err != nil || removed {
		t.Fatal("file removed while its record still exists", removed, err)
	}
}

func TestPreexistingUserFileAdoptionIsNotCreated(t *testing.T) {
	engine, incoming, library := openRelease(t)
	body := wav(48)
	writeSource(t, incoming, "song.wav", body)
	path := filepath.Join(library, "Artist", "Album", "01 Title.wav")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil || got.Created {
		t.Fatal("adopting the user's existing file must not count as created", got, err)
	}
}
