package app

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func writeDirStateTestFiles(t *testing.T, root string, names ...string) (string, []string) {
	t.Helper()
	dir := filepath.Join(root, "Artist", "Album")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(names))
	for i, name := range names {
		path := filepath.Join(dir, name)
		content := []byte("audio-" + name)
		if i == 0 {
			content = []byte("audio-longer-" + name)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return dir, paths
}

func resetAutomationReport(application *App) {
	application.libraryAutomation.update(func(report *libraryAutomationReport) { *report = libraryAutomationReport{} })
}

func TestAutomationDirStateHitReusesCachedFilesWithoutScanning(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	dir, paths := writeDirStateTestFiles(t, root, "01.flac", "02.flac")
	original := automationScanFile
	defer func() { automationScanFile = original }()
	var calls atomic.Int64
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Cached", NeedsCatalog: false, NeedsArtwork: false,
			ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	application.runAutomatedScrape(context.Background(), root, paths, false)
	if calls.Load() != int64(len(paths)) {
		t.Fatalf("first scan called seam %d times, want %d", calls.Load(), len(paths))
	}
	cache := application.loadLibraryAutomationScanCache(root)
	dirKey := automationDirStateKey(root, dir)
	state, ok := cache.DirStates[dirKey]
	if !ok || state.MetadataVersion != libraryAutomationMetadataVersion || state.FileCount != len(paths) || state.Signature == "" || state.DirModNS == 0 {
		t.Fatalf("directory state not recorded: key=%q state=%+v ok=%v", dirKey, state, ok)
	}
	for _, path := range paths {
		if _, exists := cache.Files[automationCacheKey(root, path)]; !exists {
			t.Fatalf("scan cache entry missing after first scan: %s", path)
		}
	}

	calls.Store(0)
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		return libraryAutomationScanResult{input: input, err: os.ErrInvalid}
	}
	resetAutomationReport(application)
	application.runAutomatedScrape(context.Background(), root, paths, false)
	_, report := application.libraryAutomation.snapshot()
	if calls.Load() != 0 {
		t.Fatalf("directory signature hit still scanned files: calls=%d", calls.Load())
	}
	if report.ScanChecked != len(paths) || report.ScanReused != len(paths) || report.ScanFailed != 0 {
		t.Fatalf("directory hit report mismatch: %+v", report)
	}
	reloaded := application.loadLibraryAutomationScanCache(root)
	for _, path := range paths {
		entry, exists := reloaded.Files[automationCacheKey(root, path)]
		if !exists || entry.Title != "Cached" {
			t.Fatalf("directory hit lost cached entry for %s: %+v", path, entry)
		}
	}
	if _, exists := reloaded.DirStates[dirKey]; !exists {
		t.Fatalf("directory hit removed dir state: %+v", reloaded.DirStates)
	}
}

func TestAutomationDirStateInvalidatesOnSingleFileChange(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	dir, paths := writeDirStateTestFiles(t, root, "01.flac", "02.flac")
	original := automationScanFile
	defer func() { automationScanFile = original }()
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Old", ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	application.runAutomatedScrape(context.Background(), root, paths, false)
	dirKey := automationDirStateKey(root, dir)
	oldState := application.loadLibraryAutomationScanCache(root).DirStates[dirKey]
	if oldState.Signature == "" {
		t.Fatal("initial directory signature missing")
	}

	if err := os.WriteFile(paths[0], []byte("modified-audio-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Fresh", ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	resetAutomationReport(application)
	application.runAutomatedScrape(context.Background(), root, paths, false)
	if calls.Load() != int64(len(paths)) {
		t.Fatalf("changed directory did not fall back to per-file scan: calls=%d want=%d", calls.Load(), len(paths))
	}
	cache := application.loadLibraryAutomationScanCache(root)
	newState := cache.DirStates[dirKey]
	if newState.Signature == "" || newState.Signature == oldState.Signature || newState.FileCount != len(paths) {
		t.Fatalf("directory signature not updated after file change: old=%+v new=%+v", oldState, newState)
	}
	if entry := cache.Files[automationCacheKey(root, paths[0])]; entry.Title != "Fresh" {
		t.Fatalf("changed file cache entry not updated: %+v", entry)
	}
}

func TestAutomationDirStateConcurrentInvalidationDoesNotResurrect(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	dir, paths := writeDirStateTestFiles(t, root, "01.flac", "02.flac")
	original := automationScanFile
	originalHook := automationDirValidationHook
	defer func() {
		automationScanFile = original
		automationDirValidationHook = originalHook
	}()
	var calls atomic.Int64
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Fresh", ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	application.runAutomatedScrape(context.Background(), root, paths, false)
	dirKey := automationDirStateKey(root, dir)
	if _, ok := application.loadLibraryAutomationScanCache(root).DirStates[dirKey]; !ok {
		t.Fatal("directory state missing before concurrent invalidation test")
	}

	calls.Store(0)
	validated := make(chan struct{})
	release := make(chan struct{})
	automationDirValidationHook = func() {
		close(validated)
		<-release
	}
	done := make(chan struct{})
	go func() {
		application.runAutomatedScrape(context.Background(), root, paths, false)
		close(done)
	}()
	<-validated
	application.invalidateLibraryAutomationScanEntries(paths...)
	cache := application.loadLibraryAutomationScanCache(root)
	if _, ok := cache.DirStates[dirKey]; ok {
		t.Fatal("invalidateLibraryAutomationScanEntries did not clear parent directory state")
	}
	close(release)
	<-done
	if calls.Load() != int64(len(paths)) {
		t.Fatalf("invalidated directory fast path was not aborted: calls=%d", calls.Load())
	}
	loaded := application.loadLibraryAutomationScanCache(root)
	if _, ok := loaded.DirStates[dirKey]; ok {
		t.Fatalf("concurrent invalidation resurrected directory state: %+v", loaded.DirStates)
	}
	for _, path := range paths {
		if _, ok := loaded.Files[automationCacheKey(root, path)]; ok {
			t.Fatalf("concurrent invalidation resurrected scan cache entry: %s", path)
		}
	}
}

func TestAutomationDirStateMetadataVersionUpgradeInvalidates(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	dir, paths := writeDirStateTestFiles(t, root, "01.flac", "02.flac")
	original := automationScanFile
	defer func() { automationScanFile = original }()
	var calls atomic.Int64
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Old", ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	application.runAutomatedScrape(context.Background(), root, paths, false)
	dirKey := automationDirStateKey(root, dir)
	cache := application.loadLibraryAutomationScanCache(root)
	state, ok := cache.DirStates[dirKey]
	if !ok {
		t.Fatal("directory state missing after initial scan")
	}
	state.MetadataVersion = 0
	cache.DirStates[dirKey] = state
	if err := application.saveLibraryAutomationScanCache(cache); err != nil {
		t.Fatal(err)
	}
	loaded := application.loadLibraryAutomationScanCache(root)
	if loaded.DirStates[dirKey].MetadataVersion != 0 {
		t.Fatalf("test setup did not persist old metadata version: %+v", loaded.DirStates[dirKey])
	}

	calls.Store(0)
	resetAutomationReport(application)
	application.runAutomatedScrape(context.Background(), root, paths, false)
	if calls.Load() != int64(len(paths)) {
		t.Fatalf("metadata version mismatch did not force per-file scan: calls=%d", calls.Load())
	}
	updated := application.loadLibraryAutomationScanCache(root).DirStates[dirKey]
	if updated.MetadataVersion != libraryAutomationMetadataVersion || updated.Signature == "" {
		t.Fatalf("metadata version was not refreshed: %+v", updated)
	}
}

func TestAutomationDirStateInvalidatesOnSidecarChange(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	dir, paths := writeDirStateTestFiles(t, root, "01.flac", "02.flac")
	original := automationScanFile
	defer func() { automationScanFile = original }()
	var calls atomic.Int64
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Cached", ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	application.runAutomatedScrape(context.Background(), root, paths, false)
	dirKey := automationDirStateKey(root, dir)
	before := application.loadLibraryAutomationScanCache(root).DirStates[dirKey]
	if before.Signature == "" {
		t.Fatal("initial directory signature missing")
	}
	if err := os.WriteFile(filepath.Join(dir, "01.lrc"), []byte("[00:01.00]lyrics\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	resetAutomationReport(application)
	application.runAutomatedScrape(context.Background(), root, paths, false)
	if calls.Load() != int64(len(paths)) {
		t.Fatalf("sidecar change did not force per-file scan: calls=%d want=%d", calls.Load(), len(paths))
	}
	after := application.loadLibraryAutomationScanCache(root).DirStates[dirKey]
	if after.Signature == before.Signature || after.FileCount != before.FileCount+1 {
		t.Fatalf("directory signature did not include sidecar: before=%+v after=%+v", before, after)
	}
}

func TestAutomationDirStateFallsBackWhenArtworkTTLExpired(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	_, paths := writeDirStateTestFiles(t, root, "01.flac", "02.flac")
	original := automationScanFile
	defer func() { automationScanFile = original }()
	var calls atomic.Int64
	stale := time.Now().Add(-libraryArtworkRefreshTTL - time.Hour).UnixNano()
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Cached", ArtworkCheckedNS: stale, ArtworkValid: true,
		}}
	}
	application.runAutomatedScrape(context.Background(), root, paths, false)
	calls.Store(0)
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		calls.Add(1)
		info, err := os.Stat(input.path)
		if err != nil {
			return libraryAutomationScanResult{input: input, err: err}
		}
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{
			Size: info.Size(), ModNS: info.ModTime().UnixNano(), MetadataVersion: libraryAutomationMetadataVersion,
			Title: "Refreshed", ArtworkCheckedNS: time.Now().UnixNano(), ArtworkValid: true,
		}}
	}
	resetAutomationReport(application)
	application.runAutomatedScrape(context.Background(), root, paths, false)
	if calls.Load() != int64(len(paths)) {
		t.Fatalf("expired artwork TTL did not force per-file scan: calls=%d want=%d", calls.Load(), len(paths))
	}
}
