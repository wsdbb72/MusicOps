package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/ioprio"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
)

var libraryAutomationSettingsKey = []byte("app/settings/library-automation")
var libraryAutomationScanKey = []byte("app/library/automation-scan-cache")
var libraryDuplicateCacheKey = []byte("app/library/duplicate-fingerprint-cache-v1")
var libraryAlbumAuditKey = []byte("app/library/album-audit-cache-v1")

type automationWorkflowPriorityKey struct{}

const (
	automationWorkflowPriority    = 50
	libraryAutomationInitialDelay = 5 * time.Minute
	libraryAutomationMaxMerges    = 1000
	libraryAutomationMaxJobs      = 200
	libraryAutomationScanWorkers  = 1
	duplicateFingerprintWorkers   = 2
	libraryAutomationCheckpoint   = 20_000
	libraryAutomationReuseDelay   = 2 * time.Millisecond
	libraryAutomationContentDelay = 10 * time.Millisecond
	libraryAutomationScanVersion  = 7
	// Duplicate fingerprints are independent of the metadata scan schema. A
	// metadata-only version bump must not force every candidate audio file to be
	// hashed and decoded again from the music disk.
	libraryDuplicateCacheVersion     = 1
	libraryAutomationMetadataVersion = 1
	libraryAutomationStallTimeout    = 45 * time.Minute
	lyricsDigestAuditTTL             = 7 * 24 * time.Hour
	lyricsDigestSlots                = 28
	lyricsDigestInterval             = lyricsDigestAuditTTL / lyricsDigestSlots
	libraryAutomationScrapeSlice     = 45 * time.Minute
	libraryAutomationArtworkSlice    = 30 * time.Minute
	libraryAutomationDedupeSlice     = 15 * time.Minute
	libraryAutomationArtworkWorkers  = 3
	libraryAutomationPolicyVersion   = 3
	corruptRepairKeyPrefix           = "corrupt-repair-v4"
	libraryAutomationSkippedRetry    = 24 * time.Hour
	libraryAlbumAuditTTL             = 30 * 24 * time.Hour
	libraryAutomationAlbumChecks     = 200
	libraryArtworkValidationTTL      = 30 * 24 * time.Hour
	libraryArtworkRefreshTTL         = 30 * 24 * time.Hour
)

type libraryAutomationSettings struct {
	Enabled       bool  `json:"enabled"`
	Scrape        bool  `json:"scrape"`
	Dedupe        bool  `json:"dedupe"`
	Upgrade       bool  `json:"upgrade"`
	UpgradeHiRes  *bool `json:"upgrade_hires,omitempty"`
	Expand        bool  `json:"expand"`
	IntervalHours int   `json:"interval_hours"`
	UpdatedNS     int64 `json:"updated_ns,omitempty"`
}

func (s libraryAutomationSettings) upgradeHiResEnabled() bool {
	if s.UpgradeHiRes == nil {
		return true
	}
	return *s.UpgradeHiRes
}

func defaultLibraryAutomationSettings() libraryAutomationSettings {
	hiRes := true
	return libraryAutomationSettings{Enabled: true, Scrape: true, Dedupe: true, Upgrade: true, UpgradeHiRes: &hiRes, Expand: true, IntervalHours: 6}
}

func (a *App) loadLibraryAutomationSettings() (libraryAutomationSettings, error) {
	out := defaultLibraryAutomationSettings()
	found, err := a.loadJSONSetting(libraryAutomationSettingsKey, &out)
	if err != nil {
		return libraryAutomationSettings{}, err
	}
	if !found {
		return defaultLibraryAutomationSettings(), nil
	}
	if out.IntervalHours < 1 || out.IntervalHours > 168 {
		out.IntervalHours = 6
	}
	return out, nil
}

func (a *App) loadLibraryAutomationScanCache(root string) libraryAutomationScanDocument {
	empty := libraryAutomationScanDocument{Version: libraryAutomationScanVersion, Root: filepath.Clean(root), Files: map[string]cachedLibraryScan{}}
	doc := libraryAutomationScanDocument{}
	found, err := a.loadJSONSetting(libraryAutomationScanKey, &doc)
	if err != nil || !found || doc.Files == nil || !strings.EqualFold(filepath.Clean(doc.Root), empty.Root) {
		return empty
	}
	// Version 7 added the sharded lyrics-digest timestamp. Version 6 already
	// contains the stable media artist, album, title, duration and track-total
	// fields used by playlist matching. Treat the missing timestamp as due and
	// migrate in memory instead of discarding 75k metadata rows and making a
	// playlist request reread the entire mechanical music disk.
	if doc.Version == 6 {
		doc.Version = libraryAutomationScanVersion
		return doc
	}
	if doc.Version != libraryAutomationScanVersion {
		return empty
	}
	return doc
}

func (a *App) saveLibraryAutomationScanCache(doc libraryAutomationScanDocument) error {
	if doc.Files == nil {
		doc.Files = map[string]cachedLibraryScan{}
	}
	// 增量合并到最新缓存而不是整文档写回：并发失效（refreshPublishedDigests）
	// 删掉的条目不会被旧快照复活。
	return a.updateLibraryAutomationScanCacheWithDirStates(doc.Root, func(files map[string]cachedLibraryScan, dirs map[string]cachedLibraryDirState) {
		for key, entry := range doc.Files {
			files[key] = entry
		}
		for key, entry := range doc.DirStates {
			dirs[key] = entry
		}
	})
}

// scanCacheBeforeCommit 是测试接缝：在扫描缓存 mutate 完成后、CAS 提交前触发。
var scanCacheBeforeCommit func()

// updateLibraryAutomationScanCache 在 CAS 重试中重新读取最新文档后只应用本轮增量，
// 避免把并发失效（refreshPublishedDigests 删除条目）用旧快照写回复活。
func (a *App) updateLibraryAutomationScanCache(root string, apply func(files map[string]cachedLibraryScan)) error {
	return a.updateLibraryAutomationScanCacheWithDirStates(root, func(files map[string]cachedLibraryScan, _ map[string]cachedLibraryDirState) {
		apply(files)
	})
}

func (a *App) updateLibraryAutomationScanCacheWithDirStates(root string, apply func(files map[string]cachedLibraryScan, dirs map[string]cachedLibraryDirState)) error {
	cleanRoot := filepath.Clean(root)
	return a.casMutateJSON(libraryAutomationScanKey, func(found bool, raw []byte) ([]byte, error) {
		doc := libraryAutomationScanDocument{Version: libraryAutomationScanVersion, Root: cleanRoot, Files: map[string]cachedLibraryScan{}, DirStates: map[string]cachedLibraryDirState{}}
		if found && len(raw) > 0 {
			var existing libraryAutomationScanDocument
			if json.Unmarshal(raw, &existing) == nil && existing.Files != nil &&
				strings.EqualFold(filepath.Clean(existing.Root), cleanRoot) &&
				(existing.Version == libraryAutomationScanVersion || existing.Version == 6) {
				doc = existing
				doc.Version = libraryAutomationScanVersion
				doc.Root = cleanRoot
			}
		}
		if doc.DirStates == nil {
			doc.DirStates = map[string]cachedLibraryDirState{}
		}
		apply(doc.Files, doc.DirStates)
		if scanCacheBeforeCommit != nil {
			scanCacheBeforeCommit()
		}
		return json.Marshal(doc)
	})
}

func scanCacheInvalidationPath(path string) string {
	clean := filepath.Clean(strings.TrimSpace(path))
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	return clean
}

// beginScanCacheTracking 只跟踪当前活跃扫描涉及的路径，并在扫描结束后回收失效代数，
// 避免 scanInvalidGen 随历史路径无限增长。
func (a *App) beginScanCacheTracking(paths []string) func() {
	if a == nil || len(paths) == 0 {
		return func() {}
	}
	keys := make([]string, 0, len(paths))
	a.scanInvalidMu.Lock()
	if a.scanActivePaths == nil {
		a.scanActivePaths = map[string]int{}
	}
	if a.scanInvalidGen == nil {
		a.scanInvalidGen = map[string]uint64{}
	}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		key := scanCacheInvalidationPath(path)
		a.scanActivePaths[key]++
		keys = append(keys, key)
	}
	a.scanInvalidMu.Unlock()
	return func() {
		a.scanInvalidMu.Lock()
		defer a.scanInvalidMu.Unlock()
		for _, key := range keys {
			if a.scanActivePaths[key] <= 1 {
				delete(a.scanActivePaths, key)
				delete(a.scanInvalidGen, key)
			} else {
				a.scanActivePaths[key]--
			}
		}
		if len(a.scanActivePaths) == 0 {
			a.scanInvalidGen = map[string]uint64{}
		}
	}
}

// noteScanCacheInvalidation 记录每条路径的失效代数，供进行中的扫描在 flush 时判断
// 自己读到的快照是否已被并发改写失效。
func (a *App) noteScanCacheInvalidation(paths ...string) {
	if a == nil || len(paths) == 0 {
		return
	}
	a.scanInvalidMu.Lock()
	defer a.scanInvalidMu.Unlock()
	a.noteScanCacheInvalidationLocked(paths...)
}

// noteScanCacheInvalidationLocked 要求调用方已持有 scanInvalidMu，使调用方能把
// 代数递增与缓存条目删除放在同一个失效互斥边界内。
func (a *App) noteScanCacheInvalidationLocked(paths ...string) {
	if a == nil || len(paths) == 0 || len(a.scanActivePaths) == 0 {
		return
	}
	if a.scanInvalidGen == nil {
		a.scanInvalidGen = map[string]uint64{}
	}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		key := scanCacheInvalidationPath(path)
		if a.scanActivePaths[key] <= 0 {
			continue
		}
		a.scanInvalidSeq++
		a.scanInvalidGen[key] = a.scanInvalidSeq
	}
}

func (a *App) scanCacheInvalidationGeneration(path string) uint64 {
	if a == nil || strings.TrimSpace(path) == "" {
		return 0
	}
	a.scanInvalidMu.Lock()
	defer a.scanInvalidMu.Unlock()
	return a.scanInvalidGen[scanCacheInvalidationPath(path)]
}

// invalidateLibraryAutomationScanEntries 从自动化扫描缓存中移除刚改写标签的文件，
// 确保后续歌单/订阅快照检查不会继续复用旧标签。
func (a *App) invalidateLibraryAutomationScanEntries(paths ...string) {
	if a == nil || a.engine == nil || len(paths) == 0 {
		return
	}
	// 失效代数递增与缓存删除必须处于同一互斥边界：扫描要么在失效前已登记
	// （代数变化会拦截 flush），要么在删除完成后才登记并读不到旧条目，
	// 避免“登记后、删除前”捕获新代数又把旧快照写回复活的窗口。
	a.scanInvalidMu.Lock()
	defer a.scanInvalidMu.Unlock()
	a.noteScanCacheInvalidationLocked(paths...)
	currentRoot := filepath.Clean(a.libraryDir())
	_ = a.updateJSONSetting(libraryAutomationScanKey, func(found bool, raw []byte) ([]byte, error) {
		if !found || len(raw) == 0 {
			// 没有可失效的扫描缓存文档：返回空让 updateJSONSetting 跳过写入。
			return nil, nil
		}
		var doc libraryAutomationScanDocument
		if err := json.Unmarshal(raw, &doc); err != nil || doc.Files == nil {
			return raw, nil
		}
		changed := false
		roots := []string{doc.Root, currentRoot, canonicalPath(doc.Root), canonicalPath(currentRoot)}
		for _, p := range paths {
			if strings.TrimSpace(p) == "" {
				continue
			}
			pathVariants := []string{p}
			if resolved := canonicalPath(p); resolved != p {
				pathVariants = append(pathVariants, resolved)
			}
			for _, root := range roots {
				if strings.TrimSpace(root) == "" {
					continue
				}
				for _, variant := range pathVariants {
					// 缓存可能用未解析的 /var 根目录、而写回路径已由
					// EvalSymlinks 变为 /private/var，因此根与路径需分别尝试
					// 原始/规范形式，确保相对键能命中并同步清理目录状态。
					k := automationCacheKey(root, variant)
					if _, ok := doc.Files[k]; ok {
						delete(doc.Files, k)
						changed = true
					}
					dirKey := automationDirStateKey(root, filepath.Dir(variant))
					if _, ok := doc.DirStates[dirKey]; ok {
						delete(doc.DirStates, dirKey)
						changed = true
					}
				}
			}
		}
		if !changed {
			return raw, nil
		}
		return json.Marshal(doc)
	})
}

func (a *App) loadLibraryDuplicateCache(root string) libraryAutomationScanDocument {
	empty := libraryAutomationScanDocument{Version: libraryDuplicateCacheVersion, Root: filepath.Clean(root), Files: map[string]cachedLibraryScan{}}
	doc := libraryAutomationScanDocument{}
	found, err := a.loadJSONSetting(libraryDuplicateCacheKey, &doc)
	// Version 3 is the first document whose Duplicate fields are compatible
	// with this cache. Versions 3-7 were written while it shared the metadata
	// schema number; preserve those fingerprints and migrate the document to
	// its own version instead of rescanning the entire library.
	if err == nil && found && doc.Files != nil && (doc.Version == libraryDuplicateCacheVersion || doc.Version >= 3) && strings.EqualFold(filepath.Clean(doc.Root), empty.Root) {
		doc.Version = libraryDuplicateCacheVersion
		return doc
	}
	// Migrate fingerprints from the old shared document once. Keeping dedupe
	// on its own key removes the scrape/dedupe last-writer-wins race.
	legacy := libraryAutomationScanDocument{}
	if found, err := a.loadJSONSetting(libraryAutomationScanKey, &legacy); err == nil && found &&
		legacy.Version >= 3 && strings.EqualFold(filepath.Clean(legacy.Root), empty.Root) {
		for key, entry := range legacy.Files {
			if entry.Duplicate != nil {
				empty.Files[key] = entry
			}
		}
	}
	return empty
}

func (a *App) migrateLibraryDuplicateCache(root string) error {
	// All full-document duplicate-cache read/modify/write operations use this
	// lock. Without it, a manual scan checkpoint can be overwritten by an older
	// snapshot loaded before the automation pass.
	a.duplicateScanMu.Lock()
	defer a.duplicateScanMu.Unlock()
	duplicates := a.loadLibraryDuplicateCache(root)
	if len(duplicates.Files) == 0 {
		return nil
	}
	return a.saveLibraryDuplicateCache(duplicates)
}

func (a *App) saveLibraryDuplicateCache(doc libraryAutomationScanDocument) error {
	doc.Version = libraryDuplicateCacheVersion
	if doc.Files == nil {
		doc.Files = map[string]cachedLibraryScan{}
	}
	// 合并最新文档后再写入，避免并发指纹更新被旧快照覆盖。
	return a.casMutateJSON(libraryDuplicateCacheKey, func(found bool, raw []byte) ([]byte, error) {
		current := libraryAutomationScanDocument{Version: libraryDuplicateCacheVersion, Root: filepath.Clean(doc.Root), Files: map[string]cachedLibraryScan{}}
		if found && len(raw) > 0 {
			var existing libraryAutomationScanDocument
			if json.Unmarshal(raw, &existing) == nil && existing.Files != nil && strings.EqualFold(filepath.Clean(existing.Root), filepath.Clean(doc.Root)) {
				current = existing
				current.Version = libraryDuplicateCacheVersion
				current.Root = filepath.Clean(doc.Root)
			}
		}
		for key, entry := range doc.Files {
			current.Files[key] = entry
		}
		return json.Marshal(current)
	})
}

// flacTrackTotal reads the explicit release length used by playlist album
// completion. TRACKNUMBER/TRACKTOTAL values such as "3/12" are accepted.
func flacTrackTotal(tags *flactags.Tags) int {
	if tags == nil {
		return 0
	}
	total := firstTagValue(tags.Raw, "TRACKTOTAL")
	if total == "" {
		total = firstTagValue(tags.Raw, "TOTALTRACKS")
	}
	if total == "" {
		_, total, _ = strings.Cut(firstTagValue(tags.Raw, "TRACKNUMBER"), "/")
	}
	value, _ := strconv.Atoi(strings.TrimSpace(total))
	return value
}

func (a *App) loadLibraryAlbumAudit(root string) libraryAlbumAuditDocument {
	empty := libraryAlbumAuditDocument{Version: 1, Root: filepath.Clean(root), Albums: map[string]libraryAlbumAuditRecord{}}
	doc := libraryAlbumAuditDocument{}
	found, err := a.loadJSONSetting(libraryAlbumAuditKey, &doc)
	if err != nil || !found || doc.Version != 1 || doc.Albums == nil || !strings.EqualFold(filepath.Clean(doc.Root), empty.Root) {
		return empty
	}
	return doc
}

func (a *App) saveLibraryAlbumAudit(doc libraryAlbumAuditDocument) error {
	if doc.Albums == nil {
		doc.Albums = map[string]libraryAlbumAuditRecord{}
	}
	return a.casMutateJSON(libraryAlbumAuditKey, func(found bool, raw []byte) ([]byte, error) {
		current := libraryAlbumAuditDocument{Version: 1, Root: filepath.Clean(doc.Root), Albums: map[string]libraryAlbumAuditRecord{}}
		if found && len(raw) > 0 {
			var existing libraryAlbumAuditDocument
			if json.Unmarshal(raw, &existing) == nil && existing.Albums != nil && strings.EqualFold(filepath.Clean(existing.Root), filepath.Clean(doc.Root)) {
				existing.Version = 1
				existing.Root = filepath.Clean(doc.Root)
				current = existing
			}
		}
		for key, entry := range doc.Albums {
			current.Albums[key] = entry
		}
		return json.Marshal(current)
	})
}

func decodeLibraryAutomationSettings(found bool, raw []byte) (libraryAutomationSettings, error) {
	out := defaultLibraryAutomationSettings()
	if !found || len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return libraryAutomationSettings{}, err
	}
	if out.IntervalHours < 1 || out.IntervalHours > 168 {
		out.IntervalHours = 6
	}
	return out, nil
}

// updateLibraryAutomationSettings 在 CAS 重试中基于最新文档应用修改。
func (a *App) updateLibraryAutomationSettings(mutate func(*libraryAutomationSettings) error) (libraryAutomationSettings, error) {
	var saved libraryAutomationSettings
	_, err := updateTypedSetting(a, libraryAutomationSettingsKey, decodeLibraryAutomationSettings, func(v *libraryAutomationSettings) error {
		if err := mutate(v); err != nil {
			return err
		}
		if v.IntervalHours < 1 || v.IntervalHours > 168 {
			v.IntervalHours = 6
		}
		v.UpdatedNS = a.now().UnixNano()
		saved = *v
		return nil
	})
	return saved, err
}

func (a *App) saveLibraryAutomationSettings(in libraryAutomationSettings) (libraryAutomationSettings, error) {
	return a.updateLibraryAutomationSettings(func(cur *libraryAutomationSettings) error {
		*cur = in
		return nil
	})
}

type cachedLibraryScan struct {
	Size                  int64                       `json:"size"`
	ModNS                 int64                       `json:"mod_ns"`
	MetadataVersion       int                         `json:"metadata_version,omitempty"`
	NeedsCatalog          bool                        `json:"needs_catalog"`
	NeedsArtwork          bool                        `json:"needs_artwork"`
	Codec                 string                      `json:"codec,omitempty"`
	Duration              float64                     `json:"duration,omitempty"`
	Artist                string                      `json:"artist,omitempty"`
	AlbumArtist           string                      `json:"album_artist,omitempty"`
	Artists               []string                    `json:"artists,omitempty"`
	Album                 string                      `json:"album,omitempty"`
	Title                 string                      `json:"title,omitempty"`
	TrackTotal            int                         `json:"track_total,omitempty"`
	ArtworkSize           int64                       `json:"artwork_size,omitempty"`
	ArtworkModNS          int64                       `json:"artwork_mod_ns,omitempty"`
	LyricsSize            int64                       `json:"lyrics_size,omitempty"`
	LyricsModNS           int64                       `json:"lyrics_mod_ns,omitempty"`
	LyricsSHA256          string                      `json:"lyrics_sha256,omitempty"`
	LegacyLyricsSize      int64                       `json:"legacy_lyrics_size,omitempty"`
	LegacyLyricsMod       int64                       `json:"legacy_lyrics_mod_ns,omitempty"`
	LegacyLyricsSHA       string                      `json:"legacy_lyrics_sha256,omitempty"`
	LyricsDigestCheckedNS int64                       `json:"lyrics_digest_checked_ns,omitempty"`
	ArtworkCheckedNS      int64                       `json:"artwork_checked_ns,omitempty"`
	ArtworkValid          bool                        `json:"artwork_valid,omitempty"`
	ArtworkRefresh        bool                        `json:"artwork_refresh,omitempty"`
	Duplicate             *cachedDuplicateFingerprint `json:"duplicate,omitempty"`
	DuplicateOnly         bool                        `json:"duplicate_only,omitempty"`
}

// cachedDuplicateFingerprint stores the expensive decode result for an
// unchanged file. It is persisted in the existing maintenance scan document,
// so repeated whole-library dedupe passes do not hash and decode the same
// candidates again.
type cachedDuplicateFingerprint struct {
	FileSize         int64   `json:"file_size,omitempty"`
	FileModNS        int64   `json:"file_mod_ns,omitempty"`
	FileSHA256       string  `json:"file_sha256,omitempty"`
	PCMSHA256        string  `json:"pcm_sha256,omitempty"`
	Codec            string  `json:"codec,omitempty"`
	SampleRate       uint32  `json:"sample_rate,omitempty"`
	Channels         int     `json:"channels,omitempty"`
	BitsPerSample    int     `json:"bits_per_sample,omitempty"`
	BitRate          int64   `json:"bit_rate,omitempty"`
	Duration         float64 `json:"duration,omitempty"`
	Lossless         bool    `json:"lossless,omitempty"`
	Valid            bool    `json:"valid,omitempty"`
	DecoderAvailable bool    `json:"decoder_available"`
	ProbeError       string  `json:"probe_error,omitempty"`
}

type cachedLibraryDirState struct {
	DirModNS        int64  `json:"dir_mod_ns,omitempty"`
	FileCount       int    `json:"file_count,omitempty"`
	Signature       string `json:"signature,omitempty"`
	MetadataVersion int    `json:"metadata_version,omitempty"`
}

type libraryAutomationScanDocument struct {
	Version   int                              `json:"version"`
	Root      string                           `json:"root"`
	Files     map[string]cachedLibraryScan     `json:"files"`
	DirStates map[string]cachedLibraryDirState `json:"dir_states,omitempty"`
}

type libraryAlbumAuditRecord struct {
	ExpectedTracks int    `json:"expected_tracks"`
	LocalFiles     int    `json:"local_files"`
	Expandable     bool   `json:"expandable"`
	Signature      string `json:"signature"`
	CheckedNS      int64  `json:"checked_ns"`
}

type libraryAlbumAuditDocument struct {
	Version int                                `json:"version"`
	Root    string                             `json:"root"`
	Albums  map[string]libraryAlbumAuditRecord `json:"albums"`
}

type libraryAutomationReport struct {
	Running             bool     `json:"running"`
	Phase               string   `json:"phase,omitempty"`
	Started             string   `json:"started,omitempty"`
	Finished            string   `json:"finished,omitempty"`
	LastProgress        string   `json:"last_progress,omitempty"`
	Current             string   `json:"current,omitempty"`
	Cancelled           bool     `json:"cancelled,omitempty"`
	IndexedAdded        int      `json:"indexed_added"`
	IndexedPruned       int      `json:"indexed_pruned"`
	IndexChecked        int      `json:"index_checked"`
	ScanTotal           int      `json:"scan_total"`
	ScanChecked         int      `json:"scan_checked"`
	ScanReused          int      `json:"scan_reused"`
	ScanFailed          int      `json:"scan_failed"`
	ScrapeCandidates    int      `json:"scrape_candidates"`
	ArtworkCandidates   int      `json:"artwork_candidates"`
	ScrapeProcessed     int      `json:"scrape_processed"`
	ScrapeSkipped       int      `json:"scrape_skipped"`
	ArtworkProcessed    int      `json:"artwork_processed"`
	ArtworkSkipped      int      `json:"artwork_skipped"`
	ScrapeWritten       int      `json:"scrape_written"`
	ArtworkWritten      int      `json:"artwork_written"`
	ArtworkFailed       int      `json:"artwork_failed"`
	Backlog             bool     `json:"backlog,omitempty"`
	ScrapeFailed        int      `json:"scrape_failed"`
	RetryAfterSec       int      `json:"retry_after_sec,omitempty"`
	DuplicateCandidates int      `json:"duplicate_candidates"`
	DuplicateChecked    int      `json:"duplicate_checked"`
	DuplicateGroups     int      `json:"duplicate_groups"`
	Deduplicated        int      `json:"deduplicated"`
	CacheReclaimedFiles int      `json:"cache_reclaimed_files"`
	CacheReclaimedBytes int64    `json:"cache_reclaimed_bytes"`
	CacheUsedBytes      int64    `json:"cache_used_bytes"`
	CacheLimitBytes     int64    `json:"cache_limit_bytes"`
	CacheOverLimit      bool     `json:"cache_over_limit,omitempty"`
	UpgradeJobs         int      `json:"upgrade_jobs"`
	ExpandJobs          int      `json:"expand_jobs"`
	Errors              []string `json:"errors,omitempty"`
	ErrorCount          int      `json:"error_count"`
	BlockedBy           string   `json:"blocked_by,omitempty"`
	BlockedReason       string   `json:"blocked_reason,omitempty"`
	Note                string   `json:"note,omitempty"`
}

func (r *libraryAutomationReport) deferFor(seconds int, note string) {
	r.Backlog = true
	if seconds >= r.RetryAfterSec {
		r.RetryAfterSec = seconds
		r.Note = note
	}
}

type libraryAutomationState struct {
	mu           sync.Mutex
	running      bool
	report       libraryAutomationReport
	cancel       context.CancelFunc
	done         chan struct{}
	attempts     map[string]time.Time
	lastProgress time.Time
}

func (s *libraryAutomationState) snapshot() (bool, libraryAutomationReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	report := s.report
	report.Running = s.running
	if len(s.report.Errors) > 0 {
		report.Errors = append([]string(nil), s.report.Errors...)
	}
	return s.running, report
}

func (s *libraryAutomationState) setPhase(phase string) {
	now := time.Now()
	s.mu.Lock()
	s.report.Phase = phase
	s.report.LastProgress = now.Format(time.RFC3339)
	s.lastProgress = now
	s.mu.Unlock()
}

func (s *libraryAutomationState) touch(phase, current string) {
	now := time.Now()
	s.mu.Lock()
	if phase != "" {
		s.report.Phase = phase
	}
	s.report.Current = scrub(current)
	s.report.LastProgress = now.Format(time.RFC3339)
	s.lastProgress = now
	s.mu.Unlock()
}

func (s *libraryAutomationState) addError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.report.ErrorCount++
	message := scrub(err.Error())
	if len(s.report.Errors) < 20 {
		s.report.Errors = append(s.report.Errors, message)
	} else {
		copy(s.report.Errors, s.report.Errors[1:])
		s.report.Errors[len(s.report.Errors)-1] = message
	}
	s.mu.Unlock()
}

func (s *libraryAutomationState) update(fn func(*libraryAutomationReport)) {
	s.mu.Lock()
	fn(&s.report)
	s.mu.Unlock()
}

func (s *libraryAutomationState) claimAttempt(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempts == nil {
		s.attempts = map[string]time.Time{}
	}
	if last := s.attempts[key]; !last.IsZero() && now.Sub(last) < 24*time.Hour {
		return false
	}
	s.attempts[key] = now
	return true
}

func (s *libraryAutomationState) releaseAttempt(key string) {
	s.mu.Lock()
	if s.attempts != nil {
		delete(s.attempts, key)
	}
	s.mu.Unlock()
}

func (s *libraryAutomationState) begin(parent context.Context) (context.Context, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil, false
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	s.running = true
	s.cancel = cancel
	s.done = make(chan struct{})
	started := time.Now()
	s.lastProgress = started
	s.report = libraryAutomationReport{Running: true, Started: started.Format(time.RFC3339), LastProgress: started.Format(time.RFC3339), Phase: "queued"}
	return ctx, true
}

func (s *libraryAutomationState) finish(err error, note string) {
	s.mu.Lock()
	if errors.Is(err, context.Canceled) {
		s.report.Cancelled = true
	} else if err != nil && len(s.report.Errors) < 20 {
		s.report.Errors = append(s.report.Errors, scrub(err.Error()))
	}
	s.report.Running = false
	s.report.Finished = time.Now().Format(time.RFC3339)
	s.report.Note = note
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.done != nil {
		close(s.done)
		s.done = nil
	}
	s.running = false
	s.mu.Unlock()
}

func (s *libraryAutomationState) wait(ctx context.Context) bool {
	s.mu.Lock()
	done := s.done
	running := s.running
	s.mu.Unlock()
	if !running || done == nil {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-done:
		return true
	}
}

func (s *libraryAutomationState) stop() {
	s.mu.Lock()
	if s.running {
		s.report.Note = "正在停止；当前网络请求或文件操作结束后退出"
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
}

func (s *libraryAutomationState) stopIfStalled(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.lastProgress.IsZero() || now.Sub(s.lastProgress) < libraryAutomationStallTimeout {
		return false
	}
	if len(s.report.Errors) < 20 {
		s.report.Errors = append(s.report.Errors, scrub(fmt.Sprintf("自动维护超过 %s 没有进度，已安全停止并保留已完成结果", libraryAutomationStallTimeout)))
	}
	if s.cancel != nil {
		s.cancel()
	}
	return true
}

func (a *App) runLibraryAutomationScheduler(stop <-chan struct{}) {
	lastBacklogFinished := ""
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			if a.pipelinePaused() {
				continue
			}
			settings, err := a.loadLibraryAutomationSettings()
			if err != nil {
				continue
			}
			if !settings.Enabled {
				continue
			}
			delay := time.Duration(settings.IntervalHours) * time.Hour
			if delay <= 0 {
				delay = libraryAutomationDefaultInterval
			}
			checkpoint, checkpointErr := a.loadLibraryAutomationCheckpoint()
			if checkpointErr != nil {
				a.libraryAutomation.addError(fmt.Errorf("读取自动维护计划失败: %w", checkpointErr))
				// 检查点损坏时原地重建带冷却的合法检查点，避免每次 tick 报错并陷入 5 分钟全库重扫循环。
				_ = a.updateLibraryAutomationCheckpoint(func(cp *libraryAutomationSchedule) {
					if cp.RetryAfterNS == 0 {
						cp.RetryAfterNS = now.Add(libraryAutomationFailureRetry).UnixNano()
					}
					cp.LastStatus = "recovered"
				})
			}
			nextRun := libraryAutomationNextRun(now, checkpoint, delay)
			running, report := a.libraryAutomation.snapshot()
			if !running && report.Backlog && report.Finished != "" && report.Finished != lastBacklogFinished {
				retryDelay := time.Minute
				if report.BlockedBy != "" && retryDelay < libraryAutomationFailureRetry {
					retryDelay = libraryAutomationFailureRetry
				}
				if report.RetryAfterSec > int(retryDelay/time.Second) {
					retryDelay = time.Duration(report.RetryAfterSec) * time.Second
				}
				soon := now.Add(retryDelay)
				if soon.Before(nextRun) {
					nextRun = soon
				}
				lastBacklogFinished = report.Finished
			}
			if running || now.Before(nextRun) {
				continue
			}
			a.startLibraryAutomationRun("scheduled")
		}
	}
}
func (a *App) startLibraryAutomationRun(reason string) bool {
	if a == nil || a.libraryAutomation == nil {
		return false
	}
	settings, err := a.loadLibraryAutomationSettings()
	if err != nil {
		return false
	}
	return a.startLibraryAutomationRunWithSettings(reason, settings)
}

func (a *App) startLibraryScrapeRun(reason string) bool {
	settings, err := a.loadLibraryAutomationSettings()
	if err != nil {
		return false
	}
	settings.Scrape = true
	settings.Dedupe = false
	settings.Upgrade = false
	settings.Expand = false
	return a.startLibraryAutomationRunWithSettings(reason, settings)
}

func (a *App) startLibraryExpansionRun(reason string) bool {
	settings, err := a.loadLibraryAutomationSettings()
	if err != nil {
		return false
	}
	settings.Scrape = false
	settings.Dedupe = false
	settings.Upgrade = false
	settings.Expand = true
	return a.startLibraryAutomationRunWithSettings(reason, settings)
}
func (a *App) startLibraryUpgradeRun(reason string) bool {
	settings, err := a.loadLibraryAutomationSettings()
	if err != nil {
		return false
	}
	settings.Scrape = false
	settings.Dedupe = false
	settings.Upgrade = true
	settings.Expand = false
	return a.startLibraryAutomationRunWithSettings(reason, settings)
}

func (a *App) startLibraryAutomationRunWithSettings(reason string, settings libraryAutomationSettings) bool {
	ctx, started := a.libraryAutomation.begin(a.lifecycleContext())
	if !started {
		return false
	}
	if err := a.recordLibraryAutomationStarted(reason); err != nil {
		a.libraryAutomation.addError(fmt.Errorf("保存自动维护开始时间失败: %w", err))
	}
	a.startBackground("library-automation-watch", func() {
		a.watchLibraryAutomationRun(ctx)
	})
	a.startBackground("library-automation-run", func() {
		var runErr error
		defer func() {
			if recovered := recover(); recovered != nil {
				runErr = fmt.Errorf("自动维护内部异常: %v", recovered)
			}
			_, report := a.libraryAutomation.snapshot()
			if err := a.recordLibraryAutomationFinishedWithBacklog(runErr, report.Backlog, report.RetryAfterSec, report.BlockedBy); err != nil {
				a.libraryAutomation.addError(fmt.Errorf("保存自动维护完成时间失败: %w", err))
			}
			a.libraryAutomation.finish(runErr, "本轮自动维护由"+reason+"触发")
		}()
		runErr = a.runLibraryAutomationPass(ctx, settings)
	})
	return true
}

func (a *App) watchLibraryAutomationRun(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if a.libraryAutomation.stopIfStalled(now) {
				return
			}
		}
	}
}

func (a *App) runLibraryAutomationPass(ctx context.Context, settings libraryAutomationSettings) error {
	state := a.libraryAutomation
	root := a.libraryDir()
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return fmt.Errorf("音乐库目录不可用")
	}
	// Persist a separately migrated dedupe cache before the metadata scan can
	// rewrite the legacy shared document under the new scan-cache version.
	if err := a.migrateLibraryDuplicateCache(root); err != nil {
		state.addError(fmt.Errorf("迁移去重指纹缓存失败: %w", err))
	}

	checkpoint, checkpointErr := a.loadLibraryAutomationCheckpoint()
	if checkpointErr != nil {
		state.addError(fmt.Errorf("读取索引检查点失败: %w", checkpointErr))
		checkpoint = libraryAutomationSchedule{Version: libraryAutomationCheckpointVersion}
	}
	if libraryAutomationReindexDue(a.now(), checkpoint, root) {
		state.setPhase("reindex")
		state.touch("reindex", "正在低速核对现有索引")
		added, _, pruned, err := a.indexLibraryTreePaced(ctx, root, func(checked int, current string) {
			state.update(func(report *libraryAutomationReport) { report.IndexChecked = checked })
			state.touch("reindex", current)
		})
		if err != nil {
			return fmt.Errorf("增量索引失败: %w", err)
		}
		state.update(func(report *libraryAutomationReport) {
			report.IndexedAdded = added
			report.IndexedPruned = pruned
		})
		if err := a.recordLibraryReindex(root); err != nil {
			state.addError(fmt.Errorf("保存索引完成时间失败: %w", err))
		}
	} else {
		state.touch("index", "持久索引仍新鲜，本轮跳过全库重扫")
	}

	paths, byDir, err := a.indexedLibraryAudio(root)
	if err != nil {
		return err
	}
	state.setPhase("cache")
	state.touch("cache", "正在回收已入库的旧流媒体缓存")
	// Published-cache verification can require hashing large staged copies.
	// Bound one maintenance pass so the 45-minute stall watchdog never kills a
	// run before scrape/dedupe/upgrade, and refresh progress while it works.
	const automationPublishedHashBudget = int64(512 << 20)
	freedBytes, freedFiles, cacheErr := a.pruneAudioCacheAllContext(ctx, audioCacheStaleAfter, a.now(), automationPublishedHashBudget, func(message string) {
		state.touch("cache", message)
	})
	if cacheErr != nil && ctx.Err() == nil {
		state.addError(fmt.Errorf("流媒体缓存回收失败: %w", cacheErr))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	cacheUsed, cacheLimit, _, cacheUsageErr := a.audioCacheUsageSnapshot()
	if cacheUsageErr != nil {
		state.addError(fmt.Errorf("读取 SSD 缓存占用失败: %w", cacheUsageErr))
	}
	state.update(func(report *libraryAutomationReport) {
		report.CacheReclaimedBytes = freedBytes
		report.CacheReclaimedFiles = freedFiles
		report.CacheUsedBytes = cacheUsed
		report.CacheLimitBytes = cacheLimit
		report.CacheOverLimit = cacheLimit > 0 && cacheUsed > cacheLimit
	})
	if settings.Scrape {
		state.setPhase("scrape")
		a.runAutomatedScrape(ctx, root, paths, settings.Upgrade)
	}
	if ctx.Err() == nil {
		// 合辑目录缺少统一目录封面时，Plex/Navidrome 会把单曲内嵌图当成
		// 专辑封面；在每轮自动化扫描后补齐缺失的 cover.jpg。
		a.ensureLibraryCompilationCovers(ctx, byDir)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if settings.Dedupe {
		state.setPhase("dedupe")
		if a.runAutomatedDeduplication(ctx) {
			state.update(func(report *libraryAutomationReport) { report.Backlog = true })
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if settings.Upgrade || settings.Expand {
		state.setPhase("library_workflows")
		a.enqueueLibraryMaintenanceWorkflows(ctx, byDir, settings)
	}
	return ctx.Err()
}

func (a *App) indexedLibraryAudio(root string) ([]string, map[string][]string, error) {
	entries, err := audiorelease.ListIndexed(a.engine)
	if err != nil {
		return nil, nil, err
	}
	root = filepath.Clean(root)
	paths := []string{}
	byDir := map[string][]string{}
	seen := map[string]bool{}
	for _, row := range entries {
		if !row.FilePresent {
			continue
		}
		path := filepath.Clean(a.entryFilePath(row))
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		if !audioExtensions[ext] {
			continue
		}
		key := strings.ToLower(path)
		if seen[key] {
			continue
		}
		seen[key] = true
		paths = append(paths, path)
		byDir[filepath.Dir(path)] = append(byDir[filepath.Dir(path)], path)
	}
	sort.Strings(paths)
	for dir := range byDir {
		sort.Strings(byDir[dir])
	}
	return paths, byDir, nil
}

type libraryAutomationScanInput struct {
	path            string
	key             string
	cached          cachedLibraryScan
	hasCache        bool
	covers          *automationCoverCache
	fastReused      bool
	fastEntry       cachedLibraryScan
	startGeneration uint64
}

type automationCoverCache struct {
	mu   sync.RWMutex
	dirs map[string]bool
}

func newAutomationCoverCache() *automationCoverCache {
	return &automationCoverCache{dirs: map[string]bool{}}
}

func (c *automationCoverCache) hasValidCover(dir string) bool {
	if c == nil {
		return folderHasValidCover(dir)
	}
	c.mu.RLock()
	value, ok := c.dirs[dir]
	c.mu.RUnlock()
	if ok {
		return value
	}
	value = folderHasValidCover(dir)
	c.mu.Lock()
	c.dirs[dir] = value
	c.mu.Unlock()
	return value
}

// folderHasValidCover 识别目录级封面（cover/folder/front.*），与 Navidrome /
// Plex / Roon 的目录封面优先级一致；命中时无需把已有封面的每个曲目当作缺封面。
func folderHasValidCover(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
			continue
		}
		base := strings.ToLower(strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
		if base != "cover" && base != "folder" && base != "front" {
			continue
		}
		if validCoverSidecar(filepath.Join(dir, entry.Name())) {
			return true
		}
	}
	return false
}

type libraryAutomationScanResult struct {
	input      libraryAutomationScanInput
	entry      cachedLibraryScan
	ok         bool
	reused     bool
	fastReused bool
	missing    bool
	err        error
}

// automationScanFile 是 runAutomatedScrape 的测试接缝。
var automationScanFile = scanAutomationFile

// automationDirValidationHook 是目录签名校验完成、worker 启动前的测试接缝。
var automationDirValidationHook func()

func scanAutomationFile(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
	result := libraryAutomationScanResult{input: input}
	if ctx.Err() != nil {
		result.err = ctx.Err()
		return result
	}
	info, err := os.Stat(input.path)
	if err != nil {
		if os.IsNotExist(err) {
			result.missing = true
			return result
		}
		result.err = fmt.Errorf("%s: 文件状态读取失败: %w", filepath.Base(input.path), err)
		return result
	}
	cacheAudioMatch := input.hasCache && !input.cached.DuplicateOnly && input.cached.Size == info.Size() && input.cached.ModNS == info.ModTime().UnixNano()
	// Metadata enrichment is filled lazily by playlist audits. Requiring a
	// cache-wide version bump here forced every unchanged library file through
	// the tag reader after each release, turning a routine scan into hours of
	// random I/O on large mechanical libraries.
	if cacheAudioMatch && cachedArtworkFresh(input.path, input.cached, time.Now()) {
		result.entry = input.cached
		result.ok = true
		result.reused = true
		return result
	}
	entry := cachedLibraryScan{Size: info.Size(), ModNS: info.ModTime().UnixNano()}
	if cacheAudioMatch {
		entry = input.cached
		entry.Size = info.Size()
		entry.ModNS = info.ModTime().UnixNano()
	} else if input.hasCache && input.cached.Duplicate != nil {
		entry.Duplicate = input.cached.Duplicate
	}
	refreshArtwork := cacheAudioMatch && artworkRefreshDue(input.cached, time.Now())
	if strings.EqualFold(filepath.Ext(input.path), ".flac") {
		tags, readErr := readFLACTagsPrefix(input.path)
		if readErr != nil {
			// Fallback to generic audio probing for misnamed lossy files carrying
			// a .flac extension so they enter the lossless upgrade pool cleanly
			// instead of failing every automation pass.
			if genericInfo, probeErr := probeGenericAudio(ctx, input.path); probeErr == nil && genericInfo.Codec != "" {
				entry.NeedsCatalog = true
				entry.NeedsArtwork = maintenanceMissingSidecarsWithCache(input.path, input.covers)
				entry.Codec = "flac-lossy"
				if isLossyUpgradeSource(genericInfo.Codec) {
					entry.Codec = genericInfo.Codec
				} else if strings.EqualFold(genericInfo.Codec, "flac") {
					// 仅为标签非 UTF-8 导致 strict FLAC 解析失败时，音频本体仍是
					// 无损 FLAC，不能降级标记为 flac-lossy。
					entry.Codec = "flac"
				}
				entry.Duration = genericInfo.Duration
				entry.Artist = genericInfo.Artist
				entry.AlbumArtist = genericInfo.AlbumArtist
				entry.Album = genericInfo.Album
				entry.Title = genericInfo.Title
				entry.Artists = splitPlaylistArtists(firstNonEmpty(genericInfo.Artist, genericInfo.AlbumArtist))
				entry.MetadataVersion = libraryAutomationMetadataVersion
			} else {
				// 真正损坏或 0 字节的残损文件：写入缓存标记为 corrupt，避免每轮维护计划反复刷屏「标签读取失败」
				entry.Codec = "corrupt"
				entry.NeedsCatalog = false
				entry.NeedsArtwork = false
				entry.MetadataVersion = libraryAutomationMetadataVersion
				result.entry = entry
				return result
			}
		} else {
			entry.NeedsCatalog = maintenanceNeedsCatalogTags(tags)
			entry.NeedsArtwork = maintenanceMissingArtworkWithCache(input.path, tags, input.covers)
			entry.Codec = "flac"
			if isLossyFLACProvenance(firstTagValue(tags.Raw, "COMMENT")) {
				entry.Codec = "flac-lossy"
			}
			entry.Duration, _ = flacDuration(tags.StreamInfo)
			entry.Artist = strings.TrimSpace(tags.Artist)
			entry.AlbumArtist = strings.TrimSpace(tags.AlbumArtist)
			entry.Artists = append([]string(nil), fileArtistValues(tags)...)
			entry.Album = strings.TrimSpace(tags.Album)
			entry.Title = strings.TrimSpace(tags.Title)
			entry.TrackTotal = flacTrackTotal(tags)
			entry.MetadataVersion = libraryAutomationMetadataVersion
		}
	} else {
		genericInfo, probeErr := probeGenericAudio(ctx, input.path)
		if probeErr != nil {
			result.err = fmt.Errorf("%s: 音频探测失败: %w", filepath.Base(input.path), probeErr)
			return result
		}
		entry.NeedsCatalog = maintenanceNeedsGenericTags(genericInfo)
		entry.NeedsArtwork = maintenanceMissingSidecarsWithCache(input.path, input.covers)
		entry.Codec = genericInfo.Codec
		entry.Duration = genericInfo.Duration
		entry.Artist = genericInfo.Artist
		entry.AlbumArtist = genericInfo.AlbumArtist
		entry.Album = genericInfo.Album
		entry.Title = genericInfo.Title
		entry.Artists = splitPlaylistArtists(firstNonEmpty(genericInfo.Artist, genericInfo.AlbumArtist))
		entry.MetadataVersion = libraryAutomationMetadataVersion
	}
	if refreshArtwork && !entry.NeedsArtwork {
		entry.NeedsArtwork = true
	}
	entry.ArtworkRefresh = refreshArtwork
	recordArtworkValidation(&entry, input.path, time.Now())
	result.entry = entry
	result.ok = true
	return result
}

func automationCacheKey(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	return filepath.ToSlash(rel)
}

func automationDirStateKey(root, dir string) string {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		rel = dir
	}
	return filepath.ToSlash(rel)
}

type automationDirMember struct {
	name    string
	size    int64
	modNS   int64
	sidecar bool
}

func automationDirImageSidecar(name string, audioNames, audioStems map[string]bool) bool {
	lower := strings.ToLower(name)
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".jpg", ".jpeg", ".png":
	default:
		return false
	}
	stem := strings.TrimSuffix(lower, ext)
	if stem == "cover" || stem == "folder" || stem == "front" {
		return true
	}
	if audioStems[stem] {
		return true
	}
	for audio := range audioNames {
		if strings.HasPrefix(lower, audio+".") {
			return true
		}
	}
	return false
}

func automationDirSignature(members []automationDirMember) string {
	ordered := append([]automationDirMember(nil), members...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name != ordered[j].name {
			return ordered[i].name < ordered[j].name
		}
		if ordered[i].size != ordered[j].size {
			return ordered[i].size < ordered[j].size
		}
		return ordered[i].modNS < ordered[j].modNS
	})
	hash := sha256.New()
	for _, member := range ordered {
		kind := "audio"
		if member.sidecar {
			kind = "sidecar"
		}
		fmt.Fprintf(hash, "%s\x00%s\x00%d\x00%d\n", kind, member.name, member.size, member.modNS)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// automationDirSnapshot 枚举目录内全部音频文件及所属边车（.lrc、封面图片、
// 音频同名前缀边车）并生成成员签名快照。
func automationDirSnapshot(dir string) (cachedLibraryDirState, map[string]bool, bool) {
	dirInfo, err := os.Stat(dir)
	if err != nil || !dirInfo.IsDir() {
		return cachedLibraryDirState{}, nil, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return cachedLibraryDirState{}, nil, false
	}
	audioNames := make(map[string]bool, len(entries))
	audioStems := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(entry.Name())), ".")
		if !audioExtensions[ext] {
			continue
		}
		lower := strings.ToLower(entry.Name())
		audioNames[lower] = true
		audioStems[strings.TrimSuffix(lower, strings.ToLower(filepath.Ext(lower)))] = true
	}
	members := make([]automationDirMember, 0, len(entries))
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
		isAudio := audioExtensions[ext]
		isSidecar := ext == "lrc" || automationDirImageSidecar(name, audioNames, audioStems)
		if !isAudio && !isSidecar {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.IsDir() {
			return cachedLibraryDirState{}, nil, false
		}
		members = append(members, automationDirMember{
			name:    name,
			size:    info.Size(),
			modNS:   info.ModTime().UnixNano(),
			sidecar: !isAudio,
		})
		if isAudio {
			names[name] = true
		}
	}
	return cachedLibraryDirState{
		DirModNS:        dirInfo.ModTime().UnixNano(),
		FileCount:       len(members),
		Signature:       automationDirSignature(members),
		MetadataVersion: libraryAutomationMetadataVersion,
	}, names, true
}

func (a *App) runAutomatedScrape(ctx context.Context, root string, paths []string, repairInvalid bool) {
	state := a.libraryAutomation
	// 在读取扫描缓存和启动任何 worker 之前登记活跃路径并记录失效代数：
	// 否则并发失效可能先于登记执行（scanActivePaths 为空而漏递增代数），
	// 随后扫描又捕获新快照写回，复活刚被失效删除的旧缓存。
	pathByKey := make(map[string]string, len(paths))
	scanPaths := make([]string, 0, len(paths))
	covers := newAutomationCoverCache()
	inputs := make([]libraryAutomationScanInput, 0, len(paths))
	for _, path := range paths {
		key := automationCacheKey(root, path)
		pathByKey[key] = path
		scanPaths = append(scanPaths, path)
		inputs = append(inputs, libraryAutomationScanInput{path: path, key: key, covers: covers})
	}
	endScanTracking := a.beginScanCacheTracking(scanPaths)
	defer endScanTracking()
	startGeneration := make(map[string]uint64, len(pathByKey))
	for key, path := range pathByKey {
		startGeneration[key] = a.scanCacheInvalidationGeneration(path)
	}
	cache := a.loadLibraryAutomationScanCache(root)
	nextCache := libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion,
		Root:    filepath.Clean(root),
		Files:   make(map[string]cachedLibraryScan, len(cache.Files)),
	}
	for key, entry := range cache.Files {
		nextCache.Files[key] = entry
	}
	for i := range inputs {
		entry, ok := cache.Files[inputs[i].key]
		inputs[i].cached = entry
		inputs[i].hasCache = ok
		inputs[i].startGeneration = startGeneration[inputs[i].key]
	}

	// 目录成员签名校验：目录内音频文件名 + Size + ModNS 摘要未变且所有文件
	// 仍在未失效的扫描缓存中时，直接复用缓存结果，跳过逐文件磁盘重读与标签解析。
	type automationDirCandidate struct {
		key        string
		indexes    []int
		snapshot   cachedLibraryDirState
		snapshotOK bool
		fastReused bool
	}
	dirGroups := map[string]*automationDirCandidate{}
	dirOrder := make([]string, 0)
	for i := range inputs {
		dirKey := automationDirStateKey(root, filepath.Dir(inputs[i].path))
		group, exists := dirGroups[dirKey]
		if !exists {
			group = &automationDirCandidate{key: dirKey}
			dirGroups[dirKey] = group
			dirOrder = append(dirOrder, dirKey)
		}
		group.indexes = append(group.indexes, i)
	}
	fastReusedDirs := map[string]bool{}
	for _, dirKey := range dirOrder {
		group := dirGroups[dirKey]
		dir := filepath.Dir(inputs[group.indexes[0]].path)
		snapshot, diskNames, ok := automationDirSnapshot(dir)
		if ok {
			group.snapshot = snapshot
			group.snapshotOK = true
		}
		if !group.snapshotOK {
			continue
		}
		saved, ok := cache.DirStates[dirKey]
		if !ok || saved.MetadataVersion != libraryAutomationMetadataVersion ||
			saved.FileCount != group.snapshot.FileCount || saved.Signature != group.snapshot.Signature ||
			saved.DirModNS != group.snapshot.DirModNS {
			continue
		}
		allCached := true
		for name := range diskNames {
			if _, exists := cache.Files[automationCacheKey(root, filepath.Join(dir, name))]; !exists {
				allCached = false
				break
			}
		}
		now := time.Now()
		for _, index := range group.indexes {
			input := inputs[index]
			if !allCached || !diskNames[filepath.Base(input.path)] || !input.hasCache || input.cached.DuplicateOnly ||
				a.scanCacheInvalidationGeneration(input.path) != input.startGeneration ||
				!cachedArtworkFresh(input.path, input.cached, now) || artworkRefreshDue(input.cached, now) {
				allCached = false
				break
			}
		}
		if !allCached {
			continue
		}
		group.fastReused = true
		fastReusedDirs[dirKey] = true
		for _, index := range group.indexes {
			inputs[index].fastReused = true
			inputs[index].fastEntry = inputs[index].cached
		}
	}
	if automationDirValidationHook != nil {
		automationDirValidationHook()
	}

	state.update(func(report *libraryAutomationReport) {
		report.ScanTotal = len(inputs)
		report.ScanChecked = 0
		report.ScanReused = 0
		report.ScanFailed = 0
	})
	state.touch("scrape", "正在扫描音乐库")

	workers := libraryAutomationScanWorkers
	if runtime.GOMAXPROCS(0) < workers {
		workers = runtime.GOMAXPROCS(0)
	}
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan libraryAutomationScanInput)
	results := make(chan libraryAutomationScanResult, workers)
	var workersWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		workersWG.Add(1)
		go func() {
			defer workersWG.Done()
			restore := ioprio.LowerBackground()
			defer restore()
			for input := range jobs {
				if input.fastReused {
					if a.scanCacheInvalidationGeneration(input.path) == input.startGeneration {
						results <- libraryAutomationScanResult{input: input, entry: input.fastEntry, ok: true, reused: true, fastReused: true}
						continue
					}
					// 目录签名校验后文件被并发失效：退回逐文件扫描并忽略旧缓存。
					input.fastReused = false
					input.fastEntry = cachedLibraryScan{}
					input.hasCache = false
					input.cached = cachedLibraryScan{}
				}
				results <- automationScanFile(ctx, input)
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, input := range inputs {
			select {
			case <-ctx.Done():
				return
			case jobs <- input:
			}
		}
	}()
	go func() {
		workersWG.Wait()
		close(results)
	}()

	seen := make(map[string]bool, len(inputs))
	repairTracks := make([]localWorkflowTrack, 0)
	repairSeen := map[string]bool{}
	checked, reused, failed := 0, 0, 0
	pendingUpdates := map[string]cachedLibraryScan{}
	pendingGeneration := map[string]uint64{}
	pendingDeletes := map[string]bool{}
	pendingDirUpdates := map[string]cachedLibraryDirState{}
	pendingDirDeletes := map[string]bool{}
	invalidated := map[string]bool{}
	dirBad := map[string]bool{}
	dirCompleted := map[string]int{}
	flushScanCache := func(prune bool) error {
		if len(pendingUpdates) == 0 && len(pendingDeletes) == 0 &&
			len(pendingDirUpdates) == 0 && len(pendingDirDeletes) == 0 && !prune {
			return nil
		}
		written := map[string]string{}
		writtenDirs := map[string]bool{}
		err := a.updateLibraryAutomationScanCacheWithDirStates(root, func(files map[string]cachedLibraryScan, dirs map[string]cachedLibraryDirState) {
			for key := range pendingDeletes {
				delete(files, key)
			}
			for key, entry := range pendingUpdates {
				path, hasPath := pathByKey[key]
				if hasPath {
					if gen, hasGen := pendingGeneration[key]; hasGen && a.scanCacheInvalidationGeneration(path) != gen {
						delete(files, key)
						continue
					}
				}
				files[key] = entry
				if hasPath {
					written[key] = path
				}
			}
			if prune {
				for key := range files {
					if !seen[key] {
						delete(files, key)
					}
				}
				for key := range dirs {
					if !fastReusedDirs[key] {
						delete(dirs, key)
					}
				}
			}
			for key := range pendingDirDeletes {
				delete(dirs, key)
			}
			for key, entry := range pendingDirUpdates {
				valid := true
				group := dirGroups[key]
				if group == nil {
					valid = false
				} else {
					for _, index := range group.indexes {
						input := inputs[index]
						if a.scanCacheInvalidationGeneration(input.path) != startGeneration[input.key] {
							valid = false
							break
						}
					}
				}
				if !valid {
					delete(dirs, key)
					continue
				}
				dirs[key] = entry
				writtenDirs[key] = true
			}
		})
		if err == nil && (len(written) > 0 || len(writtenDirs) > 0) {
			// CAS 提交后再次核对失效代数：若失效恰发生在 mutate 检查之后、CAS 提交之前，
			// 或失效时文档尚无该键，这里删除刚写入的条目，避免旧快照复活。
			stale := make([]string, 0)
			for key, path := range written {
				if gen, hasGen := pendingGeneration[key]; hasGen && a.scanCacheInvalidationGeneration(path) != gen {
					stale = append(stale, key)
				}
			}
			staleDirs := make([]string, 0)
			for key := range writtenDirs {
				group := dirGroups[key]
				if group == nil {
					staleDirs = append(staleDirs, key)
					continue
				}
				for _, index := range group.indexes {
					input := inputs[index]
					if a.scanCacheInvalidationGeneration(input.path) != startGeneration[input.key] {
						staleDirs = append(staleDirs, key)
						break
					}
				}
			}
			if len(stale) > 0 || len(staleDirs) > 0 {
				err = a.updateLibraryAutomationScanCacheWithDirStates(root, func(files map[string]cachedLibraryScan, dirs map[string]cachedLibraryDirState) {
					for _, key := range stale {
						delete(files, key)
					}
					for _, key := range staleDirs {
						delete(dirs, key)
					}
				})
			}
		}
		if err == nil {
			pendingUpdates = map[string]cachedLibraryScan{}
			pendingGeneration = map[string]uint64{}
			pendingDeletes = map[string]bool{}
			pendingDirUpdates = map[string]cachedLibraryDirState{}
			pendingDirDeletes = map[string]bool{}
		}
		return err
	}
	for result := range results {
		checked++
		seen[result.input.key] = true
		resultDirKey := automationDirStateKey(root, filepath.Dir(result.input.path))
		dirCompleted[resultDirKey]++
		if result.ok {
			nextCache.Files[result.input.key] = result.entry
			if result.reused {
				reused++
				delete(pendingUpdates, result.input.key)
				delete(pendingGeneration, result.input.key)
			} else {
				delete(pendingDeletes, result.input.key)
				gen := startGeneration[result.input.key]
				if a.scanCacheInvalidationGeneration(result.input.path) != gen {
					delete(pendingUpdates, result.input.key)
					delete(pendingGeneration, result.input.key)
				} else {
					pendingUpdates[result.input.key] = result.entry
					pendingGeneration[result.input.key] = gen
				}
			}
		} else if result.missing {
			dirBad[resultDirKey] = true
			delete(nextCache.Files, result.input.key)
			delete(pendingUpdates, result.input.key)
			delete(pendingGeneration, result.input.key)
			pendingDeletes[result.input.key] = true
			state.update(func(report *libraryAutomationReport) { report.IndexedPruned++ })
		} else {
			dirBad[resultDirKey] = true
			delete(nextCache.Files, result.input.key)
			delete(pendingUpdates, result.input.key)
			delete(pendingGeneration, result.input.key)
			pendingDeletes[result.input.key] = true
			failed++
			state.addError(result.err)
			if repairInvalid && strings.EqualFold(filepath.Ext(result.input.path), ".flac") && !repairSeen[result.input.path] {
				if track, probeErr := probeLocalWorkflowTrackForRepair(ctx, result.input.path); probeErr == nil && isLossyUpgradeSource(track.Codec) {
					repairSeen[result.input.path] = true
					repairTracks = append(repairTracks, track)
				}
			}
		}
		delay := libraryAutomationContentDelay
		if result.reused {
			delay = libraryAutomationReuseDelay
		}
		if result.fastReused {
			delay = 0
		}
		if delay > 0 {
			select {
			case <-ctx.Done():
				// Drain the bounded scanner channels instead of returning while a
				// producer or worker may still be blocked on send.
			case <-time.After(delay):
			}
		}
		if checked%100 == 0 || checked == len(inputs) {
			state.update(func(report *libraryAutomationReport) {
				report.ScanChecked = checked
				report.ScanReused = reused
				report.ScanFailed = failed
			})
			state.touch("scrape", result.input.path)
		}
		if checked%libraryAutomationCheckpoint == 0 {
			if err := flushScanCache(false); err != nil {
				state.addError(fmt.Errorf("扫描缓存检查点保存失败: %w", err))
			}
		}
	}
	for _, dirKey := range dirOrder {
		group := dirGroups[dirKey]
		if group.fastReused {
			continue
		}
		if dirBad[dirKey] {
			pendingDirDeletes[dirKey] = true
			continue
		}
		if group.snapshotOK && dirCompleted[dirKey] == len(group.indexes) {
			pendingDirUpdates[dirKey] = group.snapshot
		}
	}
	completeScan := checked == len(inputs) && ctx.Err() == nil
	if completeScan {
		for key := range nextCache.Files {
			if !seen[key] {
				delete(nextCache.Files, key)
			}
		}
	}
	for key := range invalidated {
		delete(nextCache.Files, key)
		delete(pendingUpdates, key)
		delete(pendingGeneration, key)
		pendingDeletes[key] = true
		if path, ok := pathByKey[key]; ok {
			pendingDirDeletes[automationDirStateKey(root, filepath.Dir(path))] = true
		}
	}
	if err := flushScanCache(completeScan); err != nil {
		state.addError(fmt.Errorf("扫描缓存保存失败: %w", err))
	} else {
		// Playlist previews reuse this document for tag and TRACKTOTAL reads.
		// A completed scan must replace the in-memory 10-minute snapshot.
		a.invalidatePlaylistLibraryCache()
	}
	if ctx.Err() != nil {
		return
	}
	for _, track := range repairTracks {
		// Old policy versions may have left a skipped/no-result job under the
		// same path. A versioned repair key creates exactly one new attempt for
		// genuinely corrupt audio while normal no-source tracks keep their
		// longer skipped-task cooldown.
		if a.enqueueMaintenanceWorkflowKey(ctx, "upgrade", []localWorkflowTrack{track}, filepath.Dir(track.Path), corruptRepairKeyPrefix) {
			state.update(func(report *libraryAutomationReport) { report.UpgradeJobs++ })
		}
	}

	catalogByDir := map[string][]string{}
	genericByDir := map[string][]string{}
	artworkDirect := []string{}
	artworkOverwrite := map[string]bool{}
	candidateCount := 0
	artworkCount := 0
	for _, input := range inputs {
		entry, ok := nextCache.Files[input.key]
		if !ok {
			continue
		}
		if entry.NeedsCatalog {
			if strings.EqualFold(filepath.Ext(input.path), ".flac") {
				catalogByDir[filepath.Dir(input.path)] = append(catalogByDir[filepath.Dir(input.path)], input.path)
			} else {
				genericByDir[filepath.Dir(input.path)] = append(genericByDir[filepath.Dir(input.path)], input.path)
			}
			candidateCount++
		}
		if entry.NeedsArtwork {
			artworkDirect = append(artworkDirect, input.path)
			artworkOverwrite[input.path] = entry.ArtworkRefresh
			artworkCount++
		}
	}
	state.update(func(report *libraryAutomationReport) {
		report.ScrapeCandidates = candidateCount
		report.ArtworkCandidates = artworkCount
	})
	state.touch("scrape", fmt.Sprintf("扫描完成：待补标签 %d，待补歌词封面 %d", candidateCount, artworkCount))

	catalogDeadline := time.Now().Add(libraryAutomationScrapeSlice)
	catalogSliceExpired := false
	catalogExpired := func() bool {
		if catalogSliceExpired || time.Now().Before(catalogDeadline) {
			return catalogSliceExpired
		}
		catalogSliceExpired = true
		state.update(func(report *libraryAutomationReport) {
			report.Backlog = true
			report.Note = "本轮标签刮削已达到独立安全时间片，下一轮自动继续；歌词封面、去重、升级与补全会继续获得执行时间"
		})
		return true
	}

	processed, skipped := 0, 0
	catalogPaused := false
	recordCatalogPause := func(err error) bool {
		var backoff *catalogBackoffError
		if !errors.As(err, &backoff) {
			return false
		}
		delaySec := int(backoff.delay / time.Second)
		state.update(func(report *libraryAutomationReport) {
			report.deferFor(delaySec, fmt.Sprintf("目录服务暂不可用，%d 分钟后自动继续刮削", (delaySec+59)/60))
		})
		return true
	}
	dirs := make([]string, 0, len(catalogByDir))
	for dir := range catalogByDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if ctx.Err() != nil || catalogPaused || catalogExpired() {
			break
		}
		dirPaths := catalogByDir[dir]
		for start := 0; start < len(dirPaths); start += scrapeBatchMaxFiles {
			if ctx.Err() != nil || catalogPaused || catalogExpired() {
				break
			}
			end := start + scrapeBatchMaxFiles
			if end > len(dirPaths) {
				end = len(dirPaths)
			}
			chunk := make([]string, 0, end-start)
			for _, path := range dirPaths[start:end] {
				if state.claimAttempt("catalog|"+path, time.Now()) {
					chunk = append(chunk, path)
				} else {
					skipped++
				}
			}
			if len(chunk) == 0 {
				continue
			}
			for _, path := range chunk {
				invalidated[automationCacheKey(root, path)] = true
			}
			counts, err := a.runAutomatedScrapeChunk(ctx, chunk, false)
			if err != nil || ctx.Err() != nil {
				for _, path := range chunk {
					state.releaseAttempt("catalog|" + path)
				}
			} else if len(counts.FailedPaths) > 0 {
				for _, path := range counts.FailedPaths {
					state.releaseAttempt("catalog|" + path)
				}
			}
			processed += len(chunk)
			state.update(func(report *libraryAutomationReport) {
				report.ScrapeProcessed = processed
				report.ScrapeSkipped = skipped
				report.ScrapeWritten += counts.Written
				report.ScrapeFailed += counts.Failed
			})
			state.touch("scrape", dir)
			if err != nil {
				state.addError(fmt.Errorf("%s: 整库刮削失败: %w", filepath.Base(dir), err))
				catalogPaused = recordCatalogPause(err)
				if catalogPaused {
					break
				}
			}
		}
	}

	genericDirs := make([]string, 0, len(genericByDir))
	for dir := range genericByDir {
		genericDirs = append(genericDirs, dir)
	}
	sort.Strings(genericDirs)
	for _, dir := range genericDirs {
		if ctx.Err() != nil || catalogPaused || catalogExpired() {
			break
		}
		dirPaths := genericByDir[dir]
		for start := 0; start < len(dirPaths); start += scrapeBatchMaxFiles {
			if ctx.Err() != nil || catalogPaused || catalogExpired() {
				break
			}
			end := start + scrapeBatchMaxFiles
			if end > len(dirPaths) {
				end = len(dirPaths)
			}
			chunk := make([]string, 0, end-start)
			for _, path := range dirPaths[start:end] {
				if state.claimAttempt("catalog-generic|"+path, time.Now()) {
					chunk = append(chunk, path)
				} else {
					skipped++
				}
			}
			if len(chunk) == 0 {
				continue
			}
			for _, path := range chunk {
				invalidated[automationCacheKey(root, path)] = true
			}
			counts, err := a.runAutomatedGenericScrapeDir(ctx, dir, chunk)
			if err != nil || ctx.Err() != nil {
				for _, path := range chunk {
					state.releaseAttempt("catalog-generic|" + path)
				}
			} else if len(counts.FailedPaths) > 0 {
				for _, path := range counts.FailedPaths {
					state.releaseAttempt("catalog-generic|" + path)
				}
			}
			processed += len(chunk)
			state.update(func(report *libraryAutomationReport) {
				report.ScrapeProcessed = processed
				report.ScrapeSkipped = skipped
				report.ScrapeWritten += counts.Written
				report.ScrapeFailed += counts.Failed
			})
			state.touch("scrape", dir)
			if err != nil {
				state.addError(fmt.Errorf("%s: 通用格式刮削失败: %w", filepath.Base(dir), err))
				catalogPaused = recordCatalogPause(err)
				if catalogPaused {
					break
				}
			}
		}
	}
	state.update(func(report *libraryAutomationReport) { report.ScrapeSkipped = skipped })

	artworkProcessed, artworkSkipped, artworkFailed, artworkWritten := 0, 0, 0, 0
	if ctx.Err() == nil {
		artworkDeadline := time.Now().Add(libraryAutomationArtworkSlice)
		artworkSliceExpired := false
		artworkExpired := func() bool {
			if artworkSliceExpired || time.Now().Before(artworkDeadline) {
				return artworkSliceExpired
			}
			artworkSliceExpired = true
			state.update(func(report *libraryAutomationReport) {
				report.Backlog = true
				report.Note = "本轮歌词封面已达到独立安全时间片，下一轮自动继续；标签刮削、去重、升级与补全会继续获得执行时间"
			})
			return true
		}
		jobs := make(chan string)
		workCtx, stopArtwork := context.WithCancel(ctx)
		defer stopArtwork()
		var workers sync.WaitGroup
		var otherProcessed, otherSkipped, otherFailed, otherWritten atomic.Int64
		const artworkTransientTripThreshold = 3
		var consecutiveTransient atomic.Int64
		var stopOnce sync.Once
		var retryAfterNS atomic.Int64
		stopForService := func(err error) {
			delay, transient := artworkRetryDelay(err)
			if !transient {
				return
			}
			if consecutiveTransient.Add(1) < artworkTransientTripThreshold {
				return
			}
			stopOnce.Do(func() {
				retryAfterNS.Store(int64(delay))
				state.update(func(report *libraryAutomationReport) {
					report.deferFor(int(delay/time.Second), fmt.Sprintf("歌词封面服务连续失败 %d 次，已停止本轮后续请求，约 %d 分钟后自动继续", artworkTransientTripThreshold, (int(delay/time.Second)+59)/60))
				})
				state.addError(fmt.Errorf("歌词封面服务暂不可用，已停止本轮后续请求: %w", err))
				stopArtwork()
			})
		}
		for worker := 0; worker < libraryAutomationArtworkWorkers; worker++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				restore := ioprio.LowerBackground()
				defer restore()
				for {
					select {
					case <-workCtx.Done():
						return
					case path, ok := <-jobs:
						if !ok {
							return
						}
						wrote, err := a.writeAutomationArtworkMode(workCtx, path, artworkOverwrite[path])
						if wrote {
							otherWritten.Add(1)
							consecutiveTransient.Store(0)
						} else if err != nil {
							otherFailed.Add(1)
							state.releaseAttempt("artwork-other|" + path)
						} else {
							otherSkipped.Add(1)
							consecutiveTransient.Store(0)
						}
						if err != nil {
							// A service-wide failure must not consume the whole
							// artwork backlog. Record one diagnostic, cancel the
							// feeder and retry after a durable backoff window.
							stopForService(err)
							if retryAfterNS.Load() == 0 {
								state.addError(fmt.Errorf("%s: 歌词封面服务失败: %w", path, err))
							}
						}
						processed := otherProcessed.Add(1)
						if processed%20 == 0 {
							state.update(func(report *libraryAutomationReport) {
								report.ArtworkProcessed = artworkProcessed + int(otherProcessed.Load())
								report.ArtworkSkipped = artworkSkipped + int(otherSkipped.Load())
								report.ArtworkFailed = artworkFailed + int(otherFailed.Load())
								report.ArtworkWritten = artworkWritten + int(otherWritten.Load())
							})
							state.touch("scrape", path)
						}
					}
				}
			}()
		}
	feedArtwork:
		for _, path := range artworkDirect {
			if ctx.Err() != nil || artworkExpired() || retryAfterNS.Load() > 0 {
				break
			}
			if !state.claimAttempt("artwork-other|"+path, time.Now()) {
				otherSkipped.Add(1)
				continue
			}
			invalidated[automationCacheKey(root, path)] = true
			select {
			case jobs <- path:
			case <-workCtx.Done():
				state.releaseAttempt("artwork-other|" + path)
				break feedArtwork
			}
		}
		close(jobs)
		workers.Wait()
		artworkProcessed += int(otherProcessed.Load())
		artworkSkipped += int(otherSkipped.Load())
		artworkFailed += int(otherFailed.Load())
		artworkWritten += int(otherWritten.Load())
		if artworkFailed > 0 {
			state.update(func(report *libraryAutomationReport) {
				report.deferFor(int(libraryAutomationFailureRetry/time.Second), report.Note)
			})
		}
	}
	state.update(func(report *libraryAutomationReport) {
		report.ArtworkProcessed = artworkProcessed
		report.ArtworkSkipped = artworkSkipped
		report.ArtworkFailed = artworkFailed
		report.ArtworkWritten = artworkWritten
	})
	for key := range invalidated {
		delete(nextCache.Files, key)
		delete(pendingUpdates, key)
		delete(pendingGeneration, key)
		pendingDeletes[key] = true
		if path, ok := pathByKey[key]; ok {
			pendingDirDeletes[automationDirStateKey(root, filepath.Dir(path))] = true
		}
	}
	if err := flushScanCache(false); err != nil {
		state.addError(fmt.Errorf("扫描缓存更新失败: %w", err))
	}
}

func (entry cachedLibraryScan) localWorkflowTrack(path string) (localWorkflowTrack, bool) {
	if entry.Codec == "" || entry.Duration <= 0 || entry.Duration >= 86400 || strings.TrimSpace(entry.Artist) == "" || strings.TrimSpace(entry.Album) == "" || strings.TrimSpace(entry.Title) == "" {
		return localWorkflowTrack{}, false
	}
	return localWorkflowTrack{Path: path, Artist: entry.Artist, AlbumArtist: entry.AlbumArtist, Album: entry.Album, Title: entry.Title, Codec: entry.Codec, Duration: entry.Duration}, true
}

func (a *App) runAutomatedScrapeChunk(ctx context.Context, paths []string, withArtwork bool) (automationScrapeCounts, error) {
	counts, err := a.runScrapeBatch(ctx, paths, withArtwork)
	if err == nil || len(paths) <= 1 || !strings.Contains(err.Error(), "BATCH_TOO_LARGE") {
		return counts, err
	}
	middle := len(paths) / 2
	left, leftErr := a.runAutomatedScrapeChunk(ctx, paths[:middle], withArtwork)
	counts.Written += left.Written
	counts.Failed += left.Failed
	counts.LyricsWritten += left.LyricsWritten
	counts.CoverWritten += left.CoverWritten
	counts.FailedPaths = append(counts.FailedPaths, left.FailedPaths...)
	if leftErr != nil {
		return counts, leftErr
	}
	right, rightErr := a.runAutomatedScrapeChunk(ctx, paths[middle:], withArtwork)
	counts.Written += right.Written
	counts.Failed += right.Failed
	counts.LyricsWritten += right.LyricsWritten
	counts.CoverWritten += right.CoverWritten
	counts.FailedPaths = append(counts.FailedPaths, right.FailedPaths...)
	return counts, rightErr
}

func (a *App) runAutomatedGenericScrapeDir(ctx context.Context, dir string, paths []string) (automationScrapeCounts, error) {
	counts := automationScrapeCounts{}
	groups := map[string][]genericAudioInfo{}
	order := []string{}
	for _, path := range paths {
		if ctx.Err() != nil {
			return counts, ctx.Err()
		}
		info, err := probeGenericAudio(ctx, path)
		if err != nil || info.Artist == "" || info.Album == "" || info.Title == "" {
			counts.Failed++
			counts.FailedPaths = append(counts.FailedPaths, path)
			continue
		}
		albumArtist := firstNonEmpty(info.AlbumArtist, info.Artist)
		key := artistnorm.Key(albumArtist) + "\x00" + foldTagText(info.Album)
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], info)
	}
	sort.Strings(order)
	var firstErr error
	for _, key := range order {
		if ctx.Err() != nil {
			return counts, ctx.Err()
		}
		infos := groups[key]
		if len(infos) == 0 {
			continue
		}
		artist := firstNonEmpty(infos[0].AlbumArtist, infos[0].Artist)
		album := infos[0].Album
		tracks := make([]catalogTrackRequest, 0, len(infos))
		for _, info := range infos {
			duration := info.Duration
			tracks = append(tracks, catalogTrackRequest{Title: info.Title, Artists: []string{info.Artist}, Duration: &duration})
		}
		lookup, err := identifyCatalogLookup(ctx, catalogClient, a.engine, catalogIdentifyRequest{
			Artist: artist, Album: album, Tracks: tracks,
		}, catalogBudget, catalogTTL)
		if err != nil {
			counts.Failed += len(infos)
			if delay, backoff := catalogBackoffDelay(err); backoff {
				return counts, &catalogBackoffError{cause: err, delay: delay}
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if lookup.MusicBrainz == nil || !hasConfirmedCatalogResult(lookup) {
			counts.Failed += len(infos)
			if firstErr == nil {
				firstErr = fmt.Errorf("%s — %s：目录没有确认发行版", artist, album)
			}
			continue
		}
		var groupDescriptions map[string][]string
		groupDescriptionsLoaded := false
		for i, info := range infos {
			if i >= len(lookup.Results) || !lookup.Results[i].IdentityConfirmed {
				counts.Failed++
				continue
			}
			track, found := matchCatalogTrackForResult(lookup.MusicBrainz, info.Title, info.Duration, true)
			if !found {
				counts.Failed++
				continue
			}
			desired := desiredTags(lookup.MusicBrainz, track)
			missing := genericMissingFields(info)
			if missing["DESCRIPTION"] || missing["ARTISTDESCRIPTION"] {
				// 同一张专辑只拉取一次专辑/歌手简介，避免逐曲重复请求百科与 AI 翻译。
				if !groupDescriptionsLoaded {
					groupDescriptions = a.scrapeDescriptionTags(ctx, artist, album, lookup.MusicBrainz.ArtistIDs)
					groupDescriptionsLoaded = true
				}
				for key, values := range groupDescriptions {
					if missing[key] {
						desired[key] = values
					}
				}
			}
			updates := map[string][]string{}
			for field, value := range desired {
				if missing[field] {
					updates[field] = value
				}
			}
			updates, _ = a.applyFieldLocks(dir, updates)
			if len(updates) == 0 {
				continue
			}
			written, err := writeGenericTags(ctx, info.Path, updates)
			if err != nil {
				counts.Failed++
				continue
			}
			if len(written) > 0 {
				if err := a.refreshPublishedDigests(info.Path); err != nil {
					counts.Failed++
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
			}
			counts.Written++
		}
	}
	return counts, firstErr
}

type catalogBackoffError struct {
	cause error
	delay time.Duration
}

func (e *catalogBackoffError) Error() string {
	if e == nil || e.cause == nil {
		return "catalog service temporarily unavailable"
	}
	return e.cause.Error()
}

func (e *catalogBackoffError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func catalogBackoffDelay(err error) (time.Duration, bool) {
	var rateErr *musicbrainz.RateLimitError
	if errors.As(err, &rateErr) {
		delay := rateErr.RetryAfter
		if delay < time.Minute {
			delay = time.Minute
		}
		if delay > 30*time.Minute {
			delay = 30 * time.Minute
		}
		return delay, true
	}
	var serverErr *musicbrainz.ServerError
	if errors.As(err, &serverErr) {
		return 15 * time.Minute, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return 2 * time.Minute, true
	}
	return 0, false
}

func wrapCatalogBackoff(err error) error {
	if delay, ok := catalogBackoffDelay(err); ok {
		return &catalogBackoffError{cause: err, delay: delay}
	}
	return err
}

type automationScrapeCounts struct {
	Written       int
	Failed        int
	LyricsWritten int
	CoverWritten  int
	FailedPaths   []string
}

func (a *App) runScrapeBatch(ctx context.Context, paths []string, withArtwork bool) (automationScrapeCounts, error) {
	status, raw, err := a.libraryMaintenancePost(ctx, "/v1/library/scrape", a.scrapeLibrary, map[string]any{
		"paths": paths, "dry_run": false, "with_artwork": withArtwork,
	})
	if err != nil {
		return automationScrapeCounts{}, err
	}
	if status < 200 || status >= 300 {
		var failure struct {
			Code          string `json:"code"`
			RetryAfterSec int    `json:"retry_after_sec"`
		}
		_ = json.Unmarshal(raw, &failure)
		if failure.Code == "CATALOG_TEMPORARILY_UNAVAILABLE" {
			delay := time.Duration(failure.RetryAfterSec) * time.Second
			if delay <= 0 {
				delay = 15 * time.Minute
			}
			return automationScrapeCounts{}, &catalogBackoffError{cause: fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(raw))), delay: delay}
		}
		return automationScrapeCounts{}, fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	var decoded struct {
		Written       int `json:"written"`
		Failed        int `json:"failed"`
		LyricsWritten int `json:"lyrics_written"`
		CoverWritten  int `json:"cover_written"`
		Files         []struct {
			Path   string `json:"path"`
			Status string `json:"status"`
		} `json:"files"`
		Items []struct {
			Path string `json:"path"`
			OK   bool   `json:"ok"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return automationScrapeCounts{}, err
	}
	failedPaths := []string{}
	seenFailed := map[string]bool{}
	addFailed := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" || seenFailed[path] {
			return
		}
		seenFailed[path] = true
		failedPaths = append(failedPaths, path)
	}
	for _, file := range decoded.Files {
		if strings.EqualFold(strings.TrimSpace(file.Status), "failed") {
			addFailed(file.Path)
		}
	}
	for _, item := range decoded.Items {
		if !item.OK {
			addFailed(item.Path)
		}
	}
	if decoded.Failed > 0 && len(failedPaths) == 0 {
		// 若响应未逐条列出失败路径，保守释放整批占位以免失败文件被 24 小时静默跳过。
		for _, path := range paths {
			addFailed(path)
		}
	}
	return automationScrapeCounts{
		Written: decoded.Written, Failed: decoded.Failed,
		LyricsWritten: decoded.LyricsWritten, CoverWritten: decoded.CoverWritten,
		FailedPaths: failedPaths,
	}, nil
}

func maintenanceNeedsCatalogTags(tags *flactags.Tags) bool {
	if tags == nil {
		return false
	}
	if isGarbageTagValue("TITLE", tags.Title) || isGarbageTagValue("ARTIST", tags.Artist) || isGarbageTagValue("ALBUM", tags.Album) {
		return true
	}
	if isGarbageTagValue("ALBUMARTIST", tags.AlbumArtist) || tags.TrackNumber <= 0 || strings.TrimSpace(tags.Date) == "" || strings.TrimSpace(tags.Genre) == "" {
		return true
	}
	return false
}

func maintenanceMissingSidecars(path string) bool {
	return maintenanceMissingSidecarsWithCache(path, nil)
}

func maintenanceMissingSidecarsWithCache(path string, covers *automationCoverCache) bool {
	if !hasLyricsSidecar(path) {
		return true
	}
	cover := strings.TrimSuffix(path, filepath.Ext(path)) + ".jpg"
	if validCoverSidecar(cover) {
		return false
	}
	return !covers.hasValidCover(filepath.Dir(path))
}

func maintenanceMissingArtwork(path string, tags *flactags.Tags) bool {
	return maintenanceMissingArtworkWithCache(path, tags, nil)
}

func maintenanceMissingArtworkWithCache(path string, tags *flactags.Tags, covers *automationCoverCache) bool {
	if tags == nil {
		return false
	}
	// 自动维护只负责补写 sidecar；只要可用 sidecar 已存在就不再反复标为缺失，
	// 与 writeAutomationArtworkMode 的实际写入条件保持一致。
	if !hasLyricsSidecar(path) {
		return true
	}
	sidecar := strings.TrimSuffix(path, filepath.Ext(path)) + ".jpg"
	if validCoverSidecar(sidecar) || covers.hasValidCover(filepath.Dir(path)) {
		return false
	}
	if _, err := os.Stat(sidecar); err == nil {
		return true
	}
	if !tags.HasFrontCover {
		return true
	}
	return false
}

// validCoverBytes fully decodes an image before it is accepted into a user's
// library. Header-only checks miss truncated JPEGs and half-written covers.
func validCoverBytes(raw []byte) bool {
	return imageBytes(raw)
}

func validCoverSidecar(path string) bool {
	raw, err := readSafeSidecarFile(path, maxCoverSidecarReadBytes)
	return err == nil && validCoverBytes(raw)
}

func artworkSidecarInfo(trackPath string) (size, modNS int64, exists bool) {
	info, err := os.Lstat(strings.TrimSuffix(trackPath, filepath.Ext(trackPath)) + ".jpg")
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return 0, 0, false
	}
	return info.Size(), info.ModTime().UnixNano(), true
}

func cachedArtworkFresh(path string, entry cachedLibraryScan, now time.Time) bool {
	if entry.ArtworkCheckedNS <= 0 {
		return false
	}
	age := now.UnixNano() - entry.ArtworkCheckedNS
	if age < 0 || age >= int64(libraryArtworkValidationTTL) {
		return false
	}
	size, modNS, exists := artworkSidecarInfo(path)
	if exists {
		if entry.ArtworkSize != size || entry.ArtworkModNS != modNS {
			return false
		}
	} else if entry.ArtworkSize != 0 || entry.ArtworkModNS != 0 || entry.NeedsArtwork {
		return false
	}
	lyrics, legacy := lyricsSidecarMetadata(path)
	if entry.LyricsSize != lyrics.Size || entry.LyricsModNS != lyrics.ModNS ||
		entry.LegacyLyricsSize != legacy.Size || entry.LegacyLyricsMod != legacy.ModNS {
		return false
	}
	primaryExists := lyrics.Size != 0 || lyrics.ModNS != 0
	legacyExists := legacy.Size != 0 || legacy.ModNS != 0
	if (primaryExists && entry.LyricsSHA256 == "") || (legacyExists && entry.LegacyLyricsSHA == "") {
		return false
	}
	checkedNS := entry.LyricsDigestCheckedNS
	if checkedNS <= 0 {
		checkedNS = entry.ArtworkCheckedNS
	}
	if !lyricsDigestAuditDue(path, checkedNS, now) {
		return true
	}
	lyrics, legacy = lyricsSidecarInfo(path)
	return entry.LyricsSHA256 == lyrics.SHA256 && entry.LegacyLyricsSHA == legacy.SHA256
}

func artworkRefreshDue(entry cachedLibraryScan, now time.Time) bool {
	if entry.ArtworkCheckedNS <= 0 {
		return false
	}
	age := now.UnixNano() - entry.ArtworkCheckedNS
	return age >= 0 && age >= int64(libraryArtworkRefreshTTL)
}

func recordArtworkValidation(entry *cachedLibraryScan, path string, now time.Time) {
	if entry == nil {
		return
	}
	entry.ArtworkSize, entry.ArtworkModNS, _ = artworkSidecarInfo(path)
	lyrics, legacy := lyricsSidecarInfo(path)
	entry.LyricsSize, entry.LyricsModNS, entry.LyricsSHA256 = lyrics.Size, lyrics.ModNS, lyrics.SHA256
	entry.LegacyLyricsSize, entry.LegacyLyricsMod, entry.LegacyLyricsSHA = legacy.Size, legacy.ModNS, legacy.SHA256
	entry.LyricsDigestCheckedNS = now.UnixNano()
	entry.ArtworkCheckedNS = now.UnixNano()
	entry.ArtworkValid = !entry.NeedsArtwork
}

type lyricsSidecarFingerprint struct {
	Size   int64
	ModNS  int64
	SHA256 string
}

// lyricsSidecarInfo fingerprints both supported sidecar spellings. A content
// digest is required because edits such as "clean lyric" -> "masked ****" can
// keep the same byte length and filesystem timestamp granularity. The audio
// cache must notice that change; otherwise a clean scan can hide a later
// masked-lyrics replacement until the weekly refresh.
func lyricsSidecarMetadata(audioPath string) (primary, legacy lyricsSidecarFingerprint) {
	for _, candidate := range []struct {
		path string
		out  *lyricsSidecarFingerprint
	}{
		{lyricsSidecarPath(audioPath), &primary},
		{audioPath + ".lrc", &legacy},
	} {
		info, err := os.Lstat(candidate.path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		candidate.out.Size = info.Size()
		candidate.out.ModNS = info.ModTime().UnixNano()
	}
	return
}

func lyricsSidecarInfo(audioPath string) (primary, legacy lyricsSidecarFingerprint) {
	primary, legacy = lyricsSidecarMetadata(audioPath)
	for _, candidate := range []struct {
		path string
		out  *lyricsSidecarFingerprint
	}{
		{lyricsSidecarPath(audioPath), &primary},
		{audioPath + ".lrc", &legacy},
	} {
		if candidate.out.Size != 0 || candidate.out.ModNS != 0 {
			candidate.out.SHA256, _ = hashFile(candidate.path)
		}
	}
	return
}

func lyricsDigestAuditDue(path string, checkedNS int64, now time.Time) bool {
	if checkedNS <= 0 {
		return true
	}
	age := now.UnixNano() - checkedNS
	if age < 0 || age < int64(lyricsDigestAuditTTL) {
		return false
	}
	slot := (now.UnixNano() / int64(lyricsDigestInterval)) % int64(lyricsDigestSlots)
	return int(slot) == lyricsDigestShard(path)
}

func lyricsDigestShard(path string) int {
	hasher := fnv.New32a()
	_, _ = hasher.Write([]byte(strings.ToLower(filepath.Clean(path))))
	return int(hasher.Sum32() % uint32(lyricsDigestSlots))
}

func automationTrackIdentity(ctx context.Context, root, path string) (artist, album, title string, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", "", err
	}
	if strings.EqualFold(filepath.Ext(path), ".flac") {
		if tags, readErr := readFLACTagsPrefix(path); readErr == nil {
			artist, album, title = strings.TrimSpace(tags.Artist), strings.TrimSpace(tags.Album), strings.TrimSpace(tags.Title)
		}
	}
	if artist == "" || album == "" || title == "" {
		// Artwork lookup is search evidence, not a tag write. Fill missing
		// fields from the managed path before invoking ffprobe: this keeps
		// untagged files recoverable even when ffprobe itself cannot parse a
		// damaged stream.
		if pathArtist, pathAlbum, pathTitle, ok := localWorkflowIdentityFromPathInRoot(root, path); ok {
			if artist == "" {
				artist = pathArtist
			}
			if album == "" {
				album = pathAlbum
			}
			if title == "" {
				title = pathTitle
			}
		}
	}
	if artist == "" || album == "" || title == "" {
		probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		track, probeErr := probeLocalWorkflowTrackForRepair(probeCtx, path)
		cancel()
		if probeErr != nil {
			return "", "", "", probeErr
		}
		artist, album, title = track.Artist, track.Album, track.Title
	}
	return artist, album, title, nil
}

func (a *App) writeAutomationArtwork(ctx context.Context, path string) (bool, error) {
	return a.writeAutomationArtworkMode(ctx, path, false)
}

func (a *App) writeAutomationArtworkMode(ctx context.Context, path string, overwrite bool) (bool, error) {
	artist, album, title, err := automationTrackIdentity(ctx, a.libraryDir(), path)
	if err != nil {
		return false, err
	}
	guard := a.guardFor(filepath.Dir(path))
	lyricsLocked := false
	for _, field := range guard.Fields {
		if strings.EqualFold(strings.TrimSpace(field), "lyrics") {
			lyricsLocked = true
			break
		}
	}
	durationMS := int64(0)
	if tags, readErr := readFLACTagsPrefix(path); readErr == nil && tags != nil {
		if seconds, ok := flacDuration(tags.StreamInfo); ok {
			durationMS = int64(seconds * 1000)
		}
	}
	request, cancel := context.WithTimeout(ctx, 20*time.Second)
	lyrics, cover, fetchErr := a.fetchArtworkContextWithDuration(request, "", "", artist, album, title, durationMS)
	cancel()
	if fetchErr != nil {
		return false, fetchErr
	}
	if lyricsLocked {
		lyrics = ""
	}
	// 自动维护只补缺或修复损坏的歌词封面；周期刷新不能覆盖用户已有的可用文件。
	// overwrite 仍保留在签名中以兼容调用方，但自动路径不再无条件替换有效内容。
	_ = overwrite
	settings, settingsErr := a.loadLyricsSettings()
	if settingsErr != nil {
		settings = defaultLyricsSettings()
	}
	mode := coverWriteMode("", settings)
	dir := filepath.Dir(path)
	isFLAC := strings.EqualFold(filepath.Ext(path), ".flac")
	coverPath := strings.TrimSuffix(path, filepath.Ext(path)) + ".jpg"
	coverValid := validCoverBytes(cover)
	if !lyricsLocked && !lyricsTextUsable(lyrics) && !hasLyricsSidecar(path) && isFLAC {
		// 歌词服务没返回内容但文件内嵌歌词可用时，直接用内嵌歌词补 sidecar，
		// 避免每次自动维护都重新联网请求同样的空结果。
		if tags, readErr := flactags.ReadMetadata(path); readErr == nil && tags != nil {
			lyrics = firstUsableLyrics(tags.Raw["LYRICS"])
		}
	}
	wantLyrics := !lyricsLocked && lyricsTextUsable(lyrics) && !hasLyricsSidecar(path)
	wantCoverSidecar := false
	if coverValid && !folderHasValidCover(dir) && (mode == "sidecar" || !isFLAC) {
		// sidecar 模式写同名 jpg；非 FLAC 在 embedded 模式下无法内嵌，回退为 sidecar。
		wantCoverSidecar = !validCoverSidecar(coverPath)
	}
	// 只有音频确实需要内嵌封面（缺封面/封面损坏且不是硬链接）时才准备整文件备份；
	// 已内嵌有效封面、仅补 .lrc 时不能读写整个 FLAC。
	wantEmbed := coverValid && isFLAC && checkNotHardlinked(path) == nil && !flacHasValidFrontCover(path)
	pendingCoverRemoval := false
	if coverValid && mode == "embedded" && isFLAC {
		if info, statErr := os.Stat(coverPath); statErr == nil && info.Mode().IsRegular() {
			// 只有确认已存在有效内嵌封面或本次嵌入成功后才能删除 sidecar，
			// 硬链接/元数据不可读导致内嵌被跳过时保留唯一可用的 jpg。
			pendingCoverRemoval = true
		}
	}
	if !wantLyrics && !wantCoverSidecar && !wantEmbed && !pendingCoverRemoval {
		return false, nil
	}

	sidecarPaths := []string{}
	if wantLyrics {
		sidecarPaths = append(sidecarPaths, lyricsSidecarPath(path), path+".lrc")
	}
	if wantCoverSidecar || pendingCoverRemoval {
		sidecarPaths = append(sidecarPaths, coverPath)
	}
	sidecars, snapshotErr := snapshotFiles(sidecarPaths...)
	if snapshotErr != nil {
		return false, snapshotErr
	}
	discardSnapshots := func() { _ = commitFileSnapshots(sidecars) }
	backup := ""
	if wantEmbed {
		backup, err = backupFile(path)
		if err != nil {
			discardSnapshots()
			return false, err
		}
	}
	audioChanged := false
	rollback := func(cause error) (bool, error) {
		result := cause
		if audioChanged && backup != "" {
			restored, restoreErr := restoreBackupOnFailure(path, backup, cause)
			if restored {
				backup = ""
			} else if restoreErr != nil {
				result = restoreErr
			}
		} else if backup != "" {
			_ = os.Remove(backup)
			backup = ""
		}
		if sidecarErr := restoreFileSnapshots(sidecars); sidecarErr != nil {
			result = errors.Join(result, sidecarErr)
		}
		return false, result
	}

	wroteLyrics, wroteCoverSidecar, wroteCoverRemoved, embeddedCover := false, false, false, false
	if wantLyrics {
		if err := writeLyricsSidecar(path, lyrics); err != nil {
			return rollback(err)
		}
		wroteLyrics = true
	}
	if wantCoverSidecar {
		if err := writeAutomationSidecar(coverPath, cover); err != nil {
			return rollback(err)
		}
		wroteCoverSidecar = true
	}
	if wantEmbed {
		changed, embedErr := automationEmbedCover(path, cover)
		if embedErr != nil {
			return rollback(embedErr)
		}
		embeddedCover = changed
		audioChanged = changed
	}
	if pendingCoverRemoval && (embeddedCover || flacHasValidFrontCover(path)) {
		if err := os.Remove(coverPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return rollback(err)
		}
		wroteCoverRemoved = true
	}
	wrote := wroteLyrics || wroteCoverSidecar || wroteCoverRemoved || embeddedCover
	if wrote {
		if err := a.refreshPublishedDigests(path); err != nil {
			return rollback(err)
		}
	}
	if backup != "" {
		_ = os.Remove(backup)
	}
	discardSnapshots()
	return wrote, nil
}

// flacHasValidFrontCover 确认磁盘上的 FLAC 当前确实带有可解码的前封面。
// 只读 metadata block，不把整首音频载入内存。
func flacHasValidFrontCover(path string) bool {
	picture, err := flactags.ReadFrontCover(path)
	return err == nil && validCoverBytes(picture)
}

// automationEmbedCover 允许回归测试注入内嵌失败；生产使用真实 FLAC 原子嵌入。
var automationEmbedCover = embedAutomationFLACCoverBytes

// embedAutomationFLACCoverBytes 仅将缺封面/坏封面的 FLAC 嵌入前封面并原子替换，
// 不单独刷新发布摘要；由调用方在外层事务里统一刷新与回滚。
func embedAutomationFLACCoverBytes(path string, cover []byte) (bool, error) {
	if !validCoverBytes(cover) || !strings.EqualFold(filepath.Ext(path), ".flac") {
		return false, nil
	}
	if err := checkNotHardlinked(path); err != nil {
		return false, nil
	}
	tags, err := flactags.ReadMetadata(path)
	if err != nil || tags == nil {
		return false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	// 只补缺或修复无法解码的坏封面；已有可用封面不因周期刷新被替换。
	if existing := flactags.FrontCover(raw); validCoverBytes(existing) {
		return false, nil
	}
	embedded, err := flactags.EmbedFrontCover(raw, cover)
	if err != nil {
		return false, err
	}
	if !bytes.Equal(flactags.FrontCover(embedded), cover) {
		return false, errors.New("front cover readback mismatch")
	}
	if err := replaceFileAtomically(path, embedded, 0); err != nil {
		return false, err
	}
	return true, nil
}

func (a *App) embedAutomationFLACCover(path string, cover []byte, overwrite bool) (bool, error) {
	changed, err := embedAutomationFLACCoverBytes(path, cover)
	if err != nil || !changed {
		return changed, err
	}
	if err := a.refreshPublishedDigests(path); err != nil {
		return true, err
	}
	return true, nil
}

func artworkRetryDelay(err error) (time.Duration, bool) {
	var statusErr *artworkHTTPError
	if errors.As(err, &statusErr) {
		switch {
		case statusErr.StatusCode == http.StatusTooManyRequests:
			return 10 * time.Minute, true
		case statusErr.StatusCode >= 500 && statusErr.StatusCode <= 599:
			return 15 * time.Minute, true
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return 2 * time.Minute, true
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return 2 * time.Minute, true
	}
	return 0, false
}
func writeAutomationSidecar(path string, body []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".musicops-artwork-*.tmp")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if _, err = temp.Write(body); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	return renameFileWithRetry(name, path)
}

func mergeDuplicateFingerprintCache(cache *libraryAutomationScanDocument, updates map[string]cachedDuplicateFingerprint) {
	if cache == nil || len(updates) == 0 {
		return
	}
	if cache.Files == nil {
		cache.Files = make(map[string]cachedLibraryScan, len(updates))
	}
	for key, fingerprint := range updates {
		if fingerprint.FileSize <= 0 {
			continue
		}
		entry := cache.Files[key]
		wasMetadataComplete := entry.Size != 0 && !entry.DuplicateOnly
		entry.Size = fingerprint.FileSize
		entry.ModNS = fingerprint.FileModNS
		entry.DuplicateOnly = !wasMetadataComplete
		copied := fingerprint
		entry.Duplicate = &copied
		cache.Files[key] = entry
	}
}
func (a *App) runAutomatedDeduplication(ctx context.Context) bool {
	state := a.libraryAutomation
	state.touch("dedupe", "正在扫描重复项")
	root := a.libraryDir()
	groups, truncated, err := func() ([]duplicateGroup, bool, error) {
		// 仅在扫描和保存指纹缓存期间持有 duplicateScanMu；合并阶段调用
		// duplicateMerge 会获取 duplicateMu，提前释放可避免与手动合并形成 ABBA 死锁。
		a.duplicateScanMu.Lock()
		defer a.duplicateScanMu.Unlock()
		cache := a.loadLibraryDuplicateCache(root)
		checkpoint := func(updates map[string]cachedDuplicateFingerprint) {
			mergeDuplicateFingerprintCache(&cache, updates)
			if err := a.saveLibraryDuplicateCache(cache); err != nil {
				state.addError(fmt.Errorf("重复扫描缓存检查点保存失败: %w", err))
			}
		}
		scanCtx, cancel := context.WithTimeout(ctx, libraryAutomationDedupeSlice)
		defer cancel()
		groups, _, truncated, updates, err := a.scanDuplicatesWithOptions(scanCtx, 0, root, cache.Files, func(checked, total int, current string) {
			state.update(func(report *libraryAutomationReport) {
				report.DuplicateCandidates = total
				report.DuplicateChecked = checked
			})
			label := current
			if parts := strings.Split(current, "\x00"); len(parts) >= 2 {
				label = parts[0] + " - " + parts[1]
			}
			state.touch("dedupe", fmt.Sprintf("正在比对重复项 %d/%d · %s", checked, total, label))
		}, checkpoint)
		mergeDuplicateFingerprintCache(&cache, updates)
		if err := a.saveLibraryDuplicateCache(cache); err != nil {
			state.addError(fmt.Errorf("重复扫描缓存保存失败: %w", err))
		}
		return groups, truncated, err
	}()
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			state.touch("dedupe", "本轮去重已按请求停止，下一轮从持久缓存继续")
			return true
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			state.touch("dedupe", "本轮去重指纹已达到独立安全时间片，下一轮从持久缓存继续")
			return true
		}
		state.addError(fmt.Errorf("重复扫描失败: %w", err))
		return true
	}
	candidates := make([]duplicateGroup, 0, len(groups))
	for i := range groups {
		if groups[i].State == "ready" && !a.groupSuppressed(&groups[i]) {
			candidates = append(candidates, groups[i])
		}
	}
	state.update(func(report *libraryAutomationReport) {
		report.DuplicateGroups = len(candidates)
		report.DuplicateChecked = report.DuplicateCandidates
	})
	merged := 0
	for i := range candidates {
		if ctx.Err() != nil || merged >= libraryAutomationMaxMerges {
			break
		}
		group := candidates[i]
		state.touch("dedupe", group.Album)
		mergeCtx := context.WithValue(ctx, automationDuplicateGroupKey{}, &group)
		status, raw, mergeErr := a.libraryMaintenancePost(mergeCtx, "/v1/library/duplicates/merge", a.duplicateMerge, map[string]any{"group_id": group.GroupID})
		if mergeErr == nil && status >= 200 && status < 300 {
			merged++
			state.update(func(report *libraryAutomationReport) { report.Deduplicated++ })
			continue
		}
		var failure struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &failure)
		state.addError(fmt.Errorf("自动去重 %s 跳过: %v %s", group.GroupID, mergeErr, strings.TrimSpace(string(raw))))
		if failure.Code == "MERGE_QBITTORRENT_UNAVAILABLE" {
			// The client state is unknown. Do not try every candidate while the
			// seeding guard cannot answer; expose one persistent blocker instead
			// of letting later scrape errors bury the cause.
			state.update(func(report *libraryAutomationReport) {
				report.BlockedBy = "qBittorrent"
				report.BlockedReason = strings.TrimSpace(failure.Error)
				if report.BlockedReason == "" {
					report.BlockedReason = "qBittorrent 不可达，无法确认种子文件是否仍在做种"
				}
				report.deferFor(int(libraryAutomationFailureRetry/time.Second), report.BlockedReason)
			})
			return true
		}
	}
	return ctx.Err() == nil && (truncated || len(candidates) > merged)
}

// queueIncompleteAlbumExpansion is the immediate follow-up for a publish that
// verified some tracks but was told the source release still has missing
// tracks. It is synchronous so the publish evidence can record whether the
// follow-up was started; the actual expansion workflow runs normally.
func (a *App) queueIncompleteAlbumExpansion(ctx context.Context, byDir map[string][]string) int {
	if a == nil || len(byDir) == 0 {
		return 0
	}
	if hook := a.missingAlbumFollowup; hook != nil {
		return hook(ctx, byDir)
	}
	return a.enqueueIncompleteAlbumExpansion(ctx, byDir)
}

func incompleteAlbumOnlySettings(settings libraryAutomationSettings) libraryAutomationSettings {
	settings.Enabled = true
	settings.Scrape = false
	settings.Dedupe = false
	settings.Upgrade = false
	settings.Expand = true
	return settings
}

func (a *App) startIncompleteAlbumAutomationFollowup() bool {
	settings, err := a.loadLibraryAutomationSettings()
	if err != nil {
		if a.libraryAutomation != nil {
			a.libraryAutomation.addError(fmt.Errorf("读取部分专辑补全设置失败: %w", err))
			a.libraryAutomation.update(func(report *libraryAutomationReport) { report.Backlog = true })
		}
		return false
	}
	settings = incompleteAlbumOnlySettings(settings)
	if a.startLibraryAutomationRunWithSettings("partial-album-followup", settings) {
		return true
	}
	if a.libraryAutomation != nil {
		a.libraryAutomation.update(func(report *libraryAutomationReport) { report.Backlog = true })
	}
	return false
}
func (a *App) enqueueIncompleteAlbumExpansion(ctx context.Context, byDir map[string][]string) int {
	state := a.libraryAutomation
	root := canonicalPath(a.libraryDir())
	cache := a.loadLibraryAutomationScanCache(root)
	dirs := make([]string, 0, len(byDir))
	for dir, paths := range byDir {
		if dir != "" && len(paths) > 0 && insideDir(root, dir) {
			dirs = append(dirs, dir)
		}
	}
	sort.Strings(dirs)
	jobs := 0
	for _, dir := range dirs {
		if ctx.Err() != nil || jobs >= libraryAutomationMaxJobs {
			break
		}
		paths := append([]string(nil), byDir[dir]...)
		sort.Strings(paths)
		seen := map[string]bool{}
		tracks := make([]localWorkflowTrack, 0, len(paths))
		for _, path := range paths {
			key := automationCacheKey(root, path)
			if seen[key] || !insideDir(root, path) {
				continue
			}
			seen[key] = true
			if entry, ok := cache.Files[key]; ok {
				if track, valid := entry.localWorkflowTrack(path); valid {
					tracks = append(tracks, track)
					continue
				}
			}
			track, err := probeLocalWorkflowTrackForRepair(ctx, path)
			if err != nil {
				if state != nil {
					state.addError(fmt.Errorf("部分入库后整专补全读取曲目失败 %s: %w", filepath.Base(path), err))
				}
				continue
			}
			tracks = append(tracks, track)
		}
		if len(tracks) == 0 {
			if state != nil {
				state.update(func(report *libraryAutomationReport) { report.Backlog = true })
			}
			continue
		}
		if state != nil {
			state.touch("partial_album_followup", dir)
		}
		for _, albumTracks := range groupWorkflowTracksByAlbum(tracks) {
			if ctx.Err() != nil || jobs >= libraryAutomationMaxJobs {
				break
			}
			if a.enqueueMaintenanceWorkflow(ctx, "expand", albumTracks, dir) {
				jobs++
				if state != nil {
					state.update(func(report *libraryAutomationReport) { report.ExpandJobs++ })
				}
			}
		}
	}
	if jobs >= libraryAutomationMaxJobs && state != nil {
		state.update(func(report *libraryAutomationReport) { report.Backlog = true })
	}
	return jobs
}
func (a *App) enqueueLibraryMaintenanceWorkflows(ctx context.Context, byDir map[string][]string, settings libraryAutomationSettings) {
	state := a.libraryAutomation
	root := a.libraryDir()
	cache := a.loadLibraryAutomationScanCache(root)
	audit := a.loadLibraryAlbumAudit(root)
	auditDirty := false
	albumChecks := 0
	catalogPaused := false
	nowNS := a.now().UnixNano()
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	upgradeLimit := 0
	expandLimit := 0
	if settings.Upgrade && settings.Expand {
		upgradeLimit = libraryAutomationMaxJobs / 2
		expandLimit = libraryAutomationMaxJobs - upgradeLimit
	} else if settings.Upgrade {
		upgradeLimit = libraryAutomationMaxJobs
	} else if settings.Expand {
		expandLimit = libraryAutomationMaxJobs
	}
	upgradeJobs := 0
	expandJobs := 0
	for _, dir := range dirs {
		if ctx.Err() != nil || (upgradeJobs >= upgradeLimit && expandJobs >= expandLimit) {
			break
		}
		state.touch("library_workflows", dir)
		files := byDir[dir]
		tracks := make([]localWorkflowTrack, 0, len(files))
		for _, path := range files {
			if entry, ok := cache.Files[automationCacheKey(root, path)]; ok {
				if track, valid := entry.localWorkflowTrack(path); valid {
					tracks = append(tracks, track)
					continue
				}
			}
			track, err := probeLocalWorkflowTrackForRepair(ctx, path)
			if err == nil {
				tracks = append(tracks, track)
			}
		}
		if len(tracks) == 0 {
			continue
		}
		if settings.Upgrade && upgradeJobs < upgradeLimit {
			lossy := make([]localWorkflowTrack, 0)
			hiResUpgrade := settings.upgradeHiResEnabled()
			for _, track := range tracks {
				if localTrackUpgradeEligible(track, hiResUpgrade) {
					lossy = append(lossy, track)
				}
			}
			for _, track := range lossy {
				if upgradeJobs >= upgradeLimit {
					break
				}
				// Each maintenance workflow carries one track so the single-track
				// streaming plan cannot silently leave the other 31 tracks behind.
				if a.enqueueMaintenanceWorkflow(ctx, "upgrade", []localWorkflowTrack{track}, dir) {
					upgradeJobs++
					state.update(func(report *libraryAutomationReport) { report.UpgradeJobs++ })
				}
			}
		}
		if settings.Expand && expandJobs < expandLimit {
			for _, albumTracks := range groupWorkflowTracksByAlbum(tracks) {
				if ctx.Err() != nil || expandJobs >= expandLimit {
					break
				}
				auditKey := albumAuditIdentity(dir, albumTracks)
				signature := albumWorkflowSignature(albumTracks)
				record, known := audit.Albums[auditKey]
				age := nowNS - record.CheckedNS
				fresh := known && record.Signature == signature && record.CheckedNS > 0 && age >= 0 && age < int64(libraryAlbumAuditTTL)
				expand := false
				if fresh {
					expand = record.Expandable && record.ExpectedTracks > len(albumTracks)
				} else {
					if catalogPaused || albumChecks >= libraryAutomationAlbumChecks {
						state.update(func(report *libraryAutomationReport) { report.Backlog = true })
						continue
					}
					var checkErr error
					var expected int
					expand, expected, checkErr = a.albumExpansionState(ctx, catalogClient, albumTracks)
					if checkErr != nil {
						state.addError(fmt.Errorf("%s / %s: 整专补全核查失败: %w", filepath.Base(dir), albumTracks[0].Album, checkErr))
						state.update(func(report *libraryAutomationReport) {
							report.Backlog = true
							if delay, backoff := catalogBackoffDelay(checkErr); backoff {
								report.deferFor(int(delay/time.Second), fmt.Sprintf("目录服务暂不可用，%d 分钟后继续核查整专", (int(delay/time.Second)+59)/60))
							}
						})
						if delay, backoff := catalogBackoffDelay(checkErr); backoff && delay >= time.Minute {
							catalogPaused = true
						}
						continue
					}
					albumChecks++
					audit.Albums[auditKey] = libraryAlbumAuditRecord{
						ExpectedTracks: expected, LocalFiles: len(albumTracks), Expandable: expand,
						Signature: signature, CheckedNS: nowNS,
					}
					auditDirty = true
				}
				if expand && a.enqueueMaintenanceWorkflow(ctx, "expand", albumTracks, dir) {
					expandJobs++
					state.update(func(report *libraryAutomationReport) { report.ExpandJobs++ })
				}
			}
		}
	}
	if (settings.Upgrade && upgradeJobs >= upgradeLimit) || (settings.Expand && expandJobs >= expandLimit) {
		state.update(func(report *libraryAutomationReport) { report.Backlog = true })
	}
	if auditDirty {
		if err := a.saveLibraryAlbumAudit(audit); err != nil {
			state.addError(fmt.Errorf("专辑核查缓存保存失败: %w", err))
			state.update(func(report *libraryAutomationReport) { report.Backlog = true })
		}
	}
}

// groupWorkflowTracksByAlbum keeps mixed-album directories valid for the
// expansion endpoint. Album artist is retained as the grouping identity while
// every track keeps its own artist credit.
func groupWorkflowTracksByAlbum(tracks []localWorkflowTrack) [][]localWorkflowTrack {
	groups := map[string][]localWorkflowTrack{}
	for _, track := range tracks {
		key := normalizeKey(track.Album)
		groups[key] = append(groups[key], track)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([][]localWorkflowTrack, 0, len(keys))
	for _, key := range keys {
		group := groups[key]
		sort.SliceStable(group, func(i, j int) bool { return group[i].Path < group[j].Path })
		out = append(out, group)
	}
	return out
}

func albumAuditIdentity(dir string, tracks []localWorkflowTrack) string {
	if len(tracks) == 0 {
		return ""
	}
	albumArtist := localWorkflowAlbumArtist(tracks)
	return filepath.Clean(dir) + "\x00" + normalizeKey(tracks[0].Album) + "\x00" + artistnorm.Key(albumArtist)
}

func albumWorkflowSignature(tracks []localWorkflowTrack) string {
	parts := make([]string, 0, len(tracks))
	for _, track := range tracks {
		parts = append(parts, filepath.Clean(track.Path)+"\x00"+track.Artist+"\x00"+track.AlbumArtist+"\x00"+track.Album+"\x00"+track.Title)
	}
	sort.Strings(parts)
	return libraryFileID(strings.Join(parts, "\x01"))
}

// localAlbumNeedsCatalogCheck bounds catalogue lookups to small albums and
// folders whose numbered filenames already prove a gap. Full 10-track folders
// are not queried again on every maintenance pass.
func localAlbumNeedsCatalogCheck(tracks []localWorkflowTrack) bool {
	if len(tracks) == 0 {
		return false
	}
	if len(tracks) <= 3 {
		return true
	}
	seen := map[int]bool{}
	maxTrack := 0
	for _, track := range tracks {
		number := trackNumberFromName(filepath.Base(track.Path))
		if number > 0 {
			seen[number] = true
			if number > maxTrack {
				maxTrack = number
			}
		}
	}
	return maxTrack > len(seen)
}

// albumNeedsExpansion consults the catalogue before creating an expansion
// workflow. A one-file directory is often a legitimate single, and an
// unconfirmed release can still be a different edition; neither proves that
// tracks are missing. Only a confirmed local track on a release with at least
// two catalogue tracks is safe enough to expand automatically.
func (a *App) albumNeedsExpansion(ctx context.Context, client *musicbrainz.Client, tracks []localWorkflowTrack) (bool, error) {
	expand, _, err := a.albumExpansionState(ctx, client, tracks)
	return expand, err
}

func trimCatalogField(value string, maxBytes int) string {
	value = strings.TrimSpace(value)
	if len(value) <= maxBytes {
		return value
	}
	for len(value) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(value)
		if size <= 0 {
			return value[:maxBytes]
		}
		value = value[:len(value)-size]
	}
	return strings.TrimSpace(value)
}

func (a *App) albumExpansionState(ctx context.Context, client *musicbrainz.Client, tracks []localWorkflowTrack) (bool, int, error) {
	if len(tracks) == 0 || len(tracks) > catalogMaxTracks {
		return false, 0, nil
	}
	artist := trimCatalogField(localWorkflowAlbumArtist(tracks), 500)
	album := trimCatalogField(tracks[0].Album, 500)
	if artist == "" || album == "" {
		return false, 0, nil
	}
	requestTracks := make([]catalogTrackRequest, 0, len(tracks))
	for _, track := range tracks {
		title := trimCatalogField(track.Title, 500)
		if title == "" {
			base := filepath.Base(track.Path)
			title = trimCatalogField(strings.TrimSuffix(base, filepath.Ext(base)), 500)
		}
		if title == "" {
			// 缺少曲名无法核验完整曲目表，安全跳过扩专而非报错
			return false, 0, nil
		}
		duration := track.Duration
		requestTrack := catalogTrackRequest{Title: title, Artists: []string{trimCatalogField(track.Artist, 200)}}
		if duration > 0 && duration <= 24*3600 {
			requestTrack.Duration = &duration
		}
		requestTracks = append(requestTracks, requestTrack)
	}
	lookup, err := identifyCatalogLookup(ctx, client, a.engine, catalogIdentifyRequest{
		Artist: artist,
		Album:  album,
		Tracks: requestTracks,
	}, catalogBudget, catalogTTL)
	if err != nil {
		return false, 0, err
	}
	view := lookup.MusicBrainz
	if view == nil {
		return false, 0, nil
	}
	if view.TrackCount <= len(tracks) {
		return false, view.TrackCount, nil
	}
	if len(lookup.Results) != len(tracks) {
		return false, view.TrackCount, nil
	}
	for _, result := range lookup.Results {
		if !result.IdentityConfirmed {
			return false, view.TrackCount, nil
		}
	}
	return true, view.TrackCount, nil
}

func localWorkflowAlbumArtist(tracks []localWorkflowTrack) string {
	for _, track := range tracks {
		if artist := strings.TrimSpace(track.AlbumArtist); artist != "" {
			return artist
		}
	}
	if len(tracks) == 0 {
		return ""
	}
	if artist, _, _, ok := localWorkflowIdentityFromPath(tracks[0].Path); ok {
		if artist = strings.TrimSpace(artist); artist != "" {
			return artist
		}
	}
	return strings.TrimSpace(tracks[0].Artist)
}

func (a *App) enqueueMaintenanceWorkflow(ctx context.Context, scene string, tracks []localWorkflowTrack, dir string) bool {
	return a.enqueueMaintenanceWorkflowKey(ctx, scene, tracks, dir, "")
}

func (a *App) enqueueMaintenanceWorkflowKey(ctx context.Context, scene string, tracks []localWorkflowTrack, dir, keyPrefix string) bool {
	if len(tracks) == 0 {
		return false
	}
	if scene == "upgrade" {
		// A damaged FLAC may still have a recoverable codec marker in its
		// filename, but without artist, album and title there is no safe query.
		// The scan error remains visible as a real corruption diagnosis; do not
		// turn it into a new HTTP 422 failure on every maintenance pass.
		for _, track := range tracks {
			if strings.TrimSpace(track.Artist) == "" || strings.TrimSpace(track.Album) == "" || strings.TrimSpace(track.Title) == "" {
				return false
			}
		}
	}
	paths := make([]string, 0, len(tracks))
	scannedCodec := make(map[string]string, len(tracks))
	for _, track := range tracks {
		resolved, err := resolveInDir(a.libraryDir(), track.Path)
		if err != nil {
			// The scan cache can briefly outlive a file that dedupe, an
			// external move or a repair already replaced. A stale row is not
			// an upgrade failure; the next scan rebuilds its own identity.
			return false
		}
		info, err := os.Stat(resolved)
		if err != nil || info.IsDir() {
			return false
		}
		paths = append(paths, resolved)
		scannedCodec[resolved] = track.Codec
	}
	sort.Strings(paths)
	if scene == "upgrade" {
		// The cache may contain a complete tag snapshot for a file that was
		// replaced or corrupted afterwards. Validate the exact paths before
		// crossing the workflow API so a stale row cannot become a recurring
		// HTTP 422 LOCAL_IDENTITY_UNAVAILABLE failure every maintenance pass.
		// A scanned lossy row whose file is already lossless proves an earlier
		// upgrade completed; do not enqueue a duplicate upgrade task.
		allStaleUpgraded := true
		for _, path := range paths {
			current, probeErr := probeLocalWorkflowTrackForRepair(ctx, path)
			if probeErr != nil {
				return false
			}
			if !isLossyUpgradeSource(scannedCodec[path]) || isLossyUpgradeSource(current.Codec) {
				allStaleUpgraded = false
			}
		}
		if allStaleUpgraded {
			return false
		}
	}
	key := scene + "|" + filepath.Clean(dir) + "|" + strings.Join(paths, "|")
	if keyPrefix != "" {
		key = keyPrefix + "|" + key
	} else if scene == "upgrade" {
		// The corrupt-file pass uses a separately versioned key. Do not create a
		// second ordinary upgrade job for the same path in the same maintenance
		// run; the versioned repair job owns future retry cooldown.
		if _, existing, lookupErr := a.automationWorkflowID(scene, corruptRepairKeyPrefix+"|"+key); lookupErr == nil && existing != nil {
			return false
		}
	}
	status, raw, err := a.libraryMaintenancePost(ctx, "/v1/library/workflow", a.libraryWorkflow, map[string]any{
		"scene": scene, "label": tracks[0].Artist + " — " + tracks[0].Album, "paths": paths, "confirmed": true, "key": key,
	})
	if err != nil {
		a.libraryAutomation.addError(fmt.Errorf("自动%s任务创建失败: %w", scene, err))
		return false
	}
	if status < 200 || status >= 300 {
		var failure struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &failure)
		if status == http.StatusBadRequest && failure.Code == "INVALID_REQUEST" {
			// Recheck the exact sources that were just submitted. If one moved
			// after the preflight stat, the scan cache is stale rather than the
			// maintenance run having failed.
			stale := false
			for _, path := range paths {
				resolved, resolveErr := resolveInDir(a.libraryDir(), path)
				if resolveErr != nil {
					stale = true
					break
				}
				info, statErr := os.Stat(resolved)
				if statErr != nil || info.IsDir() {
					stale = true
					break
				}
			}
			if stale {
				return false
			}
		}
		if scene == "upgrade" && failure.Code == "QUALITY_NOT_PROVEN" && len(tracks) == 1 {
			// The scan snapshot can become stale while an earlier transcode
			// replaces a lossy source with lossless audio. Re-probe the current
			// bytes and treat that as a completed/no-op upgrade rather than a
			// repeated user-visible maintenance failure.
			if current, probeErr := probeLocalWorkflowTrackForRepair(ctx, paths[0]); probeErr == nil && !isLossyUpgradeSource(current.Codec) {
				return false
			}
		}
		a.libraryAutomation.addError(fmt.Errorf("自动%s任务创建失败: HTTP %d %s", scene, status, strings.TrimSpace(string(raw))))
		return false
	}
	var decoded struct {
		Started bool `json:"started"`
	}
	_ = json.Unmarshal(raw, &decoded)
	return decoded.Started
}

func (a *App) libraryMaintenancePost(ctx context.Context, path string, handler http.HandlerFunc, body any) (int, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	requestCtx := context.WithValue(ctx, automationWorkflowPriorityKey{}, automationWorkflowPriority)
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw)).WithContext(requestCtx)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder.Code, recorder.Body.Bytes(), nil
}

func (a *App) libraryAutomationHandler(w http.ResponseWriter, r *http.Request) {
	settings, err := a.loadLibraryAutomationSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	running, report := a.libraryAutomation.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": settings, "running": running, "report": report})
}

func (a *App) saveLibraryAutomationHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled       *bool `json:"enabled"`
		Scrape        *bool `json:"scrape"`
		Dedupe        *bool `json:"dedupe"`
		Upgrade       *bool `json:"upgrade"`
		UpgradeHiRes  *bool `json:"upgrade_hires"`
		Expand        *bool `json:"expand"`
		IntervalHours *int  `json:"interval_hours"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	settings, err := a.updateLibraryAutomationSettings(func(cur *libraryAutomationSettings) error {
		if body.Enabled != nil {
			cur.Enabled = *body.Enabled
		}
		if body.Scrape != nil {
			cur.Scrape = *body.Scrape
		}
		if body.Dedupe != nil {
			cur.Dedupe = *body.Dedupe
		}
		if body.Upgrade != nil {
			cur.Upgrade = *body.Upgrade
		}
		if body.UpgradeHiRes != nil {
			v := *body.UpgradeHiRes
			cur.UpgradeHiRes = &v
		}
		if body.Expand != nil {
			cur.Expand = *body.Expand
		}
		if body.IntervalHours != nil {
			cur.IntervalHours = *body.IntervalHours
		}
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": settings})
}

func (a *App) runLibraryAutomationHandler(w http.ResponseWriter, r *http.Request) {
	if !a.startLibraryAutomationRun("manual") {
		running, report := a.libraryAutomation.snapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": false, "running": running, "report": report})
		return
	}
	running, report := a.libraryAutomation.snapshot()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": true, "running": running, "report": report})
}

func (a *App) runLibraryScrapeHandler(w http.ResponseWriter, r *http.Request) {
	if !a.startLibraryScrapeRun("whole-library-scrape") {
		running, report := a.libraryAutomation.snapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": false, "running": running, "report": report})
		return
	}
	running, report := a.libraryAutomation.snapshot()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": true, "running": running, "report": report})
}

func (a *App) runLibraryExpansionHandler(w http.ResponseWriter, r *http.Request) {
	if !a.startLibraryExpansionRun("whole-library-expand") {
		running, report := a.libraryAutomation.snapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": false, "running": running, "report": report})
		return
	}
	running, report := a.libraryAutomation.snapshot()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": true, "running": running, "report": report})
}
func (a *App) runLibraryUpgradeHandler(w http.ResponseWriter, r *http.Request) {
	if !a.startLibraryUpgradeRun("whole-library-upgrade") {
		running, report := a.libraryAutomation.snapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": false, "running": running, "report": report})
		return
	}
	running, report := a.libraryAutomation.snapshot()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": true, "running": running, "report": report})
}

func (a *App) stopLibraryAutomationHandler(w http.ResponseWriter, r *http.Request) {
	a.libraryAutomation.stop()
	a.cancelDuplicateScan()
	running, report := a.libraryAutomation.snapshot()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "running": running, "stopping": running, "report": report})
}
