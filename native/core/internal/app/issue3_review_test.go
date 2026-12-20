package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestDuplicateRestoreRetriesAfterPartialFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced the same way on windows")
	}
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	makeMove := func(name string, destParent string) mergeMove {
		quarantine := filepath.Join(application.Dir, "quarantine", "merge-retry", name)
		if err := os.MkdirAll(filepath.Dir(quarantine), 0o700); err != nil {
			t.Fatal(err)
		}
		body := []byte("restore-" + name)
		if err := os.WriteFile(quarantine, body, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		return mergeMove{From: filepath.Join(destParent, name), Quarantine: quarantine, SHA256: hex.EncodeToString(sum[:])}
	}
	first := makeMove("01.wav", filepath.Join(library, "Artist", "Album"))
	lockedParent := filepath.Join(library, "Locked", "Album")
	if err := os.MkdirAll(lockedParent, 0o700); err != nil {
		t.Fatal(err)
	}
	second := makeMove("02.wav", lockedParent)
	if err := os.Chmod(lockedParent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedParent, 0o700) })

	mergeID := "merge-retry-partial"
	receipt := mergeReceipt{MergeID: mergeID, GroupID: "group-" + mergeID, Moved: []mergeMove{first, second}}
	encoded, _ := json.Marshal(receipt)
	if ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: mergeReceiptKey(mergeID), Absent: true}},
		[]dataengine.Mutation{{Key: mergeReceiptKey(mergeID), Value: encoded}},
	); err != nil || !ok {
		t.Fatalf("seed receipt ok=%v err=%v", ok, err)
	}
	code, decoded := mediaPost(t, application, "/v1/library/duplicates/restore", map[string]any{"merge_id": mergeID})
	if code == http.StatusOK {
		t.Fatalf("restore unexpectedly succeeded under read-only destination: %v", decoded)
	}
	stored, found, err := application.readMergeReceipt(mergeID)
	if err != nil || !found || stored.Restored || stored.RestoredCount != 1 {
		t.Fatalf("partial progress not persisted: found=%v receipt=%+v err=%v", found, stored, err)
	}
	if _, err := os.Stat(first.From); err != nil {
		t.Fatalf("first file was not restored before failure: %v", err)
	}
	if err := os.Chmod(lockedParent, 0o700); err != nil {
		t.Fatal(err)
	}
	code, decoded = mediaPost(t, application, "/v1/library/duplicates/restore", map[string]any{"merge_id": mergeID})
	if code != http.StatusOK {
		t.Fatalf("retry restore failed: code=%d body=%v", code, decoded)
	}
	stored, found, err = application.readMergeReceipt(mergeID)
	if err != nil || !found || !stored.Restored || stored.RestoredCount != 2 {
		t.Fatalf("receipt not completed: found=%v receipt=%+v err=%v", found, stored, err)
	}
	for _, move := range receipt.Moved {
		if _, err := os.Stat(move.From); err != nil {
			t.Fatalf("restored file missing %s: %v", move.From, err)
		}
	}
}

func TestDuplicateMergeRollsBackKeeperTagsWhenLaterStepFails(t *testing.T) {
	application := newApp(t)
	library := filepath.Join(application.Dir, "library-audio")
	albumDir := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(albumDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keeperPath := filepath.Join(albumDir, "01 Song.flac")
	loserPath := filepath.Join(albumDir, "01 Song.duplicate.flac")
	if err := os.WriteFile(keeperPath, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loserPath, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := flactags.Write(keeperPath, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, Album: "Album", AlbumArtist: "Artist", TrackNumber: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := flactags.Write(loserPath, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, Album: "Album", AlbumArtist: "Artist", TrackNumber: 1,
		Genre: "Ambient", Date: "2019-01-02",
	}); err != nil {
		t.Fatal(err)
	}
	keeperData, _ := os.ReadFile(keeperPath)
	loserData, _ := os.ReadFile(loserPath)
	keepSum := sha256.Sum256(keeperData)
	loserSum := sha256.Sum256(loserData)
	group := &duplicateGroup{
		GroupID: "merge-rollback-tags", State: "ready",
		Keep: &duplicateFile{RequestID: "keep", File: "Artist/Album/01 Song.flac", LibraryDir: library, SHA256: hex.EncodeToString(keepSum[:])},
		Files: []duplicateFile{
			{RequestID: "keep", File: "Artist/Album/01 Song.flac", LibraryDir: library, SHA256: hex.EncodeToString(keepSum[:])},
			{RequestID: "", File: "Artist/Album/01 Song.duplicate.flac", LibraryDir: library, SHA256: hex.EncodeToString(loserSum[:])},
		},
	}
	// Force the step after fillMissingTags to fail by making quarantine a file.
	quarantineObstacle := filepath.Join(application.Dir, "quarantine")
	_ = os.RemoveAll(quarantineObstacle)
	if err := os.WriteFile(quarantineObstacle, []byte("obstacle"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"group_id": group.GroupID})
	request := httptest.NewRequest(http.MethodPost, "/v1/library/duplicates/merge", bytes.NewReader(body))
	request = request.WithContext(context.WithValue(request.Context(), automationDuplicateGroupKey{}, group))
	recorder := httptest.NewRecorder()
	mediaHandler(application).ServeHTTP(recorder, request)
	if recorder.Code == http.StatusOK {
		t.Fatalf("merge unexpectedly succeeded: %s", recorder.Body.String())
	}
	tags, err := flactags.ReadFile(keeperPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := firstTagValue(tags.Raw, "GENRE"); got != "" {
		t.Fatalf("failed merge left keeper tags changed: GENRE=%q", got)
	}
	if _, err := os.Stat(loserPath); err != nil {
		t.Fatalf("failed merge moved loser: %v", err)
	}
}

func TestCompilationMergeRollsBackCompletedMovesAndWritesReceipt(t *testing.T) {
	application := newApp(t)
	library := filepath.Join(t.TempDir(), "music")
	incoming := filepath.Join(t.TempDir(), "incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	writeToneWAV(t, filepath.Join(incoming, "a.wav"), 440)
	writeToneWAV(t, filepath.Join(incoming, "b.wav"), 660)
	first, err := audiorelease.Release(context.Background(), application.engine, audiorelease.Request{
		RequestID: "comp-a", RootID: "root-a", Artist: "AArtist", Album: "合辑", Title: "Song A", Track: 1,
		SourceName: "a.wav", Incoming: incoming, Library: library,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := audiorelease.Release(context.Background(), application.engine, audiorelease.Request{
		RequestID: "comp-b", RootID: "root-b", Artist: "BArtist", Album: "合辑", Title: "Song B", Track: 2,
		SourceName: "b.wav", Incoming: incoming, Library: library,
	})
	if err != nil {
		t.Fatal(err)
	}
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	firstPath, found, err := audiorelease.PathFor(application.engine, first.RequestID)
	if err != nil || !found {
		t.Fatal(firstPath, found, err)
	}
	secondPath, found, err := audiorelease.PathFor(application.engine, second.RequestID)
	if err != nil || !found {
		t.Fatal(secondPath, found, err)
	}
	conflictDir := filepath.Join(library, "Compilations", "合辑")
	if err := os.MkdirAll(conflictDir, 0o700); err != nil {
		t.Fatal(err)
	}
	conflict := filepath.Join(conflictDir, filepath.Base(secondPath))
	if err := os.WriteFile(conflict, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err := application.compilationMoves(true)
	if err == nil || len(moved) != 0 {
		t.Fatalf("expected rollback failure, moved=%v err=%v", moved, err)
	}
	if _, statErr := os.Stat(firstPath); statErr != nil {
		t.Fatalf("first source not rolled back: %v", statErr)
	}
	firstDest := filepath.Join(conflictDir, filepath.Base(firstPath))
	if _, statErr := os.Stat(firstDest); !os.IsNotExist(statErr) {
		t.Fatalf("first destination left behind: %v", statErr)
	}
	relocated, found, err := audiorelease.PathFor(application.engine, first.RequestID)
	if err != nil || !found || relocated != firstPath {
		t.Fatalf("first record not relocated back: path=%q found=%v err=%v want=%q", relocated, found, err, firstPath)
	}
	var receipt map[string]any
	if found, err := application.loadJSONSetting([]byte("app/library/compilation-last"), &receipt); err != nil || !found || receipt["rolled_back"] != true {
		t.Fatalf("failure receipt missing rollback marker: found=%v receipt=%v err=%v", found, receipt, err)
	}
}

func TestCompilationAndArtistRelocateHoldDuplicateMu(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})

	application.duplicateMu.Lock()
	compDone := make(chan struct{})
	go func() {
		_, _ = application.compilationMoves(true)
		close(compDone)
	}()
	select {
	case <-compDone:
		application.duplicateMu.Unlock()
		t.Fatal("compilationMoves ran without duplicateMu")
	case <-time.After(50 * time.Millisecond):
	}
	application.duplicateMu.Unlock()
	select {
	case <-compDone:
	case <-time.After(2 * time.Second):
		t.Fatal("compilationMoves did not resume after unlocking duplicateMu")
	}

	application.duplicateMu.Lock()
	artistDone := make(chan struct{})
	go func() {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/library/artist-folders", strings.NewReader(`{"request_ids":[]}`))
		application.artistFolderRelocate(recorder, request)
		close(artistDone)
	}()
	select {
	case <-artistDone:
		application.duplicateMu.Unlock()
		t.Fatal("artistFolderRelocate ran without duplicateMu")
	case <-time.After(50 * time.Millisecond):
	}
	application.duplicateMu.Unlock()
	select {
	case <-artistDone:
	case <-time.After(2 * time.Second):
		t.Fatal("artistFolderRelocate did not resume after unlocking duplicateMu")
	}
}

func TestScanCacheDeltaDoesNotResurrectInvalidatedEntries(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	seed := libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion, Root: root,
		Files: map[string]cachedLibraryScan{
			"a.flac": {Title: "A"},
			"b.flac": {Title: "B"},
		},
	}
	if err := application.saveLibraryAutomationScanCache(seed); err != nil {
		t.Fatal(err)
	}
	application.invalidateLibraryAutomationScanEntries(filepath.Join(root, "b.flac"))
	if err := application.updateLibraryAutomationScanCache(root, func(files map[string]cachedLibraryScan) {
		files["a.flac"] = cachedLibraryScan{Title: "A2"}
	}); err != nil {
		t.Fatal(err)
	}
	loaded := application.loadLibraryAutomationScanCache(root)
	if _, resurrected := loaded.Files["b.flac"]; resurrected {
		t.Fatalf("concurrently invalidated entry was resurrected: %+v", loaded.Files)
	}
	if loaded.Files["a.flac"].Title != "A2" {
		t.Fatalf("delta update lost: %+v", loaded.Files)
	}
}

func TestRollbackPublishReceiptsRemovesCurrentTrackFileAndLyrics(t *testing.T) {
	application := newApp(t)
	library := filepath.Join(t.TempDir(), "library")
	incoming := filepath.Join(t.TempDir(), "incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	writeToneWAV(t, filepath.Join(incoming, "song.wav"), 440)
	result, err := audiorelease.Release(context.Background(), application.engine, audiorelease.Request{
		RequestID: "dl-current", RootID: "dl-job", Track: 1, Artist: "Artist", Album: "Album", Title: "Song",
		SourceName: "song.wav", Incoming: incoming, Library: library,
	})
	if err != nil || !result.Created {
		t.Fatalf("release failed or not created: %+v err=%v", result, err)
	}
	placed, found, err := audiorelease.PathFor(application.engine, "dl-current")
	if err != nil || !found {
		t.Fatal(placed, found, err)
	}
	if err := writeLyricsSidecar(placed, "[00:01.00]lyrics"); err != nil {
		t.Fatal(err)
	}
	receipts := []publishReceipt{{TrackID: "1", RequestID: "dl-current", Path: placed, SHA256: result.SHA256}}
	owned := []rollbackOwnership{{createdAudio: true, wroteLyrics: true}}
	rollbackPublishReceipts(application.engine, "dl-job", receipts, owned)
	if _, err := os.Stat(placed); !os.IsNotExist(err) {
		t.Fatalf("current published file was not removed: %v", err)
	}
	if _, err := os.Stat(lyricsSidecarPath(placed)); !os.IsNotExist(err) {
		t.Fatalf("current lyrics sidecar was not removed: %v", err)
	}
	if _, found, _ := audiorelease.PathFor(application.engine, "dl-current"); found {
		t.Fatal("current release record was not rolled back")
	}
}

func TestRollbackPublishedStreamReleaseCleansFileIndexAndStaging(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	staging := application.workPath("incoming")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	base := "netease-stream-test.flac"
	stagedName := "scraped-" + base
	body := syntheticFLAC(t, false)
	stagedPath := filepath.Join(staging, base)
	if err := os.WriteFile(stagedPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, stagedName), body, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := audiorelease.Release(context.Background(), application.engine, audiorelease.Request{
		RequestID: "stream-current", RootID: "stream-job", Track: 1, Artist: "Artist", Album: "Album", Title: "Song",
		SourceName: base, Incoming: staging, Library: library,
	})
	if err != nil || !result.Created {
		t.Fatalf("release failed: %+v err=%v", result, err)
	}
	placed, found, err := audiorelease.PathFor(application.engine, "stream-current")
	if err != nil || !found {
		t.Fatal(placed, found, err)
	}
	if err := application.indexReleasedPath(placed); err != nil {
		t.Fatal(err)
	}
	if err := writeLyricsSidecar(placed, "[00:01.00]lyrics"); err != nil {
		t.Fatal(err)
	}
	application.rollbackPublishedStreamRelease("stream-current", "stream-job", 1, result, placed, true, staging, stagedPath, stagedName)
	if _, err := os.Stat(placed); !os.IsNotExist(err) {
		t.Fatalf("published stream file was not removed: %v", err)
	}
	if _, err := os.Stat(lyricsSidecarPath(placed)); !os.IsNotExist(err) {
		t.Fatalf("lyrics sidecar was not removed: %v", err)
	}
	for _, p := range []string{stagedPath, filepath.Join(staging, stagedName)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("staging file not cleaned %s: %v", p, err)
		}
	}
	if entries, err := audiorelease.List(application.engine); err != nil || len(entries) != 0 {
		t.Fatalf("release/index records not fully rolled back: %+v err=%v", entries, err)
	}
}
