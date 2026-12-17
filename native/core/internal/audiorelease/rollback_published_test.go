package audiorelease

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestRollbackPublishedCleansReleaseAndPathIndexesWithCorruptAlbumSlot(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(48))
	result, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil || !result.Created {
		t.Fatalf("release failed: %+v err=%v", result, err)
	}
	path, found, err := PathFor(engine, "rel-1")
	if err != nil || !found {
		t.Fatalf("path not found: found=%v err=%v", found, err)
	}

	slot := albumKey("root-1", 1)
	rawSlot, found, err := readRaw(engine, slot)
	if err != nil || !found {
		t.Fatalf("primary album slot missing: found=%v err=%v", found, err)
	}
	if ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: slot, Value: rawSlot}},
		[]dataengine.Mutation{{Key: slot, Value: []byte("{corrupt")}},
	); err != nil || !ok {
		t.Fatalf("corrupt album slot: ok=%v err=%v", ok, err)
	}

	gotPath, removed, err := RollbackPublished(engine, "rel-1", "root-1", 1, true)
	if err != nil {
		t.Fatalf("RollbackPublished failed on corrupt slot: %v", err)
	}
	if gotPath != path || !removed {
		t.Fatalf("path=%q removed=%v, want %q/true", gotPath, removed, path)
	}
	if _, found, _ := readRaw(engine, releaseKey("rel-1")); found {
		t.Fatal("release record was left behind after corrupt-slot rollback")
	}
	if _, found, _ := readRaw(engine, pathReleaseIndexKey(path, "rel-1")); found {
		t.Fatal("path release index was left behind after corrupt-slot rollback")
	}
	if err := engine.View(func(view *dataengine.View) error {
		page, scanErr := view.Scan(pathAlbumIndexPrefix(path), nil, 200)
		if scanErr != nil {
			return scanErr
		}
		if len(page.Items) != 0 {
			t.Fatalf("path album index was left behind: %d entries", len(page.Items))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("created library file was not removed: %v", err)
	}
}

func TestRollbackPublishedConflictDoesNotDeleteReferencedFile(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(48))
	result, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil || !result.Created {
		t.Fatalf("release failed: %+v err=%v", result, err)
	}
	path, found, err := PathFor(engine, "rel-1")
	if err != nil || !found {
		t.Fatalf("path not found: found=%v err=%v", found, err)
	}

	attempts := 0
	rollbackPublishedBeforeCAS = func(attempt int) {
		attempts++
		// 每次 CAS 前修改 release 记录，稳定制造并发修改导致的 CAS 失败。
		raw, ok, readErr := readRaw(engine, releaseKey("rel-1"))
		if readErr != nil || !ok {
			return
		}
		var rec record
		if json.Unmarshal(raw, &rec) != nil {
			return
		}
		rec.SourceName = "concurrent-" + strconv.Itoa(attempt)
		updated, marshalErr := json.Marshal(rec)
		if marshalErr != nil {
			return
		}
		_, _ = engine.CompareAndSwap(
			[]dataengine.Condition{{Key: releaseKey("rel-1"), Value: raw}},
			[]dataengine.Mutation{{Key: releaseKey("rel-1"), Value: updated}},
		)
	}
	t.Cleanup(func() { rollbackPublishedBeforeCAS = nil })

	gotPath, removed, err := RollbackPublished(engine, "rel-1", "root-1", 1, true)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("RollbackPublished error=%v, want ErrConflict", err)
	}
	if gotPath != path || removed {
		t.Fatalf("CAS failure path=%q removed=%v, want %q/false", gotPath, removed, path)
	}
	if attempts < 2 {
		t.Fatalf("rollback did not retry after CAS conflict: attempts=%d", attempts)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file was deleted despite CAS failure: %v", err)
	}
	if _, found, _ := readRaw(engine, releaseKey("rel-1")); !found {
		t.Fatal("release record disappeared despite CAS failure")
	}

	rollbackPublishedBeforeCAS = nil
	gotPath, removed, err = RollbackPublished(engine, "rel-1", "root-1", 1, true)
	if err != nil || !removed || gotPath != path {
		t.Fatalf("retry after conflict failed: path=%q removed=%v err=%v", gotPath, removed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file remained after successful retry: %v", err)
	}
	if _, found, _ := readRaw(engine, releaseKey("rel-1")); found {
		t.Fatal("release record remained after successful retry")
	}
}
