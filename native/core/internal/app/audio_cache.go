package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/qbittorrent"
)

const defaultAudioCacheBytes int64 = 8 << 30
const audioCacheStaleAfter = time.Hour
const audioCacheTrimTargetBytes int64 = 256 << 20
const audioCacheDiskReserveBytes int64 = 2 << 30
const audioCacheAbandonedAge = 72 * time.Hour

var (
	audioCacheMu            sync.Mutex
	audioCacheReservationMu sync.Mutex
	audioCacheReservations  = map[string]audioCacheReservation{}
)

type audioCacheReservation struct {
	dir   string
	bytes int64
}

type audioCacheCapacityError struct{ reason string }

func (e *audioCacheCapacityError) Error() string { return e.reason }

func isTemporaryAudioCacheError(err error) bool {
	var target *audioCacheCapacityError
	return errors.As(err, &target)
}

func audioCacheLimitBytes() int64 {
	if n, err := strconv.ParseInt(os.Getenv("MUSICOPS_AUDIO_CACHE_BYTES"), 10, 64); err == nil && n > 0 {
		return n
	}
	return defaultAudioCacheBytes
}

func audioCacheReclaimNeed(used, limit int64) int64 {
	if limit <= 0 {
		return 0
	}
	highWater := limit - limit/4
	if used <= highWater {
		return 0
	}
	// Reclaim enough to leave half the configured quota free for the next
	// download or transcode. The old implementation capped the work at one
	// quota even when usage was several times the limit, so it returned success
	// while admission still failed on the very next byte.
	if limit <= audioCacheTrimTargetBytes {
		return used
	}
	over := used - highWater
	const maxInt64 = int64(^uint64(0) >> 1)
	if over > maxInt64-audioCacheTrimTargetBytes {
		return maxInt64
	}
	return over + audioCacheTrimTargetBytes
}

func (a *App) audioCacheUsageSnapshot() (used, limit int64, roots []string, err error) {
	roots = a.audioCacheRoots("")
	audioCacheMu.Lock()
	defer audioCacheMu.Unlock()
	used, err = audioCacheUsageRoots(roots)
	return used, audioCacheLimitBytes(), roots, err
}

// audioCacheRoots returns every managed staging tree that contributes to the
// one global temporary-cache limit. Permanent seeding payloads are deliberately
// excluded: qBittorrent can reconnect after any amount of downtime, so deleting
// a seed directory is never a safe cache-reclamation operation. Legacy
// state-directory staging trees remain counted after the user moves the work
// directory, so an old cache cannot silently coexist with a fresh one.
func (a *App) audioCacheRoots(current string) []string {
	if a == nil {
		return temporaryAudioCacheRoots([]string{current})
	}
	candidates := []string{current}
	work := a.workDir()
	for _, root := range []string{a.Dir, work} {
		for _, name := range []string{"incoming", "downloads"} {
			candidates = append(candidates, filepath.Join(root, name))
		}
	}
	candidates = append(candidates, audioCacheReservedRootsExcept("")...)
	return temporaryAudioCacheRoots(candidates)
}

func temporaryAudioCacheRoots(candidates []string) []string {
	roots := normalizeAudioCacheRoots(candidates)
	filtered := make([]string, 0, len(roots))
	for _, root := range roots {
		if !isPermanentSeedingRoot(root) {
			filtered = append(filtered, root)
		}
	}
	return filtered
}

func isPermanentSeedingRoot(root string) bool {
	return strings.EqualFold(filepath.Base(filepath.Clean(root)), "seeds")
}

func normalizeAudioCacheRoots(in []string) []string {
	unique := map[string]string{}
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		absolute, err := filepath.Abs(raw)
		if err != nil {
			continue
		}
		absolute = filepath.Clean(absolute)
		if evaluated, err := filepath.EvalSymlinks(absolute); err == nil {
			absolute = filepath.Clean(evaluated)
		}
		key := absolute
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		unique[key] = absolute
	}
	ordered := make([]string, 0, len(unique))
	for _, root := range unique {
		ordered = append(ordered, root)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) < len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	roots := make([]string, 0, len(ordered))
	for _, candidate := range ordered {
		nested := false
		for _, root := range roots {
			rel, err := filepath.Rel(root, candidate)
			if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				nested = true
				break
			}
		}
		if !nested {
			roots = append(roots, candidate)
		}
	}
	return roots
}

// reserveAudioCache is the single-root helper used by focused tests. Runtime
// writes use App.reserveAudioCache so every managed root shares one quota.
func reserveAudioCache(dir string, bytes int64) (func(), error) {
	return reserveAudioCacheRoots([]string{dir}, dir, bytes, nil)
}

func (a *App) reserveAudioCache(dir string, bytes int64) (func(), error) {
	return a.reserveAudioCacheContext(context.Background(), dir, bytes)
}

// reserveAudioCacheContext is the executor-facing variant. Cache protection
// scans observe ctx so a cancelled or timed-out task releases immediately.
func (a *App) reserveAudioCacheContext(ctx context.Context, dir string, bytes int64) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Protection references are resolved lazily: most reservations never prune
	// anything, so they must not pay for a queue scan on the hot path.
	protect, protectErr := a.lazyCacheReferenceProtect(ctx)
	roots := a.audioCacheRoots(dir)
	release, err := reserveAudioCacheRootsProtected(roots, dir, bytes, func(need int64, now time.Time) (int64, int, error) {
		var freed int64
		files := 0
		if dlFreed, dlFiles, dlErr := a.pruneExpiredDownloadCacheLocked(roots, audioCacheStaleAfter, now, need, protect); dlErr == nil {
			freed += dlFreed
			files += dlFiles
			if freed >= need {
				return freed, files, nil
			}
		}
		if publishedFreed, publishedFiles, publishedErr := a.prunePublishedAudioCacheRootsLocked(roots, audioCacheStaleAfter, now, need-freed); publishedErr == nil {
			freed += publishedFreed
			files += publishedFiles
			if freed >= need {
				return freed, files, nil
			}
		}
		if publishedFreed, publishedFiles, publishedErr := a.prunePublishedAudioCacheRootsLocked(roots, 0, now, need-freed); publishedErr == nil {
			freed += publishedFreed
			files += publishedFiles
			if freed >= need {
				return freed, files, nil
			}
		}
		quarantineFreed, quarantineFiles, quarantineErr := a.pruneSuccessfulQuarantineLocked(0, now, need-freed)
		return freed + quarantineFreed, files + quarantineFiles, quarantineErr
	}, protect)
	if err != nil {
		return nil, err
	}
	if err := protectErr(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// reserveAudioCacheRoots serializes bounded audio writes, including concurrent
// stream downloads and temporary copies created by metadata writes. All roots
// are measured together before any write is admitted.
func reserveAudioCacheRoots(roots []string, writeDir string, bytes int64, prunePublished func(int64, time.Time) (int64, int, error)) (func(), error) {
	return reserveAudioCacheRootsProtected(roots, writeDir, bytes, prunePublished, nil)
}

func reserveAudioCacheRootsProtected(roots []string, writeDir string, bytes int64, prunePublished func(int64, time.Time) (int64, int, error), protect func(string) bool) (func(), error) {
	return reserveAudioCacheRootsProtectedWithReservation(roots, writeDir, bytes, "", nil, prunePublished, protect)
}

func reserveAudioCacheRootsProtectedWithReservation(roots []string, writeDir string, bytes int64, excludeReservation string, admitted func(), prunePublished func(int64, time.Time) (int64, int, error), protect func(string) bool) (func(), error) {
	audioCacheMu.Lock()
	limit := audioCacheLimitBytes()
	roots = normalizeAudioCacheRoots(append(roots, audioCacheReservedRootsExcept(excludeReservation)...))
	used, err := audioCacheUsageRoots(roots)
	reserved := audioCacheReservedBytesExcept(excludeReservation)
	projected := saturatingAudioCacheBytes(used, reserved, bytes)
	if err == nil && bytes > 0 {
		need := audioCacheReclaimNeed(projected, limit)
		if need > 0 {
			now := time.Now()
			_, _, err = pruneStaleAudioCacheRootsWithCountProtected(roots, need, audioCacheStaleAfter, now, protect)
			if err == nil {
				used, err = audioCacheUsageRoots(roots)
				projected = saturatingAudioCacheBytes(used, reserved, bytes)
			}
			if err == nil && audioCacheReclaimNeed(projected, limit) > 0 && prunePublished != nil {
				// prunePublished 可能访问远程 qBittorrent，先释放全局音频缓存锁再执行回收，避免阻塞其它本地写入。
				reclaimNeed := audioCacheReclaimNeed(projected, limit)
				audioCacheMu.Unlock()
				_, _, pruneErr := prunePublished(reclaimNeed, now)
				audioCacheMu.Lock()
				if pruneErr != nil {
					err = pruneErr
				} else {
					roots = normalizeAudioCacheRoots(append(roots, audioCacheReservedRootsExcept(excludeReservation)...))
					used, err = audioCacheUsageRoots(roots)
					reserved = audioCacheReservedBytesExcept(excludeReservation)
					projected = saturatingAudioCacheBytes(used, reserved, bytes)
				}
			}
		}
	}
	if err == nil {
		err = audioCacheDiskHeadroom(writeDir, saturatingAudioCacheBytes(bytes, reserved))
	}
	if err != nil || projected > limit {
		audioCacheMu.Unlock()
		if err != nil {
			return nil, err
		}
		return nil, &audioCacheCapacityError{reason: fmt.Sprintf("音频缓存预计占用 %.2f GiB，达到 %.2f GiB 上限，暂缓写入", float64(projected)/(1<<30), float64(limit)/(1<<30))}
	}
	if admitted != nil {
		admitted()
	}
	return audioCacheMu.Unlock, nil
}

func saturatingAudioCacheBytes(values ...int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	total := int64(0)
	for _, value := range values {
		if value <= 0 {
			continue
		}
		if total > maxInt64-value {
			return maxInt64
		}
		total += value
	}
	return total
}

func audioCacheReservedBytesExcept(exclude string) int64 {
	audioCacheReservationMu.Lock()
	defer audioCacheReservationMu.Unlock()
	values := make([]int64, 0, len(audioCacheReservations))
	for id, reservation := range audioCacheReservations {
		if id != exclude {
			values = append(values, reservation.bytes)
		}
	}
	return saturatingAudioCacheBytes(values...)
}

func audioCacheReservedRootsExcept(exclude string) []string {
	audioCacheReservationMu.Lock()
	defer audioCacheReservationMu.Unlock()
	roots := make([]string, 0, len(audioCacheReservations))
	for id, reservation := range audioCacheReservations {
		if id != exclude && strings.TrimSpace(reservation.dir) != "" {
			roots = append(roots, reservation.dir)
		}
	}
	return roots
}

func setAudioCacheReservationLocked(id, dir string, bytes int64) {
	audioCacheReservationMu.Lock()
	defer audioCacheReservationMu.Unlock()
	if strings.TrimSpace(id) == "" || bytes <= 0 {
		delete(audioCacheReservations, id)
		return
	}
	audioCacheReservations[id] = audioCacheReservation{dir: dir, bytes: bytes}
}

// updateAudioCacheDownloadRemaining keeps a running torrent reservation equal
// to its actual remaining bytes. The files already written are measured by the
// normal cache walker, so retaining the original total here would count them a
// second time and can block a small lossy-to-FLAC fallback.
func (a *App) updateAudioCacheDownloadRemaining(id string, bytes int64) {
	audioCacheMu.Lock()
	defer audioCacheMu.Unlock()
	audioCacheReservationMu.Lock()
	defer audioCacheReservationMu.Unlock()
	reservation, ok := audioCacheReservations[id]
	if !ok {
		return
	}
	if bytes <= 0 {
		delete(audioCacheReservations, id)
		return
	}
	reservation.bytes = bytes
	audioCacheReservations[id] = reservation
}

func (a *App) reserveAudioCacheDownload(id, dir string, bytes int64) error {
	if a == nil {
		return errors.New("audio cache reservation requires an application")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("audio cache reservation requires a task id")
	}
	if bytes <= 0 {
		a.clearAudioCacheDownload(id)
		return nil
	}
	protect, protectErr := a.lazyCacheReferenceProtect(context.Background())
	roots := a.audioCacheRoots(dir)
	release, err := reserveAudioCacheRootsProtectedWithReservation(roots, dir, bytes, id, func() {
		setAudioCacheReservationLocked(id, dir, bytes)
	}, func(need int64, now time.Time) (int64, int, error) {
		var freed int64
		files := 0
		if dlFreed, dlFiles, dlErr := a.pruneExpiredDownloadCacheLocked(roots, audioCacheStaleAfter, now, need, protect); dlErr == nil {
			freed += dlFreed
			files += dlFiles
			if freed >= need {
				return freed, files, nil
			}
		}
		if publishedFreed, publishedFiles, publishedErr := a.prunePublishedAudioCacheRootsLocked(roots, audioCacheStaleAfter, now, need-freed); publishedErr == nil {
			freed += publishedFreed
			files += publishedFiles
			if freed >= need {
				return freed, files, nil
			}
		}
		if publishedFreed, publishedFiles, publishedErr := a.prunePublishedAudioCacheRootsLocked(roots, 0, now, need-freed); publishedErr == nil {
			freed += publishedFreed
			files += publishedFiles
			if freed >= need {
				return freed, files, nil
			}
		}
		quarantineFreed, quarantineFiles, quarantineErr := a.pruneSuccessfulQuarantineLocked(0, now, need-freed)
		return freed + quarantineFreed, files + quarantineFiles, quarantineErr
	}, protect)
	if err != nil {
		return err
	}
	if err := protectErr(); err != nil {
		release()
		return err
	}
	release()
	return nil
}

func (a *App) clearAudioCacheDownload(id string) {
	audioCacheMu.Lock()
	defer audioCacheMu.Unlock()
	setAudioCacheReservationLocked(id, "", 0)
}

func audioCacheUsage(dir string) (int64, error) {
	return audioCacheUsageRoots([]string{dir})
}

func audioCacheUsageRoots(roots []string) (int64, error) {
	return audioCacheUsageRootsContext(context.Background(), roots, nil)
}

func audioCacheUsageRootsContext(ctx context.Context, roots []string, progress func(string)) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var used int64
	seen := map[string]struct{}{}
	visited := 0
	for _, root := range normalizeAudioCacheRoots(roots) {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if visited++; visited%4096 == 0 {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				if progress != nil {
					progress("正在统计流媒体缓存占用")
				}
			}
			if !entry.Type().IsRegular() || !stagedAudioCacheFile(root, path) {
				return nil
			}
			key := path
			if absolute, err := filepath.Abs(path); err == nil {
				key = absolute
			}
			if runtime.GOOS == "windows" {
				key = strings.ToLower(key)
			}
			if _, ok := seen[key]; ok {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			seen[key] = struct{}{}
			used += info.Size()
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return 0, err
		}
	}
	return used, nil
}

func audioCacheDiskHeadroom(dir string, bytes int64) error {
	if bytes < 0 {
		bytes = 0
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(absolute)
	check := absolute
	if volume != "" {
		check = volume + string(filepath.Separator)
	}
	available, err := audioCacheFreeBytes(check)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if available < uint64(audioCacheDiskReserveBytes+bytes) {
		if volume == "" {
			volume = check
		}
		return &audioCacheCapacityError{reason: fmt.Sprintf("缓存盘 %s 可用空间不足，写入后需保留 2 GiB", volume)}
	}
	return nil
}

func stagedAudioCacheFile(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	// A cache quota is a disk-space guarantee, not an audio-extension guess.
	// Torrent payloads, sidecars, archives and temporary manifests in these
	// managed roots all consume the same SSD. Deletion remains governed by the
	// much narrower managedAudioCacheFile/prunableAudioCacheFile predicates.
	return true
}

// managedAudioCacheFile recognizes the atoms written by our download,
// stream, transcode, and scraping paths. Only these are candidates for
// automatic cleanup; arbitrary user audio remains protected by the wider
// usage-only check.
func managedAudioCacheFile(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	name := strings.ToLower(filepath.Base(rel))
	parent := strings.ToLower(filepath.Base(filepath.Dir(rel)))
	if parent == "engine-transcode" {
		return strings.HasPrefix(name, "engine-") && (strings.HasSuffix(name, ".audio") || strings.HasSuffix(name, ".flac"))
	}
	if strings.HasPrefix(name, ".scraped-") && strings.HasSuffix(name, ".tmp") {
		return true
	}
	if !(strings.HasSuffix(name, ".flac") || strings.HasSuffix(name, ".wav")) {
		return false
	}
	for _, prefix := range []string{"dl-", "scraped-dl-", "netease-", "scraped-netease-", "stream-", "scraped-stream-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// prunableAudioCacheFile is deliberately narrower than the usage filter.
// Download/stream copies can still be the recovery source for a reviewed
// task, so age alone is not enough evidence to delete them. NetEase staging
// and our own failed temp/transcode files are reproducible and safely
// reclaimable once they are stale.
func prunableAudioCacheFile(root, path string) bool {
	if !managedAudioCacheFile(root, path) {
		return false
	}
	name := strings.ToLower(filepath.Base(path))
	parent := strings.ToLower(filepath.Base(filepath.Dir(path)))
	if parent == "engine-transcode" {
		return strings.HasPrefix(name, "engine-")
	}
	if strings.HasPrefix(name, ".scraped-") && strings.HasSuffix(name, ".tmp") {
		return true
	}
	return strings.HasPrefix(name, "netease-") || strings.HasPrefix(name, "scraped-netease-")
}

// pruneStaleAudioCache reclaims failed or abandoned NetEase staging files.
// Playlist manifests, recent files, downloads and any other user-owned input
// are never deleted; the caller runs under audioCacheMu so no reservation is
// concurrently writing one of these paths.
func pruneStaleAudioCache(dir string, need int64, maxAge time.Duration, now time.Time) (int64, error) {
	return pruneStaleAudioCacheRoots([]string{dir}, need, maxAge, now)
}

func pruneStaleAudioCacheRoots(roots []string, need int64, maxAge time.Duration, now time.Time) (int64, error) {
	freed, _, err := pruneStaleAudioCacheRootsWithCount(roots, need, maxAge, now)
	return freed, err
}

func pruneStaleAudioCacheRootsWithCount(roots []string, need int64, maxAge time.Duration, now time.Time) (int64, int, error) {
	return pruneStaleAudioCacheRootsWithCountProtected(roots, need, maxAge, now, nil)
}

func pruneStaleAudioCacheRootsWithCountProtected(roots []string, need int64, maxAge time.Duration, now time.Time, protect func(string) bool) (int64, int, error) {
	return pruneStaleAudioCacheRootsWithCountProtectedContext(context.Background(), roots, need, maxAge, now, protect, nil)
}

func pruneStaleAudioCacheRootsWithCountProtectedContext(ctx context.Context, roots []string, need int64, maxAge time.Duration, now time.Time, protect func(string) bool, progress func(string)) (int64, int, error) {
	if need <= 0 {
		return 0, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	roots = normalizeAudioCacheRoots(roots)
	seen := map[string]struct{}{}
	touched := map[string]struct{}{}
	var freed int64
	removed := 0
	visited := 0
	for _, root := range roots {
		if freed >= need {
			break
		}
		if isPermanentSeedingRoot(root) {
			continue
		}
		walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if freed >= need {
				return fs.SkipAll
			}
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if visited++; visited%4096 == 0 {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				if progress != nil {
					progress("正在清理过期流媒体缓存")
				}
			}
			if !entry.Type().IsRegular() || !prunableAudioCacheFile(root, path) {
				return nil
			}
			key := path
			if absolute, err := filepath.Abs(path); err == nil {
				key = absolute
			}
			if runtime.GOOS == "windows" {
				key = strings.ToLower(key)
			}
			if _, ok := seen[key]; ok {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if info.ModTime().After(now.Add(-maxAge)) || protect != nil && protect(path) {
				return nil
			}
			seen[key] = struct{}{}
			if removeErr := os.Remove(path); removeErr != nil {
				if os.IsNotExist(removeErr) {
					return nil
				}
				return removeErr
			}
			freed += info.Size()
			removed++
			touched[filepath.Dir(path)] = struct{}{}
			if freed >= need {
				return fs.SkipAll
			}
			return nil
		})
		if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) && !os.IsNotExist(walkErr) {
			return freed, removed, walkErr
		}
	}
	pruneEmptyCacheParents(roots, touched)
	return freed, removed, nil
}

// pruneEmptyCacheParents removes only directories touched by this reclaim pass.
// It deliberately avoids rescanning an unrelated cache tree after the reclaim
// target has already been reached.
func pruneEmptyCacheParents(roots []string, touched map[string]struct{}) {
	roots = normalizeAudioCacheRoots(roots)
	for dir := range touched {
		dir = filepath.Clean(dir)
		for {
			owner := ""
			for _, root := range roots {
				if dir != root && !insideDir(root, dir) {
					continue
				}
				if len(root) > len(owner) {
					owner = root
				}
			}
			if owner == "" {
				break
			}
			sameRoot := dir == owner
			if runtime.GOOS == "windows" {
				sameRoot = strings.EqualFold(dir, owner)
			}
			if sameRoot || os.Remove(dir) != nil {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
}

// prunePublishedAudioCache removes a managed cache copy only when a different,
// currently present indexed library file has the same SHA-256 bytes. It covers
// stream copies and complete torrent/download staging albums; the method name
// is retained for compatibility with existing callers and tests.
func (a *App) prunePublishedStreamAudioCache(dir string, maxAge time.Duration, now time.Time) (int64, int, error) {
	if a == nil || a.engine == nil || strings.TrimSpace(dir) == "" {
		return 0, 0, nil
	}
	audioCacheMu.Lock()
	defer audioCacheMu.Unlock()
	return a.prunePublishedAudioCacheRootsLocked([]string{dir}, maxAge, now, 0)
}

// prunePublishedStreamAudioCacheAll scans both the current work tree and the
// legacy state tree. Automation uses this entry point so a moved work directory
// cannot leave old copies permanently outside cache reclamation.
func (a *App) prunePublishedStreamAudioCacheAll(maxAge time.Duration, now time.Time) (int64, int, error) {
	if a == nil || a.engine == nil {
		return 0, 0, nil
	}
	audioCacheMu.Lock()
	defer audioCacheMu.Unlock()
	return a.prunePublishedAudioCacheRootsLocked(a.audioCacheRoots(""), maxAge, now, 0)
}

// pruneAudioCacheAll performs bounded safe passes under one cache lock and returns
// the combined reclaim count. Stale NetEase/transcode staging is reproducible;
// all other managed copies are removed only after their exact bytes are present
// in the indexed library.
func (a *App) pruneAudioCacheAll(maxAge time.Duration, now time.Time) (int64, int, error) {
	return a.pruneAudioCacheAllContext(context.Background(), maxAge, now, 0, nil)
}

// pruneAudioCacheAllContext is the automation-facing variant. A cancelled
// context stops the pass promptly, progress receives coarse stage updates so
// the caller can refresh its stall watchdog, and maxHashBytes>0 bounds the
// expensive published-copy byte verification so one maintenance run cannot
// spend hours hashing the whole staging tree before scrape/dedupe/upgrade.
func (a *App) pruneAudioCacheAllContext(ctx context.Context, maxAge time.Duration, now time.Time, maxHashBytes int64, progress func(string)) (int64, int, error) {
	if a == nil || a.engine == nil {
		return 0, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if progress != nil {
		progress("正在回收已入库的旧流媒体缓存")
	}
	audioCacheMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			audioCacheMu.Unlock()
		}
	}
	defer unlock()
	roots := a.audioCacheRoots("")
	matcher, err := a.activeAudioCacheMatcher(ctx, true)
	if err != nil {
		return 0, 0, err
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	// Reproducible NetEase/transcode staging is safe to discard as soon as it
	// ages out. Reclaim it on every maintenance pass, even below the quota
	// high-water mark, instead of waiting until downloads are already cramped.
	staleBytes, staleFiles, err := pruneStaleAudioCacheRootsWithCountProtectedContext(ctx, roots, maxInt64, maxAge, now, matcher.matches, progress)
	if err != nil {
		return staleBytes, staleFiles, err
	}
	if err := ctx.Err(); err != nil {
		return staleBytes, staleFiles, err
	}
	used, err := audioCacheUsageRootsContext(ctx, roots, progress)
	if err != nil {
		return staleBytes, staleFiles, err
	}
	limit := audioCacheLimitBytes()
	need := audioCacheReclaimNeed(used, limit)
	// 释放全局音频缓存锁后再执行过期下载目录清理、已发布缓存回收与隔离区清理，
	// 避免锁内发生远程 qBittorrent 访问、目录重试睡眠或 RemoveAll 阻塞其它写入。
	unlock()
	if need <= 0 {
		quarantineBytes, quarantineFiles, quarantineErr := a.pruneSuccessfulQuarantineLocked(0, now, maxInt64)
		return staleBytes + quarantineBytes, staleFiles + quarantineFiles, quarantineErr
	}
	downloadBytes, downloadFiles := int64(0), 0
	if need > 0 {
		if err := ctx.Err(); err != nil {
			return staleBytes + downloadBytes, staleFiles + downloadFiles, err
		}
		downloadBytes, downloadFiles, err = a.pruneExpiredDownloadCacheLocked(roots, audioCacheStaleAfter, now, need, matcher.matches)
		if err != nil {
			return staleBytes + downloadBytes, staleFiles + downloadFiles, err
		}
		used, err = audioCacheUsageRootsContext(ctx, roots, progress)
		if err != nil {
			return staleBytes + downloadBytes, staleFiles + downloadFiles, err
		}
		need = audioCacheReclaimNeed(used, limit)
	}
	publishedBytes, publishedFiles := int64(0), 0
	if need > 0 {
		if err := ctx.Err(); err != nil {
			return staleBytes + publishedBytes + downloadBytes, staleFiles + publishedFiles + downloadFiles, err
		}
		if progress != nil {
			progress("正在核对已入库的旧流媒体缓存")
		}
		publishedBytes, publishedFiles, err = a.prunePublishedAudioCacheRootsLockedContext(ctx, roots, 0, now, need, maxHashBytes, progress)
		if err != nil {
			return staleBytes + publishedBytes + downloadBytes, staleFiles + publishedFiles + downloadFiles, err
		}
	}
	quarantineBytes, quarantineFiles, quarantineErr := a.pruneSuccessfulQuarantineLocked(0, now, maxInt64)
	if err == nil {
		err = quarantineErr
	}
	return staleBytes + publishedBytes + downloadBytes + quarantineBytes, staleFiles + publishedFiles + downloadFiles + quarantineFiles, err
}

func (a *App) prunePublishedAudioCacheRootsLocked(roots []string, maxAge time.Duration, now time.Time, need int64) (int64, int, error) {
	return a.prunePublishedAudioCacheRootsLockedContext(context.Background(), roots, maxAge, now, need, 0, nil)
}

func (a *App) prunePublishedAudioCacheRootsLockedContext(ctx context.Context, roots []string, maxAge time.Duration, now time.Time, need int64, maxHashBytes int64, progress func(string)) (int64, int, error) {
	if a == nil || a.engine == nil {
		return 0, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	activeMatcher, err := a.activeAudioCacheMatcher(ctx, true)
	if err != nil {
		return 0, 0, err
	}
	seedRoots, err := a.activeQBittorrentSeedRoots()
	if err != nil {
		return 0, 0, err
	}
	entries, err := audiorelease.ListIndexed(a.engine)
	if err != nil {
		return 0, 0, err
	}
	bySHA := map[string][]audiorelease.Entry{}
	bySize := map[int64]bool{}
	hasUnknownSize := false
	for _, entry := range entries {
		if entry.SHA256 != "" && entry.FilePresent {
			bySHA[entry.SHA256] = append(bySHA[entry.SHA256], entry)
			// The indexed size snapshot avoids reopening every release record
			// and statting the published library file on the media array.
			if size, ok := entry.IndexedSize(); ok {
				bySize[size] = true
			} else {
				hasUnknownSize = true
			}
		}
	}
	if len(bySHA) == 0 {
		return 0, 0, nil
	}
	roots = normalizeAudioCacheRoots(roots)
	seen := map[string]struct{}{}
	touched := map[string]struct{}{}
	var freed int64
	var hashedBytes int64
	removed := 0
	visited := 0
	budgetHit := false
	for _, root := range roots {
		if budgetHit {
			break
		}
		if need > 0 && freed >= need {
			break
		}
		if isPermanentSeedingRoot(root) {
			continue
		}
		if strings.EqualFold(filepath.Base(root), "quarantine") {
			// Non-empty quarantine files remain recoverable until the merge
			// receipt and retention policy proves otherwise.
			continue
		}
		walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if budgetHit || need > 0 && freed >= need {
				return fs.SkipAll
			}
			if walkErr != nil {
				if os.IsNotExist(walkErr) {
					return nil
				}
				return walkErr
			}
			if visited++; visited%512 == 0 && progress != nil {
				progress("正在核对已入库的旧流媒体缓存")
			}
			if !entry.Type().IsRegular() || !reclaimablePublishedCacheCopy(root, path) {
				return nil
			}
			info, statErr := entry.Info()
			if statErr != nil {
				if os.IsNotExist(statErr) {
					return nil
				}
				return statErr
			}
			if !info.ModTime().Before(now.Add(-maxAge)) || activeMatcher.matches(path) || cachePathInsideRoots(path, seedRoots) {
				return nil
			}
			// 先按已发布曲库文件的字节大小预过滤，避免对肯定不匹配的缓存音频做整文件 SHA-256。
			if !hasUnknownSize && !bySize[info.Size()] {
				return nil
			}
			key := path
			if absolute, err := filepath.Abs(path); err == nil {
				key = absolute
			}
			if runtime.GOOS == "windows" {
				key = strings.ToLower(key)
			}
			if _, ok := seen[key]; ok {
				return nil
			}
			if maxHashBytes > 0 && hashedBytes+info.Size() > maxHashBytes {
				budgetHit = true
				return fs.SkipAll
			}
			seen[key] = struct{}{}
			digest, hashErr := hashFile(path)
			hashedBytes += info.Size()
			if hashErr != nil {
				return nil
			}
			published := false
			for _, entry := range bySHA[digest] {
				if a.libraryAddsDifferentPublishedCopy(entry, path, roots) {
					published = true
					break
				}
			}
			if !published {
				return nil
			}
			latest, statErr := os.Lstat(path)
			if statErr != nil || !latest.Mode().IsRegular() || latest.Size() != info.Size() || !latest.ModTime().Equal(info.ModTime()) {
				return nil
			}
			if removeErr := os.Remove(path); removeErr != nil {
				if os.IsNotExist(removeErr) {
					return nil
				}
				return removeErr
			}
			freed += info.Size()
			removed++
			touched[filepath.Dir(path)] = struct{}{}
			if need > 0 && freed >= need {
				return fs.SkipAll
			}
			return nil
		})
		if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) && !os.IsNotExist(walkErr) {
			return freed, removed, walkErr
		}
	}
	pruneEmptyCacheParents(roots, touched)
	return freed, removed, nil
}

// pruneExpiredDownloadCacheLocked is the capacity fallback for task-owned
// download and seeding directories whose bytes changed during scraping. They
// are reproducible cache inputs, not library files. Delete a complete task
// directory only when every file is older than the retention window, no active
// task references it, and qBittorrent is not using that path.
func (a *App) pruneExpiredDownloadCacheLocked(roots []string, maxAge time.Duration, now time.Time, need int64, protect func(string) bool) (int64, int, error) {
	if need <= 0 {
		return 0, 0, nil
	}
	if maxAge < audioCacheStaleAfter {
		maxAge = audioCacheStaleAfter
	}
	seedRoots, err := a.activeQBittorrentSeedRoots()
	if err != nil {
		return 0, 0, err
	}
	cutoff := now.Add(-maxAge)
	var freed int64
	removedFiles := 0
	for _, root := range normalizeAudioCacheRoots(roots) {
		if isPermanentSeedingRoot(root) {
			continue
		}
		base := strings.ToLower(filepath.Base(root))
		if base != "downloads" {
			continue
		}
		entries, readErr := os.ReadDir(root)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				continue
			}
			return freed, removedFiles, readErr
		}
		for _, entry := range entries {
			if freed >= need {
				return freed, removedFiles, nil
			}
			path := filepath.Join(root, entry.Name())
			if entry.Type()&os.ModeSymlink != 0 || !managedDownloadCacheEntry(entry) || !insideDir(root, path) {
				continue
			}
			if cachePathOverlapsRoots(path, seedRoots) {
				continue
			}
			var bytes int64
			files := 0
			expired := true
			latest := time.Time{}
			walkErr := filepath.WalkDir(path, func(candidate string, file fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					if os.IsNotExist(walkErr) {
						return nil
					}
					return walkErr
				}
				if file.IsDir() {
					return nil
				}
				if !file.Type().IsRegular() {
					return nil
				}
				info, infoErr := file.Info()
				if infoErr != nil {
					if os.IsNotExist(infoErr) {
						return nil
					}
					return infoErr
				}
				if !info.ModTime().Before(cutoff) {
					expired = false
					return fs.SkipAll
				}
				if info.ModTime().After(latest) {
					latest = info.ModTime()
				}
				bytes += info.Size()
				files++
				return nil
			})
			if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) && !os.IsNotExist(walkErr) {
				return freed, removedFiles, walkErr
			}
			if !expired || files == 0 || (protect != nil && protect(path) && now.Sub(latest) < audioCacheAbandonedAge) {
				continue
			}
			if err := removeDownloadCacheTree(path); err != nil {
				return freed, removedFiles, err
			}
			freed += bytes
			removedFiles += files
		}
	}
	return freed, removedFiles, nil
}

// removeDownloadCacheTree atomically retires the visible task directory before
// recursively deleting it. Windows may keep a delete-pending directory visible
// under its old name for several seconds; a tombstone rename prevents an
// apparently successful reclaim from leaving the original path behind.
func removeDownloadCacheTree(path string) error {
	path = cacheRemovalPath(path)
	parent := filepath.Dir(path)
	var tombstone string
	var renameErr error
	delay := 20 * time.Millisecond
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(delay)
			if delay < 160*time.Millisecond {
				delay *= 2
			}
		}
		candidate := filepath.Join(parent, "process-deleting-"+strconv.FormatInt(time.Now().UnixNano(), 36))
		renameErr = retireDownloadCacheDirectory(path, candidate)
		if renameErr == nil {
			tombstone = candidate
			break
		}
		if os.IsNotExist(renameErr) {
			time.Sleep(125 * time.Millisecond)
			if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
				return nil
			}
			continue
		}
		if !retryableAtomicRename(renameErr) {
			break
		}
	}
	if tombstone == "" {
		if renameErr == nil {
			renameErr = errors.New("cache path was not retired")
		}
		return fmt.Errorf("retire expired download cache %q: %w", path, renameErr)
	}
	if err := os.RemoveAll(tombstone); err != nil {
		return fmt.Errorf("remove expired download cache %q via %q: %w", path, tombstone, err)
	}
	return nil
}
func managedDownloadCacheEntry(entry fs.DirEntry) bool {
	if !entry.IsDir() {
		return false
	}
	name := strings.ToLower(entry.Name())
	if strings.HasPrefix(name, ".") {
		return false
	}
	for _, prefix := range []string{"process-", "dl-", "netease-", "stream-", "search-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func cachePathOverlapsRoots(path string, roots []string) bool {
	path = canonicalPath(path)
	for _, root := range roots {
		root = canonicalPath(root)
		if root == "" {
			continue
		}
		if samePath(path, root) || insideDir(path, root) || insideDir(root, path) {
			return true
		}
	}
	return false
}

// reclaimablePublishedCacheCopy is intentionally narrow about extensions but
// not about filenames: torrent releases keep their original album/track names
// instead of the app's stream-/netease- prefixes.
func reclaimablePublishedCacheCopy(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac", ".wav", ".wave", ".ape", ".alac", ".m4a", ".mp3", ".mp2", ".aac", ".ogg", ".opus", ".wv", ".aiff", ".aif", ".dsf", ".dff", ".mka", ".audio":
		return true
	default:
		return false
	}
}

func (a *App) libraryAddsDifferentPublishedCopy(entry audiorelease.Entry, cachePath string, roots []string) bool {
	if !entry.PresenceUnchanged() {
		return false
	}
	published := entry.LocalPath()
	if published == "" {
		var found bool
		var err error
		published, found, err = audiorelease.PathFor(a.engine, entry.RequestID)
		if err != nil || !found {
			return false
		}
	}
	if sameLibraryPath(cachePath, published) {
		return false
	}
	for _, root := range roots {
		if insideDir(root, published) {
			return false
		}
	}
	info, err := os.Lstat(published)
	return err == nil && info.Mode().IsRegular()
}

// activeQBittorrentSeedRoots protects files that the configured qBittorrent
// client is still using. A refused connection proves the client is stopped and
// therefore cannot seed a local file; any uncertain failure aborts the pass.
// Read every torrent, not only the current project tag: a failed add, a legacy
// tag or a tag edited in qBittorrent must not make its live files eligible for
// deletion.
func (a *App) activeQBittorrentSeedRoots() ([]string, error) {
	if a == nil {
		return nil, nil
	}
	settings, err := a.loadQBittorrentSettings()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(settings.BaseURL) == "" {
		return nil, nil
	}
	login, baseURL, ok := a.savedQBittorrentLogin()
	if !ok {
		return nil, errors.New("qbittorrent: configured client has no readable saved login; refusing to prune unverified download cache")
	}
	client, err := qbittorrent.NewClient(qbittorrent.Config{BaseURL: baseURL, Username: login.Username, Password: login.Password})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Login(ctx); err != nil {
		if errors.Is(err, qbittorrent.ErrUnavailable) {
			// A configured client can reconnect after a restart and may still
			// own files in downloads. Do not turn a refused connection into
			// permission to delete those files.
			return nil, fmt.Errorf("qbittorrent: configured client is unavailable; refusing to prune unverified download cache: %w", err)
		}
		return nil, err
	}
	rows, err := client.Info(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	roots := []string{}
	for _, row := range rows {
		for _, root := range []string{strings.TrimSpace(row.ContentPath), strings.TrimSpace(row.SavePath)} {
			if root == "" {
				continue
			}
			root = canonicalPath(root)
			key := strings.ToLower(filepath.Clean(root))
			if seen[key] {
				continue
			}
			seen[key] = true
			roots = append(roots, root)
		}
	}
	sort.Strings(roots)
	return roots, nil
}

func cachePathInsideRoots(path string, roots []string) bool {
	for _, root := range roots {
		if root != "" && insideDir(root, path) {
			return true
		}
	}
	return false
}

// activeAudioCacheReferences protects a cache file whose path still contains a
// running, queued, paused, blocked or recovery task/job id. The published-byte
// hash proof alone is not enough while a task may still need its staged input.
func (a *App) activeAudioCacheReferences() ([]string, error) {
	return a.activeAudioCacheReferencesContext(context.Background())
}

// activeAudioCacheReferencesContext returns all references used to protect a
// staged cache file: active-state rows plus the cached queued-task index.
func (a *App) activeAudioCacheReferencesContext(ctx context.Context) ([]string, error) {
	matcher, err := a.activeAudioCacheMatcher(ctx, true)
	if err != nil {
		return nil, err
	}
	return matcher.all(), nil
}

// lazyCacheReferenceProtect resolves the reference matcher only when a prune
// callback actually evaluates a file. Normal cache reservations below the
// high-water mark never scan tasks at all.
func (a *App) lazyCacheReferenceProtect(ctx context.Context) (func(string) bool, func() error) {
	var once sync.Once
	var matcher cacheReferenceMatcher
	var err error
	protect := func(path string) bool {
		once.Do(func() {
			matcher, err = a.activeAudioCacheMatcher(ctx, false)
		})
		if err != nil {
			// Unknown protection state must never authorize deletion.
			return true
		}
		return matcher.matches(path)
	}
	return protect, func() error { return err }
}

type cacheReferenceMatcher struct {
	active       []string
	queuedRefs   []string
	queued       map[string]struct{}
	maxQueuedLen int
}

func newCacheReferenceMatcher(active, queued []string) cacheReferenceMatcher {
	matcher := cacheReferenceMatcher{active: active, queuedRefs: queued}
	if len(queued) > 0 {
		matcher.queued = make(map[string]struct{}, len(queued))
		for _, ref := range queued {
			if len(ref) < 8 {
				continue
			}
			matcher.queued[ref] = struct{}{}
			if len(ref) > matcher.maxQueuedLen {
				matcher.maxQueuedLen = len(ref)
			}
		}
	}
	return matcher
}

func (m cacheReferenceMatcher) matches(path string) bool {
	normalized := normalizeCacheReference(path)
	for _, reference := range m.active {
		if reference != "" && strings.Contains(normalized, reference) {
			return true
		}
	}
	if len(m.queued) == 0 {
		return false
	}
	n := len(normalized)
	for start := 0; start+8 <= n; start++ {
		maxEnd := start + m.maxQueuedLen
		if maxEnd > n {
			maxEnd = n
		}
		for end := start + 8; end <= maxEnd; end++ {
			if _, ok := m.queued[normalized[start:end]]; ok {
				return true
			}
		}
	}
	return false
}

func (m cacheReferenceMatcher) all() []string {
	if len(m.queuedRefs) == 0 {
		return append([]string(nil), m.active...)
	}
	out := make([]string, 0, len(m.active)+len(m.queuedRefs))
	out = append(out, m.active...)
	out = append(out, m.queuedRefs...)
	sort.Strings(out)
	deduped := out[:0]
	for _, ref := range out {
		if len(deduped) == 0 || deduped[len(deduped)-1] != ref {
			deduped = append(deduped, ref)
		}
	}
	return deduped
}

func cachePathReferencedByTasks(path string, references []string) bool {
	return newCacheReferenceMatcher(nil, references).matches(path)
}

func cacheReferenceAdd(seen map[string]bool, value string) {
	for _, candidate := range []string{value, safeStreamID(value)} {
		normalized := normalizeCacheReference(candidate)
		if len(normalized) >= 8 {
			seen[normalized] = true
		}
	}
}

func sortedCacheReferences(seen map[string]bool) []string {
	references := make([]string, 0, len(seen))
	for value := range seen {
		references = append(references, value)
	}
	sort.Strings(references)
	return references
}

// scanActiveAudioCacheReferences reads the small set of rows that can hold a
// live executor (running/paused/blocked/recovery_required) and resolves their
// workflow job names. It stays fresh on every call.
func (a *App) scanActiveAudioCacheReferences(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	jobIDs := map[string]bool{}
	for _, lane := range []string{"identify", "publish", "transcode", "aux", "download"} {
		for _, state := range []string{"running", "paused", "blocked", "recovery_required"} {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			var after []byte
			for {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				page, err := a.tasks.List(lane, state, after, 200)
				if err != nil {
					return nil, err
				}
				for _, task := range page.Tasks {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					cacheReferenceAdd(seen, task.ID)
					cacheReferenceAdd(seen, task.ParentID)
					cacheReferenceAdd(seen, task.WorkflowJobID)
					if task.WorkflowJobID == "" || jobIDs[task.WorkflowJobID] || a.flows == nil {
						continue
					}
					jobIDs[task.WorkflowJobID] = true
					job, err := a.flows.Job(task.WorkflowJobID)
					if err != nil {
						return nil, err
					}
					if job != nil {
						cacheReferenceAdd(seen, job.ID)
						cacheReferenceAdd(seen, job.RootID)
						cacheReferenceAdd(seen, job.BatchID)
					}
				}
				if len(page.Next) == 0 {
					break
				}
				after = page.Next
			}
		}
	}
	return sortedCacheReferences(seen), nil
}

// scanQueuedAudioCacheReferences reads queued rows sequentially without any
// per-row workflow point lookup. The old scan also resolved every queued
// task's workflow job, turning each staged audio write into tens of thousands
// of random Pebble reads and starving all worker slots for hours.
const (
	audioCacheQueuedScanMaxRows = 2000
	audioCacheQueuedScanBudget  = 2 * time.Second
)

// scanQueuedAudioCacheReferences is bounded: it never walks a 150k-row legacy
// backlog on the slow media volume. Tests and ordinary queues are scanned
// fully; a huge backlog stops early because queued rows have not staged audio
// yet and are not worth blocking maintenance or staging writes for minutes.
func (a *App) scanQueuedAudioCacheReferences(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	started := time.Now()
	scanned := 0
	lanes := []string{"identify", "publish", "transcode", "aux", "download"}
scanLoop:
	for _, lane := range lanes {
		var after []byte
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if scanned >= audioCacheQueuedScanMaxRows || time.Since(started) >= audioCacheQueuedScanBudget {
				break scanLoop
			}
			page, err := a.tasks.List(lane, "queued", after, 200)
			if err != nil {
				return nil, err
			}
			for _, task := range page.Tasks {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				cacheReferenceAdd(seen, task.ID)
				cacheReferenceAdd(seen, task.ParentID)
				cacheReferenceAdd(seen, task.WorkflowJobID)
				scanned++
			}
			if len(page.Next) == 0 {
				break
			}
			after = page.Next
		}
	}
	return sortedCacheReferences(seen), nil
}

const (
	audioCacheQueuedRefsTTL          = 2 * time.Minute
	audioCacheQueuedRefsRefreshAfter = 20 * time.Second
)

// queuedAudioCacheReferences shares one queued backlog index across workers
// and refreshes it in the background after it ages past RefreshAfter. Active
// states are always scanned fresh, so a task leaving queued for running is
// protected immediately.
func (a *App) queuedAudioCacheReferences(ctx context.Context) ([]string, map[string]struct{}, int, error) {
	if a == nil || a.tasks == nil {
		return nil, nil, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	for {
		a.audioCacheRefsMu.Lock()
		have := !a.audioCacheQueuedRefsAt.IsZero()
		age := time.Since(a.audioCacheQueuedRefsAt)
		if have && age < audioCacheQueuedRefsTTL {
			refs, set, maxLen := a.audioCacheQueuedRefs, a.audioCacheQueuedSet, a.audioCacheQueuedMaxLen
			loading := a.audioCacheQueuedLoading
			a.audioCacheRefsMu.Unlock()
			if age > audioCacheQueuedRefsRefreshAfter && loading == nil {
				a.startQueuedAudioCacheRefresh()
			}
			return refs, set, maxLen, nil
		}
		if done := a.audioCacheQueuedLoading; done != nil {
			a.audioCacheRefsMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, nil, 0, ctx.Err()
			}
		}
		done := make(chan struct{})
		a.audioCacheQueuedLoading = done
		a.audioCacheRefsMu.Unlock()
		refs, err := a.scanQueuedAudioCacheReferences(ctx)
		a.audioCacheRefsMu.Lock()
		if err == nil {
			a.storeQueuedAudioCacheRefsLocked(refs)
		}
		a.audioCacheQueuedLoading = nil
		close(done)
		set, maxLen := a.audioCacheQueuedSet, a.audioCacheQueuedMaxLen
		a.audioCacheRefsMu.Unlock()
		if err != nil {
			return nil, nil, 0, err
		}
		return refs, set, maxLen, nil
	}
}

func (a *App) storeQueuedAudioCacheRefsLocked(refs []string) {
	matcher := newCacheReferenceMatcher(nil, refs)
	a.audioCacheQueuedRefs = refs
	a.audioCacheQueuedSet = matcher.queued
	a.audioCacheQueuedMaxLen = matcher.maxQueuedLen
	a.audioCacheQueuedRefsAt = time.Now()
}

func (a *App) startQueuedAudioCacheRefresh() {
	a.audioCacheRefsMu.Lock()
	if a.audioCacheQueuedLoading != nil {
		a.audioCacheRefsMu.Unlock()
		return
	}
	done := make(chan struct{})
	a.audioCacheQueuedLoading = done
	a.audioCacheRefsMu.Unlock()
	started := a.tryStartBackgroundContext("audio-cache-queued-refs", func(ctx context.Context) {
		refs, err := a.scanQueuedAudioCacheReferences(ctx)
		a.audioCacheRefsMu.Lock()
		if err == nil {
			a.storeQueuedAudioCacheRefsLocked(refs)
		} else {
			// Keep the previous snapshot and defer the next refresh instead of
			// retrying in a tight loop during shutdown or storage pressure.
			a.audioCacheQueuedRefsAt = time.Now()
		}
		a.audioCacheQueuedLoading = nil
		close(done)
		a.audioCacheRefsMu.Unlock()
	})
	if !started {
		a.audioCacheRefsMu.Lock()
		if a.audioCacheQueuedLoading == done {
			a.audioCacheQueuedLoading = nil
			close(done)
		}
		a.audioCacheRefsMu.Unlock()
	}
}

func (a *App) activeAudioCacheMatcher(ctx context.Context, includeQueued bool) (cacheReferenceMatcher, error) {
	if a == nil || a.tasks == nil {
		return cacheReferenceMatcher{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var queued []string
	var set map[string]struct{}
	var maxLen int
	if includeQueued {
		// Snapshot queued rows first and active rows second so a task claimed
		// from queued to running mid-scan is observed by at least one pass.
		var err error
		queued, set, maxLen, err = a.queuedAudioCacheReferences(ctx)
		if err != nil {
			return cacheReferenceMatcher{}, err
		}
	}
	active, err := a.scanActiveAudioCacheReferences(ctx)
	if err != nil {
		return cacheReferenceMatcher{}, err
	}
	return cacheReferenceMatcher{active: active, queuedRefs: queued, queued: set, maxQueuedLen: maxLen}, nil
}

func normalizeCacheReference(value string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func removePublishedStreamStaging(dir, source, staged string) {
	base := filepath.Base(source)
	if !(strings.HasPrefix(base, "netease-") || strings.HasPrefix(base, "stream-")) || !strings.HasSuffix(base, ".flac") || staged != "scraped-"+base {
		return
	}
	audioCacheMu.Lock()
	defer audioCacheMu.Unlock()
	_ = os.Remove(filepath.Join(dir, base))
	_ = os.Remove(filepath.Join(dir, staged))
}
