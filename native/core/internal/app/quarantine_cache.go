package app

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/wavflac"
)

const quarantinePruneMinimumAge = time.Hour

// quarantinePlaylistScanBudget bounds the optional playlist-reference read so
// an oversized legacy staging tree cannot block the cache phase.
const quarantinePlaylistScanBudget = 5 * time.Second

// quarantineReclaimCooldown 是隔离区一次全量扫描无任何回收后的负向退避时间。
// 测试可覆盖为 0 或短值；生产默认 2 分钟，避免每 10 秒重复扫描数百个
// 无文件 merge 目录和整份库索引。
var quarantineReclaimCooldown = 2 * time.Minute

type quarantinePruneCandidate struct {
	path string
	size int64
	mod  time.Time
}

type quarantinePlaylistRowIndex struct {
	rows    []playlistTrack
	byTitle map[string][]int
}

func newQuarantinePlaylistRowIndex(rows []playlistTrack) quarantinePlaylistRowIndex {
	index := quarantinePlaylistRowIndex{rows: rows, byTitle: map[string][]int{}}
	for i, row := range rows {
		for _, key := range quarantineTitleKeys(row.Title) {
			index.byTitle[key] = append(index.byTitle[key], i)
		}
	}
	return index
}

func (index quarantinePlaylistRowIndex) candidates(titles ...string) []playlistTrack {
	seen := map[int]bool{}
	out := []playlistTrack{}
	for _, title := range titles {
		for _, key := range quarantineTitleKeys(title) {
			for _, i := range index.byTitle[key] {
				if !seen[i] {
					seen[i] = true
					out = append(out, index.rows[i])
				}
			}
		}
	}
	return out
}

func quarantineTitleKeys(title string) []string {
	folded := foldPlaylistMatchText(title)
	versions := neteaseTitleVersionTokens(folded)
	tokens := make([]string, 0, len(versions))
	for token := range versions {
		tokens = append(tokens, token)
	}
	sort.Strings(tokens)
	normalized := foldTagText(stripNeteaseTitleQualifiers(folded)) + "\x00" + strings.Join(tokens, "\x00")
	return []string{"exact\x00" + folded, "normalized\x00" + normalized}
}

// pruneSuccessfulQuarantineLocked removes quarantine payloads only when the
// successful merge receipt, keeper, hashes, active-task references and the
// current playlist inventory all agree. The caller holds audioCacheMu.
//
// Missing playlist rows are treated as a protection boundary per receipt:
// a move that could satisfy a missing row is retained with its whole receipt.
// Unrelated old receipts can still be reclaimed, which avoids a cache deadlock
// when one playlist row is legitimately absent from the library.
const quarantineActiveReferenceRetention = 6 * time.Hour
const quarantineMoveSettleWindow = 10 * time.Minute

// quarantinePruneMu serializes quarantine scans/removals independently of the
// global audioCacheMu so slow ffprobe and directory walks never block audio
// cache admission.
var quarantinePruneMu sync.Mutex

// resetQuarantineReclaimCooldown 在新写入合并回执时调用：新的隔离区条目可能
// 需要重新扫描，不能沿用上一轮空扫的冷却窗口。
func (a *App) resetQuarantineReclaimCooldown() {
	if a == nil {
		return
	}
	quarantinePruneMu.Lock()
	a.quarantinePruneCooldownUntil = time.Time{}
	quarantinePruneMu.Unlock()
}

func (a *App) finishQuarantineReclaimCooldown(now time.Time, freed int64, removed int) {
	if freed == 0 && removed == 0 && quarantineReclaimCooldown > 0 {
		a.quarantinePruneCooldownUntil = now.Add(quarantineReclaimCooldown)
		return
	}
	a.quarantinePruneCooldownUntil = time.Time{}
}

// receiptMovesAllMissing reports whether every recorded quarantine payload is
// already gone, which allows an old merge directory shell to be pruned safely.
func receiptMovesAllMissing(receipt mergeReceipt, receiptRoot string) bool {
	if len(receipt.Moved) == 0 {
		return false
	}
	for _, move := range receipt.Moved {
		path := filepath.Clean(move.Quarantine)
		if path == "." || !insideDir(receiptRoot, path) {
			return false
		}
		if _, err := os.Lstat(path); err == nil {
			return false
		} else if !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

// pruneEmptyMergeDir removes only empty subdirectories and the merge directory
// itself; os.Remove is atomic against non-empty directories, so any unexpected
// payload or concurrent merge keeps its files and non-empty parents intact.
func pruneEmptyMergeDir(root string) int {
	root = filepath.Clean(root)
	dirs := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	if err != nil {
		return 0
	}
	sort.Slice(dirs, func(i, j int) bool {
		left := strings.Count(filepath.Clean(dirs[i]), string(filepath.Separator))
		right := strings.Count(filepath.Clean(dirs[j]), string(filepath.Separator))
		if left != right {
			return left > right
		}
		return dirs[i] > dirs[j]
	})
	removed := 0
	for _, dir := range dirs {
		if os.Remove(dir) == nil {
			removed++
		}
	}
	return removed
}

// pruneTerminalQuarantineDirectories cleans empty merge directory shells even
// when there are no playlist rows or library entries to evaluate for reclaim.
func (a *App) pruneTerminalQuarantineDirectories(roots []string, now time.Time) int {
	removed := 0
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "merge-") {
				continue
			}
			receipt, found, err := a.readMergeReceipt(entry.Name())
			if err != nil || !found {
				continue
			}
			receiptRoot := filepath.Join(root, entry.Name())
			if receipt.Restored {
				removed += pruneEmptyMergeDir(receiptRoot)
				continue
			}
			if receipt.CreatedNS <= 0 || receipt.CreatedNS > now.Add(-quarantinePruneMinimumAge).UnixNano() {
				continue
			}
			if len(receipt.Moved) == 0 || receiptMovesAllMissing(receipt, receiptRoot) {
				removed += pruneEmptyMergeDir(receiptRoot)
			}
		}
	}
	return removed
}

func formatQuarantineReclaimReasons(reasons map[string]int) string {
	keys := make([]string, 0, len(reasons))
	for key, count := range reasons {
		if count > 0 {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return "none"
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+strconv.Itoa(reasons[key]))
	}
	return strings.Join(parts, ",")
}

func (a *App) pruneSuccessfulQuarantineLocked(maxAge time.Duration, now time.Time, need int64) (int64, int, error) {
	if a == nil || a.engine == nil || need <= 0 {
		return 0, 0, nil
	}
	quarantinePruneMu.Lock()
	defer quarantinePruneMu.Unlock()
	trace := os.Getenv("MUSICOPS_CACHE_TRACE") == "1"
	if quarantineReclaimCooldown > 0 && !a.quarantinePruneCooldownUntil.IsZero() && now.Before(a.quarantinePruneCooldownUntil) {
		if trace {
			log.Printf("cache trace: quarantine reclaim skipped cooldown until=%s", a.quarantinePruneCooldownUntil.Format(time.RFC3339Nano))
		}
		return 0, 0, nil
	}
	if maxAge < quarantinePruneMinimumAge {
		maxAge = quarantinePruneMinimumAge
	}
	roots := a.quarantineCacheRoots()
	if len(roots) == 0 {
		return 0, 0, nil
	}
	// The staging tree can contain hundreds of thousands of historical
	// subscription job manifests; scanning every one synchronously stalled
	// automation's cache phase for hours. Bound the playlist reference scan
	// and decline the optional quarantine reclaim when it cannot finish so
	// the maintenance run can continue to scrape/dedupe/upgrade.
	playlistCtx, cancelPlaylistScan := context.WithTimeout(context.Background(), quarantinePlaylistScanBudget)
	rows, err := a.maintenancePlaylistRowsContext(playlistCtx)
	cancelPlaylistScan()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	if len(rows) == 0 {
		a.pruneTerminalQuarantineDirectories(roots, now)
		a.finishQuarantineReclaimCooldown(now, 0, 0)
		return 0, 0, nil
	}
	activeMatcher, err := a.activeAudioCacheMatcher(context.Background(), true)
	if err != nil {
		return 0, 0, err
	}
	activeReferences := activeMatcher.all()
	index, err := a.loadPlaylistLibrary()
	if err != nil {
		return 0, 0, err
	}
	entries := entriesForPlaylistIndex(index)
	if len(entries) == 0 {
		a.pruneTerminalQuarantineDirectories(roots, now)
		a.finishQuarantineReclaimCooldown(now, 0, 0)
		return 0, 0, nil
	}
	rowIndex := newQuarantinePlaylistRowIndex(rows)
	keepers := make(map[string]audiorelease.Entry, len(entries))
	for _, entry := range entries {
		if !entry.FilePresent {
			continue
		}
		key := normalizedKeeperPath(entry.File)
		if _, exists := keepers[key]; !exists {
			keepers[key] = entry
		}
	}
	reasons := map[string]int{}
	skip := func(reason string) { reasons[reason]++ }
	log.Printf("cache: quarantine reclaim started need=%d rows=%d library_entries=%d", need, len(rows), len(entries))
	var freed int64
	removed := 0
	dirsRemoved := 0
	receipts := 0
	touched := map[string]struct{}{}
reclaimLoop:
	for _, root := range roots {
		dirEntries, readErr := os.ReadDir(root)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				continue
			}
			return freed, removed, readErr
		}
		for _, entry := range dirEntries {
			if freed >= need {
				break reclaimLoop
			}
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "merge-") {
				continue
			}
			receipts++
			if trace {
				log.Printf("cache trace: receipt %d start %s", receipts, entry.Name())
			} else if receipts%50 == 0 {
				log.Printf("cache: quarantine progress receipts=%d freed=%d removed=%d", receipts, freed, removed)
			}
			receiptRoot := filepath.Join(root, entry.Name())
			receipt, found, receiptErr := a.readMergeReceipt(entry.Name())
			if receiptErr != nil {
				return freed, removed, receiptErr
			}
			if !found {
				skip("missing_receipt")
				continue
			}
			if receipt.Restored {
				skip("restored")
				dirsRemoved += pruneEmptyMergeDir(receiptRoot)
				continue
			}
			if len(receipt.Moved) == 0 {
				skip("empty_moves")
				if receipt.CreatedNS > 0 && receipt.CreatedNS <= now.Add(-quarantinePruneMinimumAge).UnixNano() {
					dirsRemoved += pruneEmptyMergeDir(receiptRoot)
				}
				continue
			}
			if receipt.CreatedNS <= 0 {
				skip("invalid_created")
				continue
			}
			oldEnoughForEmptyGC := receipt.CreatedNS <= now.Add(-quarantinePruneMinimumAge).UnixNano()
			if oldEnoughForEmptyGC && receiptMovesAllMissing(receipt, receiptRoot) {
				skip("missing_files")
				dirsRemoved += pruneEmptyMergeDir(receiptRoot)
				continue
			}
			if receipt.CreatedNS > now.Add(-maxAge).UnixNano() {
				skip("too_new")
				continue
			}
			keeper, keeperOK := mergeKeeperEntry(keepers, receipt.Keep)
			if !keeperOK {
				skip("keeper_missing")
				continue
			}
			var candidateMoves []quarantinePruneCandidate
			protectedReason := ""
			protectActiveReferences := receipt.CreatedNS > now.Add(-quarantineActiveReferenceRetention).UnixNano()
			for _, move := range receipt.Moved {
				if trace {
					log.Printf("cache trace: receipt %d move %s", receipts, move.Quarantine)
				}
				if protectActiveReferences && quarantineRequestReferenced(move.RequestID, activeReferences) {
					protectedReason = "active_ref"
					break
				}
				path := filepath.Clean(move.Quarantine)
				if path == "." || !insideDir(receiptRoot, path) {
					protectedReason = "path_outside"
					break
				}
				if protectActiveReferences && activeMatcher.matches(path) {
					protectedReason = "active_ref"
					break
				}
				info, statErr := os.Lstat(path)
				if statErr != nil {
					if os.IsNotExist(statErr) {
						continue
					}
					protectedReason = "stat_error"
					break
				}
				if !info.Mode().IsRegular() {
					protectedReason = "non_regular"
					break
				}
				// The receipt is written immediately after the checked move.
				// If the quarantined file has not been modified since then, its
				// bytes are still the hash that moveCheckedFile verified; avoid
				// rereading dozens of gigabytes on every maintenance pass.
				if info.ModTime().After(time.Unix(0, receipt.CreatedNS).Add(quarantineMoveSettleWindow)) {
					digest, hashErr := hashFile(path)
					if hashErr != nil || !strings.EqualFold(digest, move.SHA256) {
						protectedReason = "hash_mismatch"
						break
					}
				}
				if !move.Sidecar && quarantineMoveNeedsProtection(path, rowIndex, index, keeper) {
					protectedReason = "playlist_protected"
					break
				}
				candidateMoves = append(candidateMoves, quarantinePruneCandidate{path: path, size: info.Size(), mod: info.ModTime()})
			}
			if protectedReason != "" {
				skip(protectedReason)
				continue
			}
			if len(candidateMoves) == 0 {
				skip("missing_files")
				if oldEnoughForEmptyGC {
					dirsRemoved += pruneEmptyMergeDir(receiptRoot)
				}
				continue
			}
			for _, item := range candidateMoves {
				latest, statErr := os.Lstat(item.path)
				if statErr != nil {
					if os.IsNotExist(statErr) {
						continue
					}
					return freed, removed, statErr
				}
				if !latest.Mode().IsRegular() || latest.Size() != item.size || !latest.ModTime().Equal(item.mod) {
					continue
				}
				if removeErr := os.Remove(item.path); removeErr != nil {
					if !os.IsNotExist(removeErr) {
						return freed, removed, removeErr
					}
					continue
				}
				freed += item.size
				removed++
				touched[filepath.Dir(item.path)] = struct{}{}
			}
			if freed >= need {
				break reclaimLoop
			}
		}
	}
	pruneEmptyCacheParents(roots, touched)
	// 旧隔离区可能在无文件壳清理后仍有 710 个回执被 keeper/歌单等条件跳过；
	// 零回收时记录冷却窗口，避免每个维护周期重复全量扫描。
	a.finishQuarantineReclaimCooldown(now, freed, removed)
	log.Printf("cache: quarantine reclaim finished receipts=%d freed=%d removed=%d dirs_removed=%d reasons=%s",
		receipts, freed, removed, dirsRemoved, formatQuarantineReclaimReasons(reasons))
	return freed, removed, nil
}

func (a *App) quarantineCacheRoots() []string {
	if a == nil {
		return nil
	}
	candidates := []string{}
	for _, root := range []string{a.Dir, a.workDir()} {
		candidates = append(candidates, filepath.Join(root, "quarantine"))
	}
	return normalizeAudioCacheRoots(candidates)
}

func entriesForPlaylistIndex(index playlistLibraryIndex) []audiorelease.Entry {
	out := make([]audiorelease.Entry, 0, len(index.records))
	for _, entry := range index.records {
		out = append(out, entry)
	}
	return out
}
func normalizedKeeperPath(path string) string {
	return strings.ToLower(filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(path)))))
}

type keeperAudioProbe struct {
	artists  []string
	album    string
	title    string
	duration float64
}

type keeperProof struct {
	entry  audiorelease.Entry
	fresh  bool
	probe  keeperAudioProbe
	probed bool
}

func keeperAudioPath(entry audiorelease.Entry) string {
	path := strings.TrimSpace(entry.File)
	if !filepath.IsAbs(path) && strings.TrimSpace(entry.LibraryDir) != "" {
		path = filepath.Join(entry.LibraryDir, filepath.FromSlash(path))
	}
	return path
}

// probeKeeperAudio 实际读取 keeper 音频头/标签并确认存在有效时长，避免仅凭
// 过期索引快照或文件名路径把被替换/损坏的文件当成有效副本证明。
func probeKeeperAudio(path string) (keeperAudioProbe, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return keeperAudioProbe{}, false
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 {
		return keeperAudioProbe{}, false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		tags, err := readFLACTagsPrefix(path)
		if err != nil || tags == nil {
			return keeperAudioProbe{}, false
		}
		duration, ok := flacDuration(tags.StreamInfo)
		if !ok || !(duration > 0 && duration < 86400) {
			return keeperAudioProbe{}, false
		}
		return keeperAudioProbe{
			artists: fileArtistValues(tags), album: strings.TrimSpace(tags.Album),
			title: strings.TrimSpace(tags.Title), duration: duration,
		}, true
	case ".wav":
		meta, tags, err := wavflac.Inspect(path)
		if err != nil || meta.Rate <= 0 || meta.Samples <= 0 || meta.DataBytes <= 0 {
			return keeperAudioProbe{}, false
		}
		duration := float64(meta.Samples) / float64(meta.Rate)
		if !(duration > 0 && duration < 86400) {
			return keeperAudioProbe{}, false
		}
		return keeperAudioProbe{
			artists: splitPlaylistArtists(tags.Artist), album: strings.TrimSpace(tags.Album),
			title: strings.TrimSpace(tags.Title), duration: duration,
		}, true
	default:
		artists, album, title, duration := playlistRecordingEvidence(path)
		if !(duration > 0 && duration < 86400) {
			return keeperAudioProbe{}, false
		}
		return keeperAudioProbe{artists: artists, album: album, title: title, duration: duration}, true
	}
}

func mergeKeeperEntry(entries map[string]audiorelease.Entry, keep string) (keeperProof, bool) {
	keep = normalizedKeeperPath(keep)
	if keep == "" || keep == "." {
		return keeperProof{}, false
	}
	entry, found := entries[keep]
	if !found {
		return keeperProof{}, false
	}
	if entry.PresenceUnchanged() {
		return keeperProof{entry: entry, fresh: true}, true
	}
	// 刮削或写标签会改变 keeper 的 mtime/size（索引快照随之过期），此时必须
	// 重新探测磁盘上的实际音频标签与时长；仅靠常规文件 stat、路径名或旧
	// RequestID 不能作为回执证明，避免 keeper 被替换/损坏后误删隔离副本。
	probe, ok := probeKeeperAudio(keeperAudioPath(entry))
	if !ok {
		return keeperProof{}, false
	}
	return keeperProof{entry: entry, probe: probe, probed: true}, true
}

func quarantineRequestReferenced(request string, references []string) bool {
	request = normalizeCacheReference(request)
	if request == "" {
		return false
	}
	for _, reference := range references {
		if reference != "" && (strings.Contains(request, reference) || strings.Contains(reference, request)) {
			return true
		}
	}
	return false
}

// quarantineMoveNeedsProtection checks only playlist rows that can actually
// match this quarantined recording. The old implementation verified all 4,000+
// playlist rows before every cache pass, then searched the entire library for
// each match even though the receipt already names the surviving keeper.
func quarantineMoveNeedsProtection(path string, rows quarantinePlaylistRowIndex, index playlistLibraryIndex, keeper keeperProof) bool {
	trace := os.Getenv("MUSICOPS_CACHE_TRACE") == "1"
	if trace {
		log.Printf("cache trace: evidence start %s", path)
	}
	artists, album, title, duration := playlistRecordingEvidence(path)
	if trace {
		log.Printf("cache trace: evidence done title=%q candidates=%d", title, len(rows.candidates(title)))
	}
	pathArtist, pathAlbum, pathTitle := trackPathOf(path)
	for _, row := range rows.candidates(title, pathTitle) {
		if !quarantineMoveMatchesRow(row, artists, album, title, duration, pathArtist, pathAlbum, pathTitle) {
			continue
		}
		// The receipt already identifies the one surviving file for this
		// merge. Match that keeper directly instead of searching every
		// title/album candidate in the 75k-file library for each move.
		if !quarantineKeeperSatisfiesRow(row, keeper, index) {
			return true
		}
	}
	return false
}

// quarantineKeeperSatisfiesRow verifies that the keeper still proves the
// playlist row. Only an unchanged indexed snapshot may use the ID/path
// shortcuts; a stale keeper must be backed by a fresh audio probe (tags and
// duration) before quarantine copies can be reclaimed.
func quarantineKeeperSatisfiesRow(row playlistTrack, keeper keeperProof, index playlistLibraryIndex) bool {
	if keeper.fresh {
		if index.playlistIDMatches(row, keeper.entry.RequestID) {
			return true
		}
		if !keeper.entry.RegularFilePresent() {
			return false
		}
		pathArtist, pathAlbum, pathTitle := trackPathOf(keeper.entry.File)
		if playlistArtistFallbackMatches(row.Artist, pathArtist) &&
			(strings.TrimSpace(row.Album) == "" || playlistMatchKey(row.Album) == playlistMatchKey(pathAlbum)) &&
			neteaseAlternateTitleMatches(row.Title, pathTitle) {
			return true
		}
	}
	pathArtist, pathAlbum, pathTitle := trackPathOf(keeper.entry.File)
	probe := keeper.probe
	if !keeper.probed {
		var ok bool
		probe, ok = probeKeeperAudio(keeperAudioPath(keeper.entry))
		if !ok {
			return false
		}
	}
	title := probe.title
	if strings.TrimSpace(title) == "" {
		title = pathTitle
	}
	if !neteaseAlternateTitleMatches(row.Title, title) {
		return false
	}
	if !playlistArtistTagMatches(row.Artist, probe.artists) && !playlistArtistFallbackMatches(row.Artist, pathArtist) {
		return false
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(row.Duration), 64)
	if err != nil || !(seconds > 0 && seconds <= 24*3600) || probe.duration <= 0 {
		return false
	}
	albumMatches := strings.TrimSpace(row.Album) == "" || playlistAlbumTagMatches(row.Album, probe.album) ||
		playlistMatchKey(row.Album) == playlistMatchKey(pathAlbum)
	tolerance := int64(1500)
	if albumMatches {
		tolerance = 3000
	}
	delta := int64(probe.duration*1000) - int64(seconds*1000)
	if delta < 0 {
		delta = -delta
	}
	return delta <= tolerance
}

func quarantineMoveMatchesRow(row playlistTrack, artists []string, album, title string, duration float64, pathArtist, pathAlbum, pathTitle string) bool {
	actualTitle := title
	if strings.TrimSpace(actualTitle) == "" {
		actualTitle = pathTitle
	}
	if !neteaseAlternateTitleMatches(row.Title, actualTitle) && !neteaseAlternateTitleMatches(row.Title, pathTitle) {
		return false
	}
	if !playlistArtistTagMatches(row.Artist, artists) && !playlistArtistFallbackMatches(row.Artist, pathArtist) {
		return false
	}
	if strings.TrimSpace(row.Album) != "" && !playlistAlbumTagMatches(row.Album, album) && playlistMatchKey(row.Album) != playlistMatchKey(pathAlbum) {
		return false
	}
	seconds, parseErr := strconv.ParseFloat(strings.TrimSpace(row.Duration), 64)
	if parseErr != nil || !(seconds > 0 && seconds <= 24*3600) || duration <= 0 {
		return true
	}
	delta := int64(duration*1000) - int64(seconds*1000)
	if delta < 0 {
		delta = -delta
	}
	return delta <= 3000
}
