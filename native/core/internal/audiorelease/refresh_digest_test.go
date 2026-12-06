package audiorelease

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestRefreshPathDigestsUpdatesEveryReceiptForOnePath(t *testing.T) {
	engine, _, library := openRelease(t)
	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "01 Title.wav")
	original := wav(16)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, item := range []Existing{
		{RequestID: "receipt-one", RootID: "root-one", Track: 1, Path: path, Library: library, Format: "wav"},
		{RequestID: "receipt-two", RootID: "root-two", Track: 1, Path: path, Library: library, Format: "wav"},
	} {
		if added, err := IndexExisting(engine, item); err != nil || !added {
			t.Fatalf("index %s added=%v err=%v", item.RequestID, added, err)
		}
	}

	edited := wav(64)
	if err := os.WriteFile(path, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	updated, err := RefreshPathDigests(engine, []string{path, path})
	if err != nil {
		t.Fatal(err)
	}
	if updated != 4 {
		t.Fatalf("updated records=%d, want primary and album receipt for both identities", updated)
	}
	for _, requestID := range []string{"receipt-one", "receipt-two"} {
		if _, err := Verify(engine, requestID); err != nil {
			t.Fatalf("verify %s after path refresh: %v", requestID, err)
		}
	}
	if again, err := RefreshPathDigests(engine, []string{path}); err != nil || again != 0 {
		t.Fatalf("idempotent refresh changed=%d err=%v", again, err)
	}
	body, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(body, edited) {
		t.Fatalf("refresh changed audio bytes: %d %v", len(body), err)
	}
}

func TestRefreshPathDigestsMatchesAliasedLibraryPath(t *testing.T) {
	engine, _, library := openRelease(t)
	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	aliasRoot := filepath.Join(filepath.Dir(library), "library-alias")
	if err := os.Symlink(library, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	realPath := filepath.Join(folder, "01 Title.wav")
	if err := os.WriteFile(realPath, wav(16), 0o600); err != nil {
		t.Fatal(err)
	}
	aliasPath := filepath.Join(aliasRoot, "Artist", "Album", "01 Title.wav")
	if added, err := IndexExisting(engine, Existing{RequestID: "alias-receipt", RootID: "alias-root", Track: 1, Path: aliasPath, Library: library, Format: "wav"}); err != nil || !added {
		t.Fatalf("index aliased path added=%v err=%v", added, err)
	}
	if err := os.WriteFile(realPath, wav(64), 0o600); err != nil {
		t.Fatal(err)
	}
	if updated, err := RefreshPathDigests(engine, []string{realPath}); err != nil || updated == 0 {
		t.Fatalf("updated=%d err=%v", updated, err)
	}
	if _, err := Verify(engine, "alias-receipt"); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshPathDigestsIgnoresUnpublishedFiles(t *testing.T) {
	engine, incoming, _ := openRelease(t)
	path := filepath.Join(incoming, "unpublished.wav")
	if err := os.WriteFile(path, wav(16), 0o600); err != nil {
		t.Fatal(err)
	}
	updated, err := RefreshPathDigests(engine, []string{path})
	if err != nil || updated != 0 {
		t.Fatalf("updated=%d err=%v", updated, err)
	}
}

func TestRefreshPathDigestsIndexesReceiptsPublishedAfterBackfill(t *testing.T) {
	engine, _, library := openRelease(t)
	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "01 Title.wav")
	if err := os.WriteFile(path, wav(16), 0o600); err != nil {
		t.Fatal(err)
	}
	if added, err := IndexExisting(engine, Existing{RequestID: "before-index", RootID: "before-root", Track: 1, Path: path, Library: library, Format: "wav"}); err != nil || !added {
		t.Fatalf("index baseline added=%v err=%v", added, err)
	}
	if _, err := RefreshPathDigests(engine, []string{path}); err != nil {
		t.Fatalf("initialize path index: %v", err)
	}
	if added, err := IndexExisting(engine, Existing{RequestID: "after-index", RootID: "after-root", Track: 1, Path: path, Library: library, Format: "wav"}); err != nil || !added {
		t.Fatalf("index later receipt added=%v err=%v", added, err)
	}
	if err := os.WriteFile(path, wav(72), 0o600); err != nil {
		t.Fatal(err)
	}
	updated, err := RefreshPathDigests(engine, []string{path})
	if err != nil || updated != 4 {
		t.Fatalf("updated=%d err=%v, want both receipts and album mappings", updated, err)
	}
	for _, id := range []string{"before-index", "after-index"} {
		if _, err := Verify(engine, id); err != nil {
			t.Fatalf("verify %s: %v", id, err)
		}
	}
}

func TestRefreshPathDigestsSkipsStaleSecondaryIndexRecord(t *testing.T) {
	engine, _, library := openRelease(t)
	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "01 Title.wav")
	if err := os.WriteFile(path, wav(16), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, item := range []Existing{
		{RequestID: "active-receipt", RootID: "active-root", Track: 1, Path: path, Library: library, Format: "wav"},
		{RequestID: "stale-receipt", RootID: "stale-root", Track: 1, Path: path, Library: library, Format: "wav"},
	} {
		if added, err := IndexExisting(engine, item); err != nil || !added {
			t.Fatalf("index %s added=%v err=%v", item.RequestID, added, err)
		}
	}
	// 模拟历史记录已失效或已迁移到别处，但旧二级路径索引仍残留
	var raw []byte
	var found bool
	if err := engine.View(func(v *dataengine.View) error {
		var getErr error
		raw, found, getErr = v.Get(releaseKey("stale-receipt"))
		return getErr
	}); err != nil || !found {
		t.Fatalf("get stale-receipt found=%v err=%v", found, err)
	}
	staleMoved := bytes.Replace(raw, []byte("01 Title.wav"), []byte("01 Moved.wav"), 1)
	ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: releaseKey("stale-receipt"), Value: raw}},
		[]dataengine.Mutation{{Key: releaseKey("stale-receipt"), Value: staleMoved}},
	)
	if err != nil || !ok {
		t.Fatalf("mutate stale-receipt ok=%v err=%v", ok, err)
	}
	if err := os.WriteFile(path, wav(64), 0o600); err != nil {
		t.Fatal(err)
	}
	updated, err := RefreshPathDigests(engine, []string{path})
	if err != nil {
		t.Fatalf("RefreshPathDigests failed on stale secondary index: %v", err)
	}
	if updated == 0 {
		t.Fatal("expected active receipt to be refreshed despite stale sibling index")
	}
	if _, err := Verify(engine, "active-receipt"); err != nil {
		t.Fatalf("verify active-receipt: %v", err)
	}
}
