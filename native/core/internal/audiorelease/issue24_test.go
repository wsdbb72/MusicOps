package audiorelease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestIssue24_12R26_PrepareDedupeAliasRejectsRelativePaths(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	incoming := filepath.Join(dir, "incoming")
	library := filepath.Join(dir, "library")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(library, 0o700); err != nil {
		t.Fatal(err)
	}
	body := wav(100)
	writeSource(t, incoming, "orig.wav", body)
	req := sample(incoming, library, "orig.wav")
	req.RequestID = "rel-alias-req"
	if _, err := Release(context.Background(), engine, req); err != nil {
		t.Fatal(err)
	}

	_, err = PrepareDedupeAlias(engine, DedupeAliasInput{
		Context:    context.Background(),
		RequestID:  req.RequestID,
		RootID:     req.RootID,
		Track:      req.Track,
		Library:    "relative/library",
		KeeperPath: filepath.Join(library, "keeper.wav"),
	})
	if !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for relative Library, got %v", err)
	}

	_, err = PrepareDedupeAlias(engine, DedupeAliasInput{
		Context:    context.Background(),
		RequestID:  req.RequestID,
		RootID:     req.RootID,
		Track:      req.Track,
		Library:    library,
		KeeperPath: "relative/keeper.wav",
	})
	if !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for relative KeeperPath, got %v", err)
	}
}

func TestIssue24_12R33_RecoveryFileDigestHonorsContextCancel(t *testing.T) {
	p := filepath.Join(t.TempDir(), "track.flac")
	if err := os.WriteFile(p, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := recoveryFileDigest(ctx, p); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestIssue24_12R35_ReleaseRecoversFromStalePartialFile(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	incoming := filepath.Join(dir, "incoming")
	library := filepath.Join(dir, "library")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(library, 0o700); err != nil {
		t.Fatal(err)
	}
	body := wav(100)
	writeSource(t, incoming, "partial-recover.wav", body)
	req := sample(incoming, library, "partial-recover.wav")
	req.RequestID = "req-partial-recover"

	folder := filepath.Join(library, req.Artist, req.Album)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	stalePartial := filepath.Join(folder, ".musicops-"+req.RequestID+".partial")
	if err := os.WriteFile(stalePartial, []byte("crashed-half-file"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := Release(context.Background(), engine, req)
	if err != nil {
		t.Fatalf("Release failed with stale .partial present: %v", err)
	}
	if !got.LibraryPublished {
		t.Fatalf("expected LibraryPublished=true, got %+v", got)
	}
	if _, err := os.Stat(stalePartial); !os.IsNotExist(err) {
		t.Fatalf("stale partial file should be cleaned up, stat err=%v", err)
	}
}

func TestIssue24_12R25_RefreshPublishedDigestsPrunesStalePathIndexes(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	library := filepath.Join(dir, "library")
	if err := os.MkdirAll(library, 0o700); err != nil {
		t.Fatal(err)
	}
	activePath := filepath.Join(library, "active.flac")
	if err := os.WriteFile(activePath, []byte("audio-bytes-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensurePathIndex(engine); err != nil {
		t.Fatal(err)
	}

	// 写入一条指向不存在主记录的过期二级路径索引行。
	staleEntry := pathReleaseIndexEntry(activePath, "stale-req-id")
	if ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: staleEntry.key, Absent: true}},
		[]dataengine.Mutation{{Key: staleEntry.key, Value: staleEntry.value}},
	); err != nil || !ok {
		t.Fatalf("seed stale path index failed: ok=%v err=%v", ok, err)
	}

	if _, err := RefreshPathDigests(engine, []string{activePath}); err != nil {
		t.Fatalf("RefreshPathDigests failed: %v", err)
	}

	_, found, err := readRaw(engine, staleEntry.key)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatalf("expected stale secondary path index %q to be pruned", string(staleEntry.key))
	}
}

func TestIssue24_12R34_EnsurePathIndexStreamsBatches(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	sum := sha256.Sum256([]byte("sample"))
	rec := record{
		RequestID: "stream-idx-1", RootID: "root-1",
		Path:   filepath.Join(dir, "Artist", "Album", "01 Track.flac"),
		SHA256: hex.EncodeToString(sum[:]), Format: "flac",
		State: "published", Verified: true, LibraryPublished: true,
	}
	raw, _ := json.Marshal(rec)
	if ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: releaseKey(rec.RequestID), Absent: true}},
		[]dataengine.Mutation{{Key: releaseKey(rec.RequestID), Value: raw}},
	); err != nil || !ok {
		t.Fatalf("seed release failed: ok=%v err=%v", ok, err)
	}

	if err := ensurePathIndex(engine); err != nil {
		t.Fatalf("ensurePathIndex failed: %v", err)
	}
	_, found, err := readRaw(engine, pathReleaseIndexKey(rec.Path, rec.RequestID))
	if err != nil || !found {
		t.Fatalf("expected backfilled path release index to exist: found=%v err=%v", found, err)
	}
}
