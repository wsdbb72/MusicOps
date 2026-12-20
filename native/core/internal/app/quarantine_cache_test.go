package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

type quarantinePruneFixture struct {
	quarantine string
	keeperPath string
	mergeID    string
}

func seedQuarantinePruneFixture(t *testing.T, application *App, playlistTitle, quarantineTitle string) quarantinePruneFixture {
	t.Helper()
	return seedQuarantinePruneFixtureWithKeeperTitle(t, application, playlistTitle, quarantineTitle, playlistTitle)
}

func seedQuarantinePruneFixtureWithKeeperTitle(t *testing.T, application *App, playlistTitle, quarantineTitle, keeperTitle string) quarantinePruneFixture {
	t.Helper()
	incoming := application.workPath("incoming")
	slug := strings.ReplaceAll(strings.ToLower(playlistTitle), " ", "-")
	keeperSource := filepath.Join(incoming, "quarantine-keeper-"+slug+".wav")
	writeToneWAV(t, keeperSource, 440)
	keeper := releaseLibraryFile(t, application, filepath.Base(keeperSource), "quarantine-keeper-"+slug, "Artist", "Album", keeperTitle, 1)

	playlistDir := application.savedPlaylistsDir()
	if err := os.MkdirAll(playlistDir, 0o700); err != nil {
		t.Fatal(err)
	}
	content := "#PLAYLIST:Cache\n#MUSICOPS-ALBUM:Album\n#MUSICOPS-NETEASE:1:1\n#EXTINF:1,Artist - " + playlistTitle + "\n.\n"

	if err := os.WriteFile(filepath.Join(playlistDir, slug+".m3u"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	mergeID := "merge-cache-prune-" + slug
	quarantine := filepath.Join(application.Dir, "quarantine", mergeID, "Artist", "Album", "02 "+quarantineTitle+".wav")
	if err := os.MkdirAll(filepath.Dir(quarantine), 0o700); err != nil {
		t.Fatal(err)
	}
	body := pcmWAV(660)
	if err := os.WriteFile(quarantine, body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	receipt := mergeReceipt{
		MergeID: mergeID, GroupID: "group-" + mergeID, Keep: keeper.File,
		Moved:     []mergeMove{{RequestID: "quarantine-loser", From: filepath.Join(application.Dir, "library-other", "Artist", "Album", "02 "+quarantineTitle+".wav"), Quarantine: quarantine, SHA256: hex.EncodeToString(sum[:])}},
		CreatedNS: time.Now().Add(-2 * time.Hour).UnixNano(),
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: mergeReceiptKey(mergeID), Absent: true}},
		[]dataengine.Mutation{{Key: mergeReceiptKey(mergeID), Value: raw}},
	); err != nil {
		t.Fatal(err)
	}
	return quarantinePruneFixture{
		quarantine: quarantine,
		keeperPath: filepath.Join(keeper.LibraryDir, filepath.FromSlash(keeper.File)),
		mergeID:    mergeID,
	}
}

func TestSuccessfulQuarantineIsReclaimedAfterPlaylistAndHashProof(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	t.Setenv("MUSICOPS_AUDIO_CACHE_BYTES", "1")

	now := time.Now()
	freed, removed, err := application.pruneAudioCacheAll(time.Hour, now)
	if err != nil || removed == 0 || freed <= 0 {
		t.Fatalf("freed=%d removed=%d err=%v", freed, removed, err)
	}
	if _, err := os.Stat(fixture.quarantine); !os.IsNotExist(err) {
		t.Fatalf("successful quarantine survived: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(filepath.Dir(filepath.Dir(fixture.quarantine)))); !os.IsNotExist(err) {
		t.Fatalf("empty quarantine merge directory survived: %v", err)
	}
}

func TestQuarantineMoveForMissingPlaylistRowIsPreserved(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixtureWithKeeperTitle(t, application, "Missing Song", "Missing Song", "Different Keeper")
	audioCacheMu.Lock()
	_, _, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
	audioCacheMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fixture.quarantine); err != nil {
		t.Fatalf("quarantine that could restore missing playlist row was deleted: %v", err)
	}
}

func TestQuarantineReclaimStopsOnceTheRequestedBytesAreFreed(t *testing.T) {
	application := newApp(t)
	first := seedQuarantinePruneFixture(t, application, "First Song", "First Song")
	second := seedQuarantinePruneFixture(t, application, "Second Song", "Second Song")
	info, err := os.Stat(first.quarantine)
	if err != nil {
		t.Fatal(err)
	}
	audioCacheMu.Lock()
	freed, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), info.Size())
	audioCacheMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if freed < info.Size() || removed != 1 {
		t.Fatalf("freed=%d removed=%d want exactly the first receipt", freed, removed)
	}
	if _, err := os.Stat(first.quarantine); !os.IsNotExist(err) {
		t.Fatalf("first proven quarantine survived: %v", err)
	}
	if _, err := os.Stat(second.quarantine); err != nil {
		t.Fatalf("cleanup continued scanning after reaching the reclaim target: %v", err)
	}
}

func TestOldSuccessfulQuarantineOutlivesActiveTaskReference(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	if _, err := application.tasks.Enqueue("quarantine-old-active", taskrepo.Spec{
		ID: "quarantine-loser", Command: "fixture", Lane: "download", Priority: 1, CreatedNS: time.Now().UnixNano(),
	}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	key := mergeReceiptKey(fixture.mergeID)
	var oldRaw []byte
	found := false
	err := application.engine.View(func(v *dataengine.View) error {
		var readErr error
		oldRaw, found, readErr = v.Get(key)
		return readErr
	})
	if err != nil || !found {
		t.Fatalf("read receipt: found=%v err=%v", found, err)
	}
	var receipt mergeReceipt
	if err := json.Unmarshal(oldRaw, &receipt); err != nil {
		t.Fatal(err)
	}
	receipt.CreatedNS = time.Now().Add(-7 * time.Hour).UnixNano()
	newRaw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: key, Value: oldRaw}},
		[]dataengine.Mutation{{Key: key, Value: newRaw}},
	); err != nil || !ok {
		t.Fatalf("update receipt: ok=%v err=%v", ok, err)
	}
	audioCacheMu.Lock()
	_, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
	audioCacheMu.Unlock()
	if err != nil || removed == 0 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(fixture.quarantine); !os.IsNotExist(err) {
		t.Fatalf("old successful quarantine survived: %v", err)
	}
}

func TestQuarantineHashOrKeeperMismatchIsPreserved(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(t *testing.T, application *App, fixture quarantinePruneFixture)
	}{
		{name: "hash mismatch", mutate: func(t *testing.T, _ *App, fixture quarantinePruneFixture) {
			if err := os.WriteFile(fixture.quarantine, pcmWAV(880), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "keeper missing", mutate: func(t *testing.T, _ *App, fixture quarantinePruneFixture) {
			if err := os.Remove(fixture.keeperPath); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			application := newApp(t)
			fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
			test.mutate(t, application, fixture)
			audioCacheMu.Lock()
			_, _, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
			audioCacheMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(fixture.quarantine); err != nil {
				t.Fatalf("unproven quarantine was deleted: %v", err)
			}
		})
	}
}

func TestActiveTaskReferencePreservesSuccessfulQuarantine(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	if _, err := application.tasks.Enqueue("quarantine-active", taskrepo.Spec{
		ID: "quarantine-loser", Command: "fixture", Lane: "download", Priority: 1, CreatedNS: time.Now().UnixNano(),
	}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	audioCacheMu.Lock()
	_, _, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
	audioCacheMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fixture.quarantine); err != nil {
		t.Fatalf("active-task quarantine was deleted: %v", err)
	}
}

func writeQuarantineTestReceipt(t *testing.T, application *App, receipt mergeReceipt) {
	t.Helper()
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: mergeReceiptKey(receipt.MergeID), Absent: true}},
		[]dataengine.Mutation{{Key: mergeReceiptKey(receipt.MergeID), Value: raw}},
	)
	if err != nil || !ok {
		t.Fatalf("write receipt %s ok=%v err=%v", receipt.MergeID, ok, err)
	}
}

func updateQuarantineTestReceipt(t *testing.T, application *App, mergeID string, mutate func(*mergeReceipt)) {
	t.Helper()
	key := mergeReceiptKey(mergeID)
	var current []byte
	if err := application.engine.View(func(view *dataengine.View) error {
		raw, found, err := view.Get(key)
		if err != nil {
			return err
		}
		if !found {
			return os.ErrNotExist
		}
		current = append([]byte(nil), raw...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var receipt mergeReceipt
	if err := json.Unmarshal(current, &receipt); err != nil {
		t.Fatal(err)
	}
	mutate(&receipt)
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: key, Value: current}},
		[]dataengine.Mutation{{Key: key, Value: encoded}},
	)
	if err != nil || !ok {
		t.Fatalf("update receipt %s ok=%v err=%v", mergeID, ok, err)
	}
}

func TestQuarantinePruneCleansRestoredAndOldAbandonedEmptyDirectories(t *testing.T) {
	application := newApp(t)
	now := time.Now()
	quarantineRoot := filepath.Join(application.Dir, "quarantine")

	restoredDir := filepath.Join(quarantineRoot, "merge-restored-empty")
	restoredMoved := filepath.Join(restoredDir, "items", "a", "Artist", "Album", "01 Song.wav")
	if err := os.MkdirAll(filepath.Dir(restoredMoved), 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuarantineTestReceipt(t, application, mergeReceipt{
		MergeID: "merge-restored-empty", Restored: true, CreatedNS: now.UnixNano(),
		Moved: []mergeMove{{Quarantine: restoredMoved, SHA256: "deadbeef"}},
	})

	abandonedDir := filepath.Join(quarantineRoot, "merge-abandoned-old")
	abandonedMoved := filepath.Join(abandonedDir, "items", "b", "Artist", "Album", "02 Gone.wav")
	if err := os.MkdirAll(filepath.Dir(abandonedMoved), 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuarantineTestReceipt(t, application, mergeReceipt{
		MergeID: "merge-abandoned-old", CreatedNS: now.Add(-2 * quarantinePruneMinimumAge).UnixNano(),
		Moved: []mergeMove{{Quarantine: abandonedMoved, SHA256: "deadbeef"}},
	})

	recentDir := filepath.Join(quarantineRoot, "merge-abandoned-recent")
	recentMoved := filepath.Join(recentDir, "items", "c", "Artist", "Album", "03 Recent.wav")
	if err := os.MkdirAll(filepath.Dir(recentMoved), 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuarantineTestReceipt(t, application, mergeReceipt{
		MergeID: "merge-abandoned-recent", CreatedNS: now.Add(-10 * time.Minute).UnixNano(),
		Moved: []mergeMove{{Quarantine: recentMoved, SHA256: "deadbeef"}},
	})

	keptDir := filepath.Join(quarantineRoot, "merge-still-has-file")
	keptMoved := filepath.Join(keptDir, "items", "d", "Artist", "Album", "04 Kept.wav")
	if err := os.MkdirAll(filepath.Dir(keptMoved), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keptMoved, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeQuarantineTestReceipt(t, application, mergeReceipt{
		MergeID: "merge-still-has-file", CreatedNS: now.Add(-2 * quarantinePruneMinimumAge).UnixNano(),
		Moved: []mergeMove{{Quarantine: keptMoved, SHA256: "deadbeef"}},
	})

	audioCacheMu.Lock()
	_, _, err := application.pruneSuccessfulQuarantineLocked(time.Hour, now, 1024)
	audioCacheMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{restoredDir, abandonedDir} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("empty terminal merge directory survived: %s err=%v", path, statErr)
		}
	}
	for _, path := range []string{recentDir, keptDir, filepath.Dir(keptMoved)} {
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("protected merge directory was removed: %s err=%v", path, statErr)
		}
	}
	if _, statErr := os.Stat(keptMoved); statErr != nil {
		t.Fatalf("kept quarantine payload was removed: %v", statErr)
	}
}

func TestQuarantineReclaimedAfterKeeperTagRewriteChangesSnapshot(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	// 模拟刮削/写标签改写 keeper 内容（保持为同长度有效音频），使其大小、mtime 和旧摘要都与索引快照不一致。
	writeToneWAV(t, fixture.keeperPath, 660)
	audioCacheMu.Lock()
	freed, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
	audioCacheMu.Unlock()
	if err != nil || removed == 0 || freed <= 0 {
		t.Fatalf("keeper tag rewrite blocked reclaim: freed=%d removed=%d err=%v", freed, removed, err)
	}
	if _, err := os.Stat(fixture.quarantine); !os.IsNotExist(err) {
		t.Fatalf("quarantine survived keeper tag rewrite: %v", err)
	}
}

func TestQuarantineStaleKeeperWithInvalidAudioIsPreserved(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	if err := os.WriteFile(fixture.keeperPath, []byte("not-a-valid-audio-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	audioCacheMu.Lock()
	_, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
	audioCacheMu.Unlock()
	if err != nil || removed != 0 {
		t.Fatalf("invalid stale keeper allowed reclaim: removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(fixture.quarantine); err != nil {
		t.Fatalf("quarantine was deleted despite invalid stale keeper: %v", err)
	}
}

func TestQuarantineStaleKeeperDurationMismatchIsPreserved(t *testing.T) {
	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	// 有效 WAV 但时长约 10 秒，与歌单 1 秒要求不一致。
	if err := os.WriteFile(fixture.keeperPath, pcmWAV(160000), 0o600); err != nil {
		t.Fatal(err)
	}
	audioCacheMu.Lock()
	_, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, time.Now(), 1)
	audioCacheMu.Unlock()
	if err != nil || removed != 0 {
		t.Fatalf("mismatched stale keeper allowed reclaim: removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(fixture.quarantine); err != nil {
		t.Fatalf("quarantine was deleted despite mismatched keeper duration: %v", err)
	}
}

func TestQuarantinePruneCooldownSkipsScanAndResetsOnNewReceipt(t *testing.T) {
	originalCooldown := quarantineReclaimCooldown
	quarantineReclaimCooldown = time.Hour
	defer func() { quarantineReclaimCooldown = originalCooldown }()

	application := newApp(t)
	fixture := seedQuarantinePruneFixture(t, application, "Song", "Song")
	now := time.Now()
	// 首次扫描因回执过新而零回收，进入冷却。
	updateQuarantineTestReceipt(t, application, fixture.mergeID, func(receipt *mergeReceipt) {
		receipt.CreatedNS = now.UnixNano()
	})
	audioCacheMu.Lock()
	if freed, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, now, 1); err != nil || freed != 0 || removed != 0 {
		audioCacheMu.Unlock()
		t.Fatalf("first noop prune freed=%d removed=%d err=%v", freed, removed, err)
	}
	audioCacheMu.Unlock()

	// 即使回执之后变旧，冷却期内也直接跳过全量扫描。
	updateQuarantineTestReceipt(t, application, fixture.mergeID, func(receipt *mergeReceipt) {
		receipt.CreatedNS = now.Add(-2 * time.Hour).UnixNano()
	})
	audioCacheMu.Lock()
	if freed, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, now.Add(30*time.Second), 1); err != nil || freed != 0 || removed != 0 {
		audioCacheMu.Unlock()
		t.Fatalf("cooldown prune was not skipped: freed=%d removed=%d err=%v", freed, removed, err)
	}
	audioCacheMu.Unlock()
	if _, err := os.Stat(fixture.quarantine); err != nil {
		t.Fatalf("quarantine removed during cooldown: %v", err)
	}

	// 新写入合并回执重置冷却，下一轮立即恢复扫描。
	application.resetQuarantineReclaimCooldown()
	audioCacheMu.Lock()
	freed, removed, err := application.pruneSuccessfulQuarantineLocked(time.Hour, now.Add(31*time.Second), 1)
	audioCacheMu.Unlock()
	if err != nil || removed == 0 || freed <= 0 {
		t.Fatalf("reset cooldown did not resume reclaim: freed=%d removed=%d err=%v", freed, removed, err)
	}
}

func TestQuarantinePruneLogsNonZeroSkipReasons(t *testing.T) {
	application := newApp(t)
	now := time.Now()
	tooNew := seedQuarantinePruneFixture(t, application, "Too New Song", "Too New Song")
	updateQuarantineTestReceipt(t, application, tooNew.mergeID, func(receipt *mergeReceipt) {
		receipt.CreatedNS = now.UnixNano()
	})
	keeperMissing := seedQuarantinePruneFixture(t, application, "Keeper Gone", "Keeper Gone")
	if err := os.Remove(keeperMissing.keeperPath); err != nil {
		t.Fatal(err)
	}
	seedQuarantinePruneFixtureWithKeeperTitle(t, application, "Missing Row", "Missing Row", "Different Keeper")

	quarantineRoot := filepath.Join(application.Dir, "quarantine")
	if err := os.MkdirAll(filepath.Join(quarantineRoot, "merge-missing-receipt", "items"), 0o700); err != nil {
		t.Fatal(err)
	}
	restoredDir := filepath.Join(quarantineRoot, "merge-restored-log")
	if err := os.MkdirAll(filepath.Join(restoredDir, "items"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuarantineTestReceipt(t, application, mergeReceipt{
		MergeID: "merge-restored-log", Restored: true, CreatedNS: now.Add(-2 * time.Hour).UnixNano(),
	})
	emptyDir := filepath.Join(quarantineRoot, "merge-empty-moves")
	if err := os.MkdirAll(filepath.Join(emptyDir, "items"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuarantineTestReceipt(t, application, mergeReceipt{
		MergeID: "merge-empty-moves", CreatedNS: now.Add(-2 * time.Hour).UnixNano(),
	})

	var output bytes.Buffer
	previousWriter, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&output)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	}()
	audioCacheMu.Lock()
	_, _, err := application.pruneSuccessfulQuarantineLocked(time.Hour, now, 1024)
	audioCacheMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	finished := output.String()
	for _, want := range []string{
		"cache: quarantine reclaim finished receipts=",
		"missing_receipt=1", "restored=1", "too_new=1", "keeper_missing=1",
		"playlist_protected=1", "empty_moves=1",
	} {
		if !strings.Contains(finished, want) {
			t.Fatalf("finish log missing %q: %s", want, finished)
		}
	}
}

func TestMergeKeeperEntryAcceptsStaleIndexedSnapshotForExistingFile(t *testing.T) {
	application := newApp(t)
	libraryRoot := filepath.Join(application.Dir, "library-audio")
	path := filepath.Join(libraryRoot, "Artist", "Album", "01 Song.wav")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeToneWAV(t, path, 440)
	ok, err := audiorelease.IndexExisting(application.engine, audiorelease.Existing{
		RequestID: "idx-keep", RootID: "idx-root", Track: 1, Path: path,
		Library: libraryRoot, Format: "wav", SourceName: "reindex", MetadataOnly: true,
	})
	if err != nil || !ok {
		t.Fatalf("index existing ok=%v err=%v", ok, err)
	}
	entries, err := audiorelease.ListIndexed(application.engine)
	if err != nil {
		t.Fatal(err)
	}
	keepers := map[string]audiorelease.Entry{}
	var keeper audiorelease.Entry
	for _, entry := range entries {
		if entry.RequestID == "idx-keep" {
			keeper = entry
			keepers[normalizedKeeperPath(entry.File)] = entry
			break
		}
	}
	if keeper.RequestID == "" {
		t.Fatal("indexed keeper not listed")
	}
	if err := os.WriteFile(path, pcmWAV(48000), 0o600); err != nil {
		t.Fatal(err)
	}
	if keeper.PresenceUnchanged() {
		t.Fatal("fixture did not stale the indexed snapshot")
	}
	if _, found := mergeKeeperEntry(keepers, keeper.File); !found {
		t.Fatal("stale indexed keeper snapshot blocked reclaim despite valid rewritten audio")
	}
}

func TestMergeKeeperEntryRejectsStaleIndexedKeeperWithInvalidAudio(t *testing.T) {
	application := newApp(t)
	libraryRoot := filepath.Join(application.Dir, "library-audio")
	path := filepath.Join(libraryRoot, "Artist", "Album", "01 Song.wav")
	writeToneWAV(t, path, 440)
	ok, err := audiorelease.IndexExisting(application.engine, audiorelease.Existing{
		RequestID: "idx-keep-invalid", RootID: "idx-root-invalid", Track: 1, Path: path,
		Library: libraryRoot, Format: "wav", SourceName: "reindex", MetadataOnly: true,
	})
	if err != nil || !ok {
		t.Fatalf("index existing ok=%v err=%v", ok, err)
	}
	entries, err := audiorelease.ListIndexed(application.engine)
	if err != nil {
		t.Fatal(err)
	}
	keepers := map[string]audiorelease.Entry{}
	var keeper audiorelease.Entry
	for _, entry := range entries {
		if entry.RequestID == "idx-keep-invalid" {
			keeper = entry
			keepers[normalizedKeeperPath(entry.File)] = entry
			break
		}
	}
	if keeper.RequestID == "" {
		t.Fatal("indexed keeper not listed")
	}
	if err := os.WriteFile(path, []byte("corrupted-audio-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found := mergeKeeperEntry(keepers, keeper.File); found {
		t.Fatal("stale invalid keeper audio was accepted as reclaim proof")
	}
}
