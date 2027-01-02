package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
	"github.com/wsdbb72/MusicOps/native/core/internal/qbittorrent"
	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

var audioExtensions = map[string]bool{
	"flac": true, "mp3": true, "wav": true, "aac": true, "alac": true, "aiff": true, "m4a": true,
	"ogg": true, "opus": true, "ape": true, "wv": true, "wma": true, "mka": true, "dsf": true, "dff": true,
}

func (a *App) reindexLibrary(w http.ResponseWriter, r *http.Request) {
	root := a.libraryDir()
	added, kept, pruned, err := a.indexLibraryTreePaced(r.Context(), root, nil)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE", "error": "没有可索引的音乐库目录"})
		return
	}
	checkpointWarning := ""
	if cpErr := a.recordLibraryReindex(root); cpErr != nil {
		checkpointWarning = scrub(cpErr.Error())
	}
	reconciled := a.reconcileLibrarySatisfiedRootsContext(r.Context(), a.now(), nil)
	resp := map[string]any{"ok": true, "added": added, "kept": kept, "deleted_files": pruned, "reconciled_failures": reconciled, "note": "已完成增量索引；只清理磁盘上已不存在的旧元数据映射，不删除音乐文件，也不把缺少的文件说成已下载。"}
	if checkpointWarning != "" {
		resp["checkpoint_warning"] = checkpointWarning
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) indexLibraryTree(ctx context.Context, root string) (added, kept, pruned int, err error) {
	return a.indexLibraryTreeWithProgress(ctx, root, nil)
}

func (a *App) indexLibraryTreeWithProgress(ctx context.Context, root string, progress func(int, string)) (added, kept, pruned int, err error) {
	return a.indexLibraryTreeWithDelay(ctx, root, progress, 0)
}

// indexLibraryTreePaced keeps a mechanical library usable while the periodic
// consistency pass runs. Directory enumeration is the expensive part on a
// large HDD, so the automatic path intentionally spends a few milliseconds
// between files instead of allowing thousands of metadata operations per
// second.
func (a *App) indexLibraryTreePaced(ctx context.Context, root string, progress func(int, string)) (added, kept, pruned int, err error) {
	return a.indexLibraryTreeWithDelay(ctx, root, progress, libraryAutomationReindexFileDelay)
}

func (a *App) indexLibraryTreeWithDelay(ctx context.Context, root string, progress func(int, string), fileDelay time.Duration) (added, kept, pruned int, err error) {
	info, err := os.Stat(root)
	if err != nil {
		return 0, 0, 0, err
	}
	if !info.IsDir() {
		return 0, 0, 0, fs.ErrInvalid
	}
	if progress != nil {
		progress(0, "正在读取现有索引")
	}
	// Presence is reconciled by the WalkDir below. Loading the catalogue with
	// List here statted every file before this function could emit one progress
	// update, which made a 75k-track library appear frozen for minutes. Keep the
	// stored metadata snapshot and compare it only when the walk reaches that
	// path.
	existing, err := audiorelease.ListIndexed(a.engine)
	if err != nil {
		return 0, 0, 0, err
	}
	seen := map[string]bool{}
	seenPaths := map[string]bool{}
	presentPaths := map[string]bool{}
	byID := make(map[string]audiorelease.Entry, len(existing))
	byPath := make(map[string][]audiorelease.Entry, len(existing))
	for _, entry := range existing {
		seen[entry.RequestID] = true
		byID[entry.RequestID] = entry
		if entry.FilePresent {
			path := filepath.Clean(a.entryFilePath(entry))
			key := strings.ToLower(path)
			seenPaths[key] = true
			byPath[key] = append(byPath[key], entry)
		}
	}
	const indexBatchSize = 128
	checked := 0
	hadPermissionSkip := false
	batch := make([]audiorelease.Existing, 0, indexBatchSize)
	digestBatch := make([]string, 0, indexBatchSize)
	flushDigestBatch := func() error {
		if len(digestBatch) == 0 {
			return nil
		}
		if _, err := audiorelease.RefreshPathDigests(a.engine, digestBatch); err != nil {
			// 批量刷新若因个别文件并发改动或陈旧记录冲突失败，自动降级逐文件刷新，避免中断整库增量索引
			for _, p := range digestBatch {
				_, _ = audiorelease.RefreshPathDigests(a.engine, []string{p})
			}
		}
		digestBatch = digestBatch[:0]
		return nil
	}
	flush := func() error {
		wrote, err := audiorelease.IndexSnapshots(a.engine, batch)
		if err != nil {
			return err
		}
		added += wrote
		kept += len(batch) - wrote
		batch = batch[:0]
		return nil
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if skipLibraryWalkError(root, path, walkErr) {
				if errors.Is(walkErr, fs.ErrPermission) {
					hadPermissionSkip = true
				}
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			if shouldSkipLibraryDir(root, path, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		if !audioExtensions[ext] {
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		checked++
		if progress != nil && checked%250 == 0 {
			progress(checked, path)
		}
		if fileDelay > 0 {
			timer := time.NewTimer(fileDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		abs, err := filepath.Abs(path)
		if err != nil || abs != filepath.Clean(abs) {
			return nil
		}
		track := trackNumberFromName(filepath.Base(path))
		requestID := libraryFileID(abs)
		currentInfo, infoErr := entry.Info()
		if infoErr != nil {
			// 单个文件在扫描期间消失或无权限读取时跳过该文件，避免中止整库增量索引与剪枝。
			if errors.Is(infoErr, fs.ErrNotExist) {
				return nil
			}
			if errors.Is(infoErr, fs.ErrPermission) {
				hadPermissionSkip = true
				return nil
			}
			return nil
		}
		presentPaths[strings.ToLower(filepath.Clean(path))] = true
		metadataChanged := false
		if prior, ok := byID[requestID]; ok && prior.SHA256 == "" {
			metadataChanged = !prior.IndexedStatMatches(currentInfo.Size(), currentInfo.ModTime().UnixNano())
		}
		pathKey := strings.ToLower(filepath.Clean(abs))
		digestChanged := false
		for _, prior := range byPath[pathKey] {
			if prior.SHA256 != "" && prior.HasIndexedStat() && !prior.IndexedStatMatches(currentInfo.Size(), currentInfo.ModTime().UnixNano()) {
				digestChanged = true
				break
			}
		}
		if digestChanged {
			digestBatch = append(digestBatch, abs)
			if len(digestBatch) == indexBatchSize {
				if err := flushDigestBatch(); err != nil {
					return err
				}
			}
			kept++
			return nil
		}
		if !metadataChanged && (seen[requestID] || seenPaths[pathKey]) {
			kept++
			return nil
		}
		batch = append(batch, audiorelease.Existing{
			RequestID: requestID, RootID: libraryRootID(filepath.Dir(abs)), Track: track,
			Path: abs, Library: root, Format: ext, SourceName: "reindex", MetadataOnly: true,
		})
		if len(batch) == indexBatchSize {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if err == nil {
		err = flushDigestBatch()
	}
	if err == nil && !hadPermissionSkip {
		if progress != nil {
			progress(checked, "正在清理已不存在的索引")
		}
		pruned, err = audiorelease.PruneMissingIndexedPaths(a.engine, filepath.Clean(root), presentPaths)
	}
	if err == nil && progress != nil {
		progress(checked, "索引完成")
	}
	if err == nil {
		a.invalidatePlaylistLibraryCache()
	}
	return added, kept, pruned, err
}

// skipLibraryWalkError keeps optional/system directories such as a root-owned
// thumbnail cache from aborting an otherwise healthy 75k-track library scan.
// Vanishing files are also transient, not proof that the whole root is invalid.
func skipLibraryWalkError(root, path string, err error) bool {
	if filepath.Clean(path) == filepath.Clean(root) {
		return false
	}
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)
}

func (a *App) libraryGaps(w http.ResponseWriter, _ *http.Request) {
	entries, err := audiorelease.List(a.engine)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE"})
		return
	}
	type album struct {
		Root    string `json:"root_id"`
		Tracks  []int  `json:"tracks"`
		Missing []int  `json:"missing"`
	}
	byRoot := map[string]map[int]bool{}
	for _, entry := range entries {
		if byRoot[entry.RootID] == nil {
			byRoot[entry.RootID] = map[int]bool{}
		}
		if entry.Track > 0 {
			byRoot[entry.RootID][entry.Track] = true
		}
	}
	var albums []album
	for root, tracks := range byRoot {
		maxTrack := 0
		var present []int
		for track := range tracks {
			present = append(present, track)
			if track > maxTrack {
				maxTrack = track
			}
		}
		sort.Ints(present)
		var missing []int
		for track := 1; track <= maxTrack; track++ {
			if !tracks[track] {
				missing = append(missing, track)
			}
		}
		if len(missing) > 0 {
			albums = append(albums, album{Root: root, Tracks: present, Missing: missing})
		}
	}
	sort.Slice(albums, func(i, j int) bool { return albums[i].Root < albums[j].Root })
	if albums == nil {
		albums = []album{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "albums": albums, "note": "这里只列出编号缺口，还没有下载。"})
}

func (a *App) libraryWorkflow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scene     string   `json:"scene"`
		Root      string   `json:"root_id"`
		Label     string   `json:"label"`
		Path      string   `json:"path"`
		Paths     []string `json:"paths"`
		Confirmed bool     `json:"confirmed"`
		Key       string   `json:"key,omitempty"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	// Workflow creation and dedupe share this lock. The duplicate merge holds
	// it across its path recheck and every move, so a filesystem path cannot be
	// accepted by a new upgrade/expand task and quarantined moments later.
	a.duplicateMu.Lock()
	defer a.duplicateMu.Unlock()
	switch body.Scene {
	case "fill", "upgrade", "expand":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	rawPaths := []string{}
	if strings.TrimSpace(body.Path) != "" {
		rawPaths = append(rawPaths, body.Path)
	}
	rawPaths = append(rawPaths, body.Paths...)
	chosen := []string{}
	seen := map[string]bool{}
	for _, raw := range rawPaths {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		resolved, err := a.resolveLibraryPath(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": fmt.Sprintf("请选择音乐库里的文件: %s", raw), "path": raw})
			return
		}
		resolved, err = resolveInDir(a.libraryDir(), resolved)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": fmt.Sprintf("请选择音乐库里的文件: %s", raw), "path": raw})
			return
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || info.IsDir() {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": fmt.Sprintf("本地文件不存在: %s", resolved), "path": resolved})
			return
		}
		chosen = append(chosen, resolved)
	}
	if !body.Confirmed {
		files, total, offset, pageErr := a.libraryFilePage(0, 20)
		if pageErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE", "error": pageErr.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "started": false, "downloaded": false, "imported": false,
			"files": files, "total": total, "offset": offset, "paths": chosen,
			"note": "请逐页勾选曲目并确认。这一步尚未下载、尚未入库。",
		})
		return
	}
	if len(chosen) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "请先逐首确认，再进入下载", "downloaded": false})
		return
	}
	if len(chosen) > 32 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "TOO_MANY_TRACKS"})
		return
	}
	tracks := make([]localWorkflowTrack, 0, len(chosen))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	autoSettings, _ := a.loadLibraryAutomationSettings()
	hiResUpgradeEnabled := autoSettings.upgradeHiResEnabled()
	for _, path := range chosen {
		var track localWorkflowTrack
		var err error
		if body.Scene == "upgrade" {
			track, err = probeLocalWorkflowTrackForRepair(ctx, path)
		} else {
			track, err = probeLocalWorkflowTrack(ctx, path)
		}
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "LOCAL_IDENTITY_UNAVAILABLE", "error": fmt.Sprintf("无法读取本地音频 %s: %v", path, err), "path": path})
			return
		}
		if len(tracks) > 0 {
			albumMismatch := normalizeKey(track.Album) != normalizeKey(tracks[0].Album)
			artistMismatch := !artistnorm.Same(track.Artist, tracks[0].Artist)
			dirMismatch := body.Scene == "expand" && !samePath(filepath.Dir(track.Path), filepath.Dir(tracks[0].Path))
			if albumMismatch || dirMismatch || body.Scene != "expand" && artistMismatch {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "MIXED_ALBUM", "error": "请选择同一目录中的同一专辑文件"})
				return
			}
		}
		if body.Scene == "upgrade" && !localTrackUpgradeEligible(track, hiResUpgradeEnabled) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "QUALITY_NOT_PROVEN", "error": fmt.Sprintf("此入口只处理有损转无损，或在开启「16-bit 追升 Hi-Res」时升级低于 Hi-Res 的无损 FLAC；已是 Hi-Res 或无法证明音质时不动文件: %s", path), "path": path})
			return
		}
		tracks = append(tracks, track)
	}
	first := tracks[0]
	expectedArtist := first.Artist
	albumArtist := first.AlbumArtist
	if body.Scene == "expand" {
		if albumArtist == "" {
			if folderArtist, _, _, ok := localWorkflowIdentityFromPathInRoot(a.libraryDir(), first.Path); ok {
				albumArtist = strings.TrimSpace(folderArtist)
			}
		}
		if albumArtist != "" {
			expectedArtist = albumArtist
		}
	}
	if albumArtist == "" {
		albumArtist = expectedArtist
	}
	label := expectedArtist + " — " + first.Album
	id := libraryFileID(body.Scene + "|" + label + "|" + strconv.FormatInt(a.now().UnixNano(), 10))
	var existing *workflow.Job
	if strings.TrimSpace(body.Key) != "" {
		var lookupErr error
		id, existing, lookupErr = a.automationWorkflowID(body.Scene, strings.TrimSpace(body.Key))
		if lookupErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "JOBS_UNAVAILABLE"})
			return
		}
	}
	if existing != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "started": false, "job_id": id, "scene": body.Scene, "path": chosen[0], "paths": chosen,
			"downloaded": false, "imported": false,
			"note": "这项自动任务仍在运行、待核对或已经完成，未重复创建。",
		})
		return
	}
	settings, _ := a.loadDownloadSettings()
	plan := SearchPlan{RootJobID: id, Scene: body.Scene, Query: expectedArtist + " " + first.Album, ExpectedTitle: first.Album, ExpectedArtist: expectedArtist, AlbumArtist: albumArtist, PlaylistTrack: first.Title, ExpectedDuration: int(first.Duration + 0.5), Budget: settings.TokenBudget, StreamingEnabled: true, LibraryTracks: tracks}
	if body.Scene == "upgrade" {
		hiRes := hiResUpgradeEnabled
		plan.UpgradeHiRes = &hiRes
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	priority := 1
	if value, ok := r.Context().Value(automationWorkflowPriorityKey{}).(int); ok && value > 0 {
		priority = value
	}
	_, err = a.flows.Start(id, workflow.Start{
		JobID: id, BatchID: id, Scene: body.Scene, Stage: "snapshotting", Label: truncateUTF8Bytes(label, 500), Priority: priority, Payload: raw, NowNS: a.now().UnixNano(),
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "没有创建任务，也没有下载"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok": true, "started": true, "job_id": id, "scene": body.Scene, "path": chosen[0], "paths": chosen,
		"downloaded": false, "imported": false,
		"note": "已逐首确认并进入检索。下载仍受令牌规则约束，这一步尚未下载、尚未入库。",
	})
}

func (a *App) completeMetadata(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path           string `json:"path"`
		Artist         string `json:"artist"`
		Album          string `json:"album"`
		Title          string `json:"title"`
		CatalogBaseURL string `json:"catalog_base_url"`
		LyricsBaseURL  string `json:"lyrics_base_url"`
		CoverBaseURL   string `json:"cover_base_url"`
		CoverMode      string `json:"cover_mode"`
		// Overwrite lets the caller replace a field whose current value
		// differs from the catalogue. Without it a difference is reported as
		// a conflict and the curated value stays (F10: 冲突默认不覆盖).
		// Genre follows the same rule, so a file that already says
		// "Chinese Rock" is not silently rewritten to "Rock".
		Overwrite bool `json:"overwrite"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	path, err := a.resolveLibraryPath(body.Path)
	if err != nil || !strings.EqualFold(filepath.Ext(path), ".flac") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	// The file supplies what the caller left empty and the real duration the
	// catalogue comparison needs. A hardcoded duration made the 3-second
	// match fail for every real track (P1-15).
	current, err := flactags.ReadFile(path)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "TAG_READ_FAILED", "written": false, "error": err.Error()})
		return
	}
	duration, ok := flacDuration(current.StreamInfo)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "AUDIO_UNREADABLE", "written": false, "note": "读不到音频时长，无法与目录核对；文件没有改。"})
		return
	}
	artist := strings.TrimSpace(body.Artist)
	if artist == "" {
		artist = strings.TrimSpace(firstNonEmpty(current.Artist, strings.Join(current.Artists, " / ")))
	}
	album := strings.TrimSpace(body.Album)
	if album == "" {
		album = strings.TrimSpace(current.Album)
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		title = strings.TrimSpace(current.Title)
	}
	if artist == "" || album == "" || title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "written": false, "error": "艺人、专辑、曲名至少要从文件标签或请求里得到一项"})
		return
	}
	client := catalogClient
	if trimmed := strings.TrimSpace(body.CatalogBaseURL); trimmed != "" {
		base, baseErr := a.catalogOverrideBase(trimmed)
		if baseErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": baseErr.Error()})
			return
		}
		client = musicbrainz.NewClient()
		client.BaseURL = base
	}
	lookup, err := identifyCatalogLookup(r.Context(), client, a.engine, catalogIdentifyRequest{
		Artist: artist, Album: album, Title: title,
		Tracks: []catalogTrackRequest{{Title: title, Artists: []string{artist}, Duration: &duration}},
	}, catalogBudget, catalogTTL)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "CATALOG_UNAVAILABLE", "written": false})
		return
	}
	confirmed := false
	for _, result := range lookup.Results {
		if result.IdentityConfirmed && result.Status == "confirmed" {
			confirmed = true
		}
	}
	if !confirmed {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written": false, "note": "目录没有确认这首曲目，标签和文件都没有改。"})
		return
	}
	view := lookup.MusicBrainz
	if view == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written": false, "note": "目录只返回了检索摘要，没有可写的发行详情；标签和文件都没有改。"})
		return
	}
	track, found := matchCatalogTrack(view, title, duration)
	if !found {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written": false, "note": "目录确认了发行，但没有找到对应曲目；标签和文件都没有改。"})
		return
	}
	desired := desiredTags(view, track)
	// 尽力而为地补齐专辑/歌手简介：已有的字段照常走“保留/覆盖”决策。
	for key, values := range a.scrapeDescriptionTags(r.Context(), artist, album, view.ArtistIDs) {
		if _, exists := desired[key]; !exists {
			desired[key] = values
		}
	}
	updates, completion := planTagWrite(current, desired, body.Overwrite)
	lyrics, cover, err := a.fetchArtworkContextWithDuration(r.Context(), body.LyricsBaseURL, body.CoverBaseURL, artist, album, title, int64(duration*1000))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "ARTWORK_UNAVAILABLE", "written": false, "note": "歌词或封面没有读到，文件没有改。"})
		return
	}
	// An existing .lrc counts as existing lyrics: Roon, Plex and Navidrome read
	// the sidecar, so replacing it while the overwrite flag is off would
	// silently swap out the user's own file. Embedded tag and sidecar are
	// tracked separately so a missing tag never authorizes replacing a usable
	// sidecar, and a field lock is checked directly from the guard so it also
	// protects the sidecar when the embedded tag is already usable.
	lyricsFieldLocked := false
	for _, field := range a.guardFor(filepath.Dir(path)).Fields {
		if strings.EqualFold(strings.TrimSpace(field), "lyrics") {
			lyricsFieldLocked = true
			break
		}
	}
	effectiveLyricsTitle := title
	if lrc.IsInstrumentalTitle(track.Title) {
		effectiveLyricsTitle = track.Title
	}
	isInstrumental := lrc.IsInstrumentalTitle(effectiveLyricsTitle)
	lyrics = lrc.NormalizeLyricsForTrack(lyrics, effectiveLyricsTitle)
	existingLyrics := firstUsableLyrics(current.Raw["LYRICS"])
	wantLyricsTag, wantLyricsSidecar := false, false
	lyricsSidecarText := ""
	if !lyricsFieldLocked {
		if isInstrumental {
			// 纯音乐无论原来无歌词、占位还是错配人声歌词，都统一规范为固定两行。
			if !embeddedHasExactInstrumentalLyrics(current.Raw["LYRICS"]) {
				wantLyricsTag = true
				updates["LYRICS"] = []string{lrc.InstrumentalLyricsText}
				completion.Written = append(completion.Written, "lyrics")
			}
			lyricsSidecarText = lrc.InstrumentalLyricsText
			if body.Overwrite || !sidecarHasExactInstrumentalLyrics(path) {
				wantLyricsSidecar = true
			}
		} else {
			if lyricsTextUsable(lyrics) {
				if body.Overwrite || !embeddedLyricsUsable(current.Raw["LYRICS"]) {
					wantLyricsTag = true
					updates["LYRICS"] = []string{lrc.NormalizeLyricsForTrack(lyrics, effectiveLyricsTitle)}
					completion.Written = append(completion.Written, "lyrics")
				} else {
					completion.Kept = append(completion.Kept, tagConflict{Field: "lyrics", Current: "已有歌词", Catalog: "目录歌词"})
				}
			}
			switch {
			case wantLyricsTag:
				lyricsSidecarText = lyrics
			case existingLyrics != "":
				lyricsSidecarText = existingLyrics
			case lyricsTextUsable(lyrics):
				lyricsSidecarText = lyrics
			}
			if lyricsSidecarText != "" && (body.Overwrite || !hasLyricsSidecar(path)) {
				wantLyricsSidecar = true
			}
		}
	}
	// A locked field is the user's own decision: it wins over both the
	// catalog and the overwrite flag, and is reported instead of applied.
	updates, lockedFields := a.applyFieldLocks(filepath.Dir(path), updates)
	if len(lockedFields) > 0 {
		locked := map[string]bool{}
		for _, field := range lockedFields {
			locked[field] = true
			if strings.EqualFold(field, "lyrics") {
				lyricsFieldLocked = true
				wantLyricsTag = false
			}
		}
		written := completion.Written[:0]
		for _, name := range completion.Written {
			if !locked[name] {
				written = append(written, name)
			}
		}
		completion.Written = written
	}
	if lyricsFieldLocked {
		wantLyricsTag = false
		wantLyricsSidecar = false
		lyricsSidecarText = ""
		if isInstrumental || lyricsTextUsable(lyrics) || existingLyrics != "" {
			found := false
			for _, field := range lockedFields {
				if strings.EqualFold(strings.TrimSpace(field), "lyrics") {
					found = true
					break
				}
			}
			if !found {
				lockedFields = append(lockedFields, "lyrics")
			}
		}
	}
	// Nothing to write and no cover to add: leave the audio byte-identical.
	// A track that already carries lyrics in its tag but has no sidecar still
	// gets the .lrc, because Roon/Plex/Navidrome read the file, not the tag.
	if len(updates) == 0 && cover == nil {
		note := "标签已经和目录一致，没有改动文件。"
		sidecarWritten := false
		if wantLyricsSidecar && lyricsSidecarText != "" {
			if writeLyricsSidecar(path, lyricsSidecarText) == nil {
				sidecarWritten = true
				note += "已按标签内容补写同名 lrc（Roon / Plex / Navidrome 读文件）。"
			}
		}
		if len(lockedFields) > 0 {
			note = "这些字段已锁定，没有改动：" + strings.Join(lockedFields, "、") + "。"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "written": sidecarWritten, "path": path,
			"written_fields": []string{}, "kept_fields": completion.Kept, "unchanged_fields": completion.Unchanged,
			"locked_fields": lockedFields, "lyrics_sidecar": sidecarWritten,
			"catalog": catalogTagSummary(view), "note": note,
		})
		return
	}
	settings, _ := a.loadLyricsSettings()
	mode := coverWriteMode(body.CoverMode, settings)
	if len(updates) > 0 || cover != nil {
		if err := checkNotHardlinked(path); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "HARDLINK_EDIT_FORBIDDEN", "written": false, "error": err.Error()})
			return
		}
	}
	backup, err := backupFile(path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "TAG_UNAVAILABLE", "written": false})
		return
	}
	sidecar := strings.TrimSuffix(path, filepath.Ext(path)) + ".jpg"
	sidecarPaths := []string{}
	if wantLyricsSidecar {
		sidecarPaths = append(sidecarPaths, lyricsSidecarPath(path), path+".lrc")
	}
	if cover != nil {
		sidecarPaths = append(sidecarPaths, sidecar)
	}
	sidecars, snapshotErr := snapshotFiles(sidecarPaths...)
	if snapshotErr != nil {
		_ = os.Remove(backup)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "TAG_UNAVAILABLE", "written": false, "error": snapshotErr.Error()})
		return
	}
	rollback := func(cause error) (bool, error) {
		audioRestored, resultErr := restoreBackupOnFailure(path, backup, cause)
		if sidecarErr := restoreFileSnapshots(sidecars); sidecarErr != nil {
			return false, errors.Join(resultErr, sidecarErr)
		}
		return audioRestored, resultErr
	}
	// A cover-only completion must not rewrite the comment block.
	if len(updates) > 0 {
		if err = writeFLACTags(path, updates); err != nil {
			restored, resultErr := rollback(err)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "TAG_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
			return
		}
	}
	if cover != nil {
		updated, readErr := os.ReadFile(path)
		if readErr != nil {
			restored, resultErr := rollback(readErr)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "COVER_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
			return
		}
		embedded, embedErr := flactags.EmbedFrontCover(updated, cover)
		if embedErr != nil || !bytes.Equal(flactags.FrontCover(embedded), cover) {
			if embedErr == nil {
				embedErr = errors.New("front cover readback mismatch")
			}
			restored, resultErr := rollback(embedErr)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "COVER_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
			return
		}
		if err = replaceFileAtomically(path, embedded, 0); err != nil {
			restored, resultErr := rollback(err)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "COVER_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
			return
		}
	}
	// 只有缺失的副本才自动补齐；已有可读 sidecar 在未勾选覆盖时保留原文件，
	// 只有覆盖请求或占位/损坏 sidecar 的修复路径才替换它。
	lyricsSidecarWritten := false
	if wantLyricsSidecar {
		if err := writeLyricsSidecar(path, lyricsSidecarText); err != nil {
			restored, resultErr := rollback(err)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "LYRICS_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
			return
		}
		lyricsSidecarWritten = true
	}
	// Sidecar selection is applied only after every operation that can fail
	// on the audio. The jpg write itself is atomic, so a failed write leaves
	// the previous sidecar untouched while the audio backup is restored.
	if cover != nil {
		if mode == "sidecar" {
			if err := replaceFileAtomically(sidecar, cover, 0o600); err != nil {
				restored, resultErr := rollback(err)
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "COVER_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
				return
			}
		} else {
			if err := os.Remove(sidecar); err != nil && !os.IsNotExist(err) {
				restored, resultErr := rollback(err)
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "COVER_WRITE_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
				return
			}
		}
	}
	if err := a.refreshPublishedDigests(path); err != nil {
		restored, resultErr := rollback(err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "RELEASE_REFRESH_FAILED", "written": false, "restored": restored, "error": resultErr.Error()})
		return
	}
	_ = os.Remove(backup)
	_ = commitFileSnapshots(sidecars)
	written := []string{}
	if len(completion.Written) > 0 {
		written = append(written, "标签 "+strings.Join(completion.Written, "、"))
	}
	if lyricsSidecarWritten {
		written = append(written, "同名 lrc")
	}
	if cover != nil {
		written = append(written, "内嵌封面")
		if mode == "sidecar" {
			written = append(written, "同名 jpg")
		}
	}
	note := "已写入 " + strings.Join(written, "、")
	if len(completion.Kept) > 0 {
		note += "；有 " + strconv.Itoa(len(completion.Kept)) + " 个字段与目录不同，已保留原值（勾选覆盖后重试）"
	}
	for _, kept := range completion.Kept {
		if kept.Field == "genre" {
			note += "。分类保留为「" + kept.Current + "」，目录建议「" + kept.Catalog + "」"
		}
	}
	note += "。写之前有备份，失败会恢复原文件。这不是下载。"
	if len(lockedFields) > 0 {
		note += "。已锁定、没有改动：" + strings.Join(lockedFields, "、")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "written": true, "path": path, "lyrics": lyrics != "", "lyrics_sidecar": lyricsSidecarWritten, "cover": cover != nil,
		"cover_mode": mode, "embedded_cover": cover != nil,
		"written_fields": completion.Written, "kept_fields": completion.Kept, "unchanged_fields": completion.Unchanged,
		"locked_fields": lockedFields, "catalog": catalogTagSummary(view), "note": note,
	})
}

// flacDuration derives the exact duration from STREAMINFO. FLAC always carries
// both fields, so a zero means the file is not a usable FLAC.
func flacDuration(info flactags.StreamInfo) (float64, bool) {
	if info.SampleRate == 0 || info.TotalSamples == 0 {
		return 0, false
	}
	return float64(info.TotalSamples) / float64(info.SampleRate), true
}

// matchCatalogTrack finds the catalogue row the local file was matched to. The
// identity check already proved a title+duration match exists; this picks the
// closest duration so a release with two same-titled recordings writes the
// right track number.
func matchCatalogTrack(view *catalogReleaseView, title string, duration float64) (catalogReleaseTrack, bool) {
	want := foldTagText(title)
	pool := []catalogReleaseTrack{}
	for _, track := range view.Tracks {
		if foldTagText(track.Title) == want {
			pool = append(pool, track)
		}
	}
	if len(pool) == 0 {
		for _, track := range view.Tracks {
			if track.Duration > 0 && absFloat(track.Duration-duration) <= 3 {
				pool = append(pool, track)
			}
		}
	}
	if len(pool) == 0 {
		return catalogReleaseTrack{}, false
	}
	best := pool[0]
	for _, track := range pool[1:] {
		if track.Duration > 0 && absFloat(track.Duration-duration) < absFloat(best.Duration-duration) {
			best = track
		}
	}
	return best, true
}

func matchCatalogTrackForResult(view *catalogReleaseView, title string, duration float64, confirmed bool) (catalogReleaseTrack, bool) {
	if confirmed {
		return matchCatalogTrack(view, title, duration)
	}
	want := foldTagText(title)
	pool := []catalogReleaseTrack{}
	for _, track := range view.Tracks {
		if foldTagText(track.Title) == want {
			pool = append(pool, track)
		}
	}
	if len(pool) == 0 {
		return catalogReleaseTrack{}, false
	}
	best := pool[0]
	for _, track := range pool[1:] {
		if track.Duration > 0 && absFloat(track.Duration-duration) < absFloat(best.Duration-duration) {
			best = track
		}
	}
	return best, true
}

func absFloat(value float64) float64 {
	if value < 0 {
		return -value
	}
	return value
}

// desiredTags is the catalogue answer for one file. Only fields the catalogue
// actually carries are included: an absent value never clears a tag.
func desiredTags(view *catalogReleaseView, track catalogReleaseTrack) map[string][]string {
	desired := map[string][]string{}
	if view.Title != "" {
		desired["ALBUM"] = []string{view.Title}
	}
	if view.AlbumArtist != "" {
		if primary := primaryAlbumArtistValue(view.AlbumArtist); primary != "" {
			desired["ALBUMARTIST"] = canonicalArtistValues([]string{primary})
		}
	}
	if view.Date != "" {
		desired["DATE"] = []string{view.Date}
	}
	if len(view.Genres) > 0 {
		// One classification tag: the most-voted genre. The full list is
		// still reported in the response so a caller can choose another,
		// and the remaining catalogue genres go into STYLE instead of
		// silently disappearing.
		desired["GENRE"] = []string{view.Genres[0]}
		if len(view.Genres) > 1 {
			desired["STYLE"] = append([]string(nil), view.Genres[1:]...)
		}
	}
	if mbid := strings.TrimPrefix(view.ReleaseID, "mbid:"); mbid != "" {
		desired["MUSICBRAINZ_RELEASEID"] = []string{mbid}
	}
	if view.ReleaseGroupID != "" {
		desired["MUSICBRAINZ_RELEASEGROUPID"] = []string{view.ReleaseGroupID}
	}
	if len(view.ArtistIDs) > 0 {
		desired["MUSICBRAINZ_ARTISTID"] = append([]string(nil), view.ArtistIDs...)
	}
	if track.RecordingMBID != "" {
		desired["MUSICBRAINZ_TRACKID"] = []string{track.RecordingMBID}
	}
	if track.Title != "" {
		desired["TITLE"] = []string{track.Title}
	}
	if len(track.Artists) > 0 {
		if artists := canonicalArtistValues(track.Artists); len(artists) > 0 {
			desired["ARTIST"] = []string{artistDisplayCredit(artists)}
			if len(artists) > 1 {
				desired["ARTISTS"] = artists
				desired["ALBUMARTISTS"] = append([]string(nil), artists...)
			}
		}
	}
	if track.Position > 0 {
		desired["TRACKNUMBER"] = []string{strconv.Itoa(track.Position)}
	}
	if track.Disc > 0 && (track.Disc > 1 || multiDisc(view)) {
		desired["DISCNUMBER"] = []string{strconv.Itoa(track.Disc)}
	}
	// 最详尽刮削字段：只在目录真正提供值时写入，空值绝不生成标签或清空旧值。
	if v := strings.TrimSpace(view.OriginalDate); v != "" {
		desired["ORIGINALDATE"] = []string{v}
	}
	if v := strings.TrimSpace(view.Label); v != "" {
		desired["LABEL"] = []string{v}
	}
	if v := strings.TrimSpace(view.CatalogNumber); v != "" {
		desired["CATALOGNUMBER"] = []string{v}
	}
	if v := strings.TrimSpace(view.Barcode); v != "" {
		desired["BARCODE"] = []string{v}
	}
	if v := strings.TrimSpace(track.ISRC); v != "" {
		desired["ISRC"] = []string{v}
	}
	if v := strings.TrimSpace(view.Mood); v != "" {
		desired["MOOD"] = []string{v}
	}
	if v := strings.TrimSpace(view.AlbumDescription); v != "" {
		desired["DESCRIPTION"] = []string{lrc.AppendMusicOpsTextAttribution(v)}
	}
	if v := strings.TrimSpace(view.ArtistBio); v != "" {
		desired["ARTISTDESCRIPTION"] = []string{lrc.AppendMusicOpsTextAttribution(v)}
	}
	if v := strings.TrimSpace(view.Comment); v != "" {
		desired["COMMENT"] = []string{v}
	}
	if len(track.Artists) > 1 {
		// 合作/多艺人信用明确写入 CREDITS 作为演职员记录。
		desired["CREDITS"] = append([]string(nil), canonicalArtistValues(track.Artists)...)
	}
	return desired
}

func multiDisc(view *catalogReleaseView) bool {
	maxDisc := 0
	for _, track := range view.Tracks {
		if track.Disc > maxDisc {
			maxDisc = track.Disc
		}
	}
	return maxDisc > 1
}

// tagConflict is one field the catalogue disagrees with. It is reported, not
// silently overwritten.
type tagConflict struct {
	Field   string `json:"field"`
	Current string `json:"current"`
	Catalog string `json:"catalog"`
}

type metadataCompletion struct {
	Written   []string
	Kept      []tagConflict
	Unchanged []string
}

// planTagWrite compares every desired field with the file current value.
// Missing -> write; equal -> unchanged; different -> kept unless the caller
// asked to overwrite. A field the catalogue does not carry is absent from
// desired and stays untouched, so a write never deletes a tag.
func planTagWrite(current *flactags.Tags, desired map[string][]string, overwrite bool) (map[string][]string, metadataCompletion) {
	updates := map[string][]string{}
	result := metadataCompletion{Written: []string{}, Kept: []tagConflict{}, Unchanged: []string{}}
	keys := make([]string, 0, len(desired))
	for key := range desired {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		want := desired[key]
		if allTagValuesGarbage(key, want) {
			continue
		}
		have := current.Raw[key]
		switch {
		case allTagValuesGarbage(key, have):
			updates[key] = want
			result.Written = append(result.Written, strings.ToLower(key))
		case sameTagValue(key, have, want):
			if artistTagNeedsCanonicalRewrite(key, have, want) {
				updates[key] = want
				result.Written = append(result.Written, strings.ToLower(key))
			} else {
				result.Unchanged = append(result.Unchanged, strings.ToLower(key))
			}
		case overwrite:
			updates[key] = want
			result.Written = append(result.Written, strings.ToLower(key))
		default:
			result.Kept = append(result.Kept, tagConflict{Field: strings.ToLower(key), Current: strings.Join(have, " / "), Catalog: strings.Join(want, " / ")})
		}
	}
	return updates, result
}

func canonicalArtistValues(values []string) []string {
	// 目录/外部来源偶尔把多位歌手拼成一个值（"A、B" / "A / B" /
	// "A feat. B"）；先按统一分隔符拆成单艺人再规范化，避免写出
	// 一个包含分隔符的伪歌手。
	split := normalizedArtistValues(values)
	out := make([]string, 0, len(split))
	for _, value := range split {
		if canonical := artistnorm.Canonical(value); canonical != "" {
			out = append(out, canonical)
		}
	}
	return out
}

func artistTagNeedsCanonicalRewrite(key string, have, want []string) bool {
	if key != "ARTIST" && key != "ALBUMARTIST" {
		return false
	}
	if len(have) != len(want) {
		return false
	}
	for i := range have {
		if artistnorm.Canonical(have[i]) != artistnorm.Canonical(want[i]) {
			return false
		}
		if have[i] != want[i] {
			return true
		}
	}
	return false
}

// sameTagValue compares one field. A track/disc "3/12" equals "3"; text
// comparison ignores case, fullwidth forms and surrounding spaces.
func sameTagValue(key string, have, want []string) bool {
	if key == "TRACKNUMBER" || key == "DISCNUMBER" {
		if len(have) != 1 || len(want) != 1 {
			return false
		}
		number := leadingNumber(want[0])
		return number > 0 && leadingNumber(have[0]) == number
	}
	if len(have) != len(want) {
		return false
	}
	for i := range have {
		if key == "ARTIST" || key == "ALBUMARTIST" {
			if !artistnorm.Same(have[i], want[i]) {
				return false
			}
			continue
		}
		if foldTagText(have[i]) != foldTagText(want[i]) {
			return false
		}
	}
	return true
}

func leadingNumber(value string) int {
	if i := strings.IndexByte(value, '/'); i >= 0 {
		value = value[:i]
	}
	number, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0
	}
	return number
}

// foldTagText is the comparison form for tag text: fullwidth ASCII folded to
// ASCII, case folded, whitespace collapsed.
func foldTagText(value string) string {
	folded := textnorm.Fold(value)
	// Consumers that strip decorative punctuation (playlist match keys and
	// NetEase alternate-title comparison) look for the single ellipsis rune.
	// Fold expands it to three periods, so restore that spelling here.
	return strings.ReplaceAll(folded, "...", "…")
}

func catalogTagSummary(view *catalogReleaseView) map[string]any {
	return map[string]any{
		"release_id": view.ReleaseID, "title": view.Title, "album_artist": view.AlbumArtist,
		"date": view.Date, "genres": view.Genres,
	}
}

func coverWriteMode(requested string, settings lyricsSettings) string {
	mode := strings.TrimSpace(requested)
	if mode == "" {
		mode = strings.TrimSpace(settings.WriteMode)
	}
	if mode == "embedded" {
		return "embedded"
	}
	return "sidecar"
}

func (a *App) compilationPreview(w http.ResponseWriter, _ *http.Request) {
	moves, err := a.compilationMoves(false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "moves": moves, "applied": false, "note": "只预览，没有移动文件。"})
}

func (a *App) compilationMerge(w http.ResponseWriter, _ *http.Request) {
	moves, err := a.compilationMoves(true)
	if err != nil {
		a.invalidatePlaylistLibraryCache()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "MERGE_FAILED", "error": "合并没有完成，已回滚已移动文件；回执见 app/library/compilation-last：" + err.Error()})
		return
	}
	a.invalidatePlaylistLibraryCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "moves": moves, "applied": true})
}

type compilationMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (a *App) compilationMoves(apply bool) ([]compilationMove, error) {
	if apply {
		// 与 duplicateMerge / duplicateRestore 共用同一把库文件移动锁，避免
		// 并发整理把同一文件隔离/重命名到错误路径。
		a.duplicateMu.Lock()
		defer a.duplicateMu.Unlock()
	}
	root := a.libraryDir()
	var moves []compilationMove
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if shouldSkipLibraryDir(root, path, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		if !audioExtensions[ext] {
			return nil
		}
		parent := filepath.Base(filepath.Dir(path))
		if !strings.Contains(parent, "合辑") && !strings.EqualFold(parent, "Various Artists") && !strings.EqualFold(parent, "VA") {
			return nil
		}
		if strings.Contains(path, string(filepath.Separator)+"Compilations"+string(filepath.Separator)) {
			return nil
		}
		dest := filepath.Join(root, "Compilations", parent, filepath.Base(path))
		if dest == path {
			return nil
		}
		moves = append(moves, compilationMove{From: path, To: dest})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !apply {
		if moves == nil {
			moves = []compilationMove{}
		}
		return moves, nil
	}
	entries, err := audiorelease.List(a.engine)
	if err != nil {
		return nil, err
	}
	recordsByPath := map[string][]audiorelease.Entry{}
	for _, entry := range entries {
		if entry.FilePresent {
			recordsByPath[filepath.Clean(a.entryFilePath(entry))] = append(recordsByPath[filepath.Clean(a.entryFilePath(entry))], entry)
		}
	}
	defer a.invalidatePlaylistLibraryCache()
	type compilationStep struct {
		move    compilationMove
		files   []compilationMove
		matched []audiorelease.Entry
	}
	writeReceipt := func(recorded []compilationMove, rolledBack bool, failure string) {
		if recorded == nil {
			recorded = []compilationMove{}
		}
		payload := map[string]any{"moves": recorded, "rolled_back": rolledBack, "at": time.Now().UTC().Format(time.RFC3339)}
		if failure != "" {
			payload["error"] = failure
		}
		encoded, err := json.Marshal(payload)
		if err == nil {
			_ = a.casSaveJSON([]byte("app/library/compilation-last"), encoded)
		}
	}
	completed := []compilationStep{}
	completedMoves := []compilationMove{}
	rollbackCompleted := func() error {
		var rollbackErr error
		for i := len(completed) - 1; i >= 0; i-- {
			step := completed[i]
			// 先把文件移回原路径，Relocate 会校验新路径上的摘要。
			if filesErr := rollbackCompilationFiles(step.files); filesErr != nil {
				rollbackErr = errors.Join(rollbackErr, filesErr)
			}
			for j := len(step.matched) - 1; j >= 0; j-- {
				if relocErr := audiorelease.Relocate(a.engine, step.matched[j].RequestID, step.move.From); relocErr != nil {
					rollbackErr = errors.Join(rollbackErr, relocErr)
				}
			}
		}
		return rollbackErr
	}
	for _, move := range moves {
		matched := recordsByPath[filepath.Clean(move.From)]
		failStep := func(cause error, currentFiles []compilationMove) ([]compilationMove, error) {
			if len(currentFiles) > 0 {
				if rollbackErr := rollbackCompilationFiles(currentFiles); rollbackErr != nil {
					cause = errors.Join(cause, rollbackErr)
				}
			}
			rollbackErr := rollbackCompleted()
			if rollbackErr != nil {
				cause = errors.Join(cause, fmt.Errorf("回滚已移动文件失败: %w", rollbackErr))
			}
			writeReceipt(completedMoves, rollbackErr == nil, cause.Error())
			return nil, cause
		}
		if err := os.MkdirAll(filepath.Dir(move.To), 0o700); err != nil {
			return failStep(err, nil)
		}
		files := []compilationMove{move}
		targets := sidecarCandidates(move.To)
		for j, source := range sidecarCandidates(move.From) {
			_, err := os.Lstat(source)
			if err == nil {
				files = append(files, compilationMove{From: source, To: targets[j]})
			} else if !errors.Is(err, os.ErrNotExist) {
				return failStep(err, nil)
			}
		}
		for _, file := range files {
			if _, err := os.Lstat(file.To); !errors.Is(err, os.ErrNotExist) {
				if err == nil {
					err = &os.PathError{Op: "rename", Path: file.To, Err: os.ErrExist}
				}
				return failStep(err, nil)
			}
		}
		for j, file := range files {
			if err := os.Rename(file.From, file.To); err != nil {
				return failStep(err, files[:j])
			}
		}
		relocated := make([]string, 0, len(matched))
		for _, entry := range matched {
			if err := audiorelease.Relocate(a.engine, entry.RequestID, move.To); err != nil {
				// 先把当前文件移回原路径，再把已更新的记录 Relocate 回原路径。
				err = errors.Join(err, rollbackCompilationFiles(files))
				for j := len(relocated) - 1; j >= 0; j-- {
					err = errors.Join(err, audiorelease.Relocate(a.engine, relocated[j], move.From))
				}
				rollbackErr := rollbackCompleted()
				if rollbackErr != nil {
					err = errors.Join(err, fmt.Errorf("回滚已移动文件失败: %w", rollbackErr))
				}
				writeReceipt(completedMoves, rollbackErr == nil, err.Error())
				return nil, err
			}
			relocated = append(relocated, entry.RequestID)
		}
		completed = append(completed, compilationStep{move: move, files: files, matched: matched})
		completedMoves = append(completedMoves, move)
	}
	if moves == nil {
		moves = []compilationMove{}
	}
	writeReceipt(moves, false, "")
	return moves, nil
}

func rollbackCompilationFiles(files []compilationMove) error {
	var rollbackErr error
	for i := len(files) - 1; i >= 0; i-- {
		rollbackErr = errors.Join(rollbackErr, os.Rename(files[i].To, files[i].From))
	}
	return rollbackErr
}

// automationWorkflowID preserves the stable idempotency key while allowing
// a new attempt after a terminal failure. A root marked completed can still
// own a failed search/process descendant, so the whole durable child chain is
// inspected instead of trusting only the root's stage.
func (a *App) automationWorkflowID(scene, key string) (string, *workflow.Job, error) {
	seed := scene + "|automation-policy-" + strconv.Itoa(libraryAutomationPolicyVersion) + "|" + key
	candidate := libraryFileID(seed)
	current, err := a.flows.Job(candidate)
	if err != nil {
		return "", nil, err
	}
	for attempt := 0; attempt < 32; attempt++ {
		if current == nil {
			return candidate, nil, nil
		}
		latest, retry, err := maintenanceRetryPoint(*current, a.flows.Job)
		if err != nil {
			return "", nil, err
		}
		if !retry || maintenanceSkippedCoolingDown(latest, a.now()) {
			return candidate, current, nil
		}
		candidate = libraryFileID(seed + "|retry|" + latest.ID + "|" + strconv.FormatInt(latest.UpdatedNS, 10))
		current, err = a.flows.Job(candidate)
		if err != nil {
			return "", nil, err
		}
	}
	return "", nil, errors.New("自动维护任务重试链异常")
}

func maintenanceSkippedCoolingDown(job workflow.Job, now time.Time) bool {
	if job.Stage != "skipped" || job.UpdatedNS <= 0 || now.IsZero() {
		return false
	}
	return now.Before(time.Unix(0, job.UpdatedNS).Add(libraryAutomationSkippedRetry))
}

// maintenanceRetryPoint walks the durable search/processing links. Any live
// or reviewable descendant keeps the task deduplicated. Only a fully settled
// chain containing a failed/cancelled/skipped edge is retryable.
func maintenanceRetryPoint(root workflow.Job, lookup func(string) (*workflow.Job, error)) (workflow.Job, bool, error) {
	queue := []string{root.ID}
	seen := map[string]bool{}
	var latestFailure workflow.Job
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == "" || seen[id] || len(seen) >= 64 {
			continue
		}
		seen[id] = true
		job, err := lookup(id)
		if err != nil {
			return root, false, err
		}
		if job == nil {
			// A broken durable reference is not proof that replay is safe.
			return root, false, nil
		}
		switch job.Stage {
		case "completed":
			for _, child := range []string{job.SearchJobID, job.ProcessingJobID} {
				if child != "" {
					queue = append(queue, child)
				}
			}
		case "failed", "cancelled", "skipped":
			if latestFailure.ID == "" || job.UpdatedNS >= latestFailure.UpdatedNS {
				latestFailure = *job
			}
		default:
			// Active stages and needs_review both need the existing workflow.
			return *job, false, nil
		}
	}
	if latestFailure.ID == "" {
		return root, false, nil
	}
	return latestFailure, true, nil
}

func libraryFileID(value string) string {
	sum := sha256.Sum256([]byte(value))
	return "lib-" + hex.EncodeToString(sum[:8])
}

func libraryRootID(dir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return "alb-" + hex.EncodeToString(sum[:8])
}

func trackNumberFromName(name string) int {
	digits := 0
	value := 0
	for _, r := range name {
		if r < '0' || r > '9' {
			break
		}
		digits++
		value = value*10 + int(r-'0')
		if digits > 3 {
			return 1
		}
	}
	if value < 1 || value > 999 {
		return 1
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (a *App) libraryFiles(w http.ResponseWriter, r *http.Request) {
	offset, limit := 0, 20
	if r != nil {
		if value, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && value > 0 {
			offset = value
		}
		if value, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && value > 0 && value <= 100 {
			limit = value
		}
	}
	files, total, offset, err := a.libraryFilePage(offset, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "files": files, "total": total, "offset": offset, "downloaded": false})
}

func (a *App) libraryFilePage(offset, limit int) ([]string, int, int, error) {
	root := a.libraryDir()
	a.libraryFilesMu.Lock()
	if a.libraryFilesCached && a.libraryFilesRoot == root && a.now().Sub(a.libraryFilesAt) < playlistLibraryCacheTTL {
		files := a.libraryFilesCache
		a.libraryFilesMu.Unlock()
		return sliceLibraryFilePage(files, offset, limit)
	}
	a.libraryFilesMu.Unlock()
	files := []string{}
	if entries, err := audiorelease.ListIndexed(a.engine); err == nil {
		seen := map[string]bool{}
		for _, row := range entries {
			if !strings.EqualFold(filepath.Clean(row.LibraryDir), filepath.Clean(root)) {
				continue
			}
			path := filepath.Join(root, filepath.FromSlash(row.File))
			if !seen[path] {
				seen[path] = true
				files = append(files, path)
			}
		}
	}
	if len(files) == 0 {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if skipLibraryWalkError(root, path, walkErr) {
					return nil
				}
				return walkErr
			}
			if entry.IsDir() {
				if shouldSkipLibraryDir(root, path, entry.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
			if !audioExtensions[ext] {
				return nil
			}
			files = append(files, path)
			return nil
		}); err != nil {
			return nil, 0, offset, err
		}
	}
	sort.Strings(files)
	a.libraryFilesMu.Lock()
	a.libraryFilesRoot = root
	a.libraryFilesAt = a.now()
	a.libraryFilesCache = files
	a.libraryFilesCached = true
	a.libraryFilesMu.Unlock()
	return sliceLibraryFilePage(files, offset, limit)
}

func sliceLibraryFilePage(files []string, offset, limit int) ([]string, int, int, error) {
	if offset > len(files) {
		offset = len(files)
	}
	if limit <= 0 {
		limit = 20
	}
	end := offset + limit
	if end > len(files) {
		end = len(files)
	}
	return append([]string(nil), files[offset:end]...), len(files), offset, nil
}

// fetchArtwork reads the lyrics and the cover for one track from the lyrics
// service. An explicit address in the request overrides the saved service for
// this call; both go through the same origin rules and send the saved
// authorization value only when the address comes from the settings.
func (a *App) fetchArtwork(lyricsBase, coverBase, artist, album, title string) (string, []byte, error) {
	return a.fetchArtworkContext(context.Background(), lyricsBase, coverBase, artist, album, title)
}

// fetchArtworkContext is the same read with a caller-supplied deadline: the
// batch path bounds each file so one slow service cannot hold the request.
func (a *App) fetchArtworkContext(ctx context.Context, lyricsBase, coverBase, artist, album, title string) (string, []byte, error) {
	return a.fetchArtworkContextWithDuration(ctx, lyricsBase, coverBase, artist, album, title, 0)
}

// fetchArtworkContextWithDuration 与 fetchArtworkContext 相同，但把本地曲目时长
// 传入翻译前的版本校验（LrcApi / 网易云现成双语歌词优先，未通过则回退 AI）。
func (a *App) fetchArtworkContextWithDuration(ctx context.Context, lyricsBase, coverBase, artist, album, title string, durationMS int64) (string, []byte, error) {
	lyricsTarget, coverTarget, err := a.artworkTargets(lyricsBase, coverBase)
	if err != nil {
		return "", nil, err
	}
	query := url.Values{"artist": {artist}, "title": {title}, "album": {album}}
	var (
		lyrics    string
		lyricsErr error
		cover     []byte
		coverErr  error
	)
	instrumental := lrc.IsInstrumentalTitle(title)
	if instrumental {
		lyrics = lrc.InstrumentalLyricsText
	}
	// 歌词与封面请求彼此独立，并发执行以减少 RTT；且主歌词服务偶发失败时不阻断
	// 封面抓取与 LRCLIB 兜底，仅当最终两者均无结果时返回原始服务错误。
	var wg sync.WaitGroup
	if !instrumental && lyricsTarget.configured() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, found, reqErr := artworkGET(ctx, lyricsTarget, query)
			if reqErr != nil {
				lyricsErr = reqErr
				return
			}
			if found {
				lyrics = parseLyricsBody(body)
			}
		}()
	}
	if coverTarget.configured() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, found, reqErr := artworkGET(ctx, coverTarget, query)
			if reqErr != nil {
				coverErr = reqErr
				return
			}
			// A missing cover is often represented by an HTML or text placeholder.
			// Keep the valid lyrics, omit the unusable cover, and reserve service
			// errors for actual HTTP/network failures so one absent image cannot
			// flood the whole-library maintenance report.
			if found && imageBytes(body) {
				cover = body
			}
		}()
	}
	wg.Wait()
	// 当配置的封面服务未找到结果或偶发报错且非本机回环 mock 测试环境时，回退至苹果/Deezer 公开目录封面。
	if len(cover) == 0 && ctx.Err() == nil && coverTarget.configured() && strings.TrimSpace(coverBase) == "" && !loopbackURL(coverTarget.URL) {
		cover = a.fallbackExternalCoverBytes(ctx, artist, title)
	}
	if !instrumental {
		// 仅在歌词主服务没有把上下文取消、且允许回退时尝试 LRCLIB 补全。
		if ctx.Err() == nil && (lyricsErr == nil || !loopbackURL(lyricsTarget.URL)) {
			lyrics = a.cleanFetchedLyrics(ctx, artist, album, title, lyrics)
		}
	}
	// 若主歌词服务或封面服务报错且对应目标未通过外部兜底取得结果，按原语义返回错误（不写残缺结果）。
	if lyricsErr != nil && (loopbackURL(lyricsTarget.URL) || strings.TrimSpace(lyrics) == "") {
		return "", nil, lyricsErr
	}
	if coverErr != nil && (loopbackURL(coverTarget.URL) || len(cover) == 0) {
		return "", nil, coverErr
	}
	// 纯音乐/器乐固定写入两行；旧占位也在这里统一迁移，跳过无谓的 AI 翻译。
	normalized := lrc.NormalizeLyricsForTrack(lyrics, title)
	if normalized != lrc.InstrumentalLyricsText {
		lyrics = a.translateLyricsForScrapeWithDuration(ctx, lyrics, artist, album, title, durationMS)
		normalized = lrc.NormalizeLyricsForTrack(lyrics, title)
	}
	// 统一署名：这条漏斗是所有歌词抓取的必经之路，后续 sidecar / 内嵌写盘
	// 再走各自的幂等追加也不会重复。
	lyrics = normalized
	return lyrics, cover, nil
}

func (a *App) fallbackExternalCoverBytes(ctx context.Context, artist, title string) []byte {
	artists := splitPlaylistArtists(artist)
	if len(artists) == 0 && strings.TrimSpace(artist) != "" {
		artists = []string{strings.TrimSpace(artist)}
	}
	if strings.TrimSpace(title) == "" || len(artists) == 0 {
		return nil
	}
	// DurationMS 有意留空（未知）：downloadBestCover 只在双方时长均已知时按时长过滤，
	// 标题与艺人仍保持严格匹配。填入 0 代表未知时长，不因 DurationMS<=0 拒绝回退。
	song := &neteaseSong{Name: strings.TrimSpace(title), Artists: artists, DurationMS: 0}
	fallbackCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if cover, err := a.appleOriginalCoverBytes(fallbackCtx, song); err == nil && imageBytes(cover) {
		return cover
	}
	if cover, err := a.deezerOriginalCoverBytes(fallbackCtx, song); err == nil && imageBytes(cover) {
		return cover
	}
	return nil
}

const maxCoverPixels = 25_000_000

func imageBytes(body []byte) bool {
	if len(body) < 32 || len(body) > 10_000_000 {
		return false
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || config.Width < 100 || config.Height < 100 || config.Width > 12_000 || config.Height > 12_000 {
		return false
	}
	if int64(config.Width)*int64(config.Height) > maxCoverPixels {
		return false
	}
	// Decode the complete image, not only its header. A truncated HTTP body can
	// still contain a valid JPEG/PNG signature and previously reached the tag;
	// that produced covers cut off halfway through the file.
	_, _, err = image.Decode(bytes.NewReader(body))
	return err == nil
}

// catalogBaseEnv 是可选的服务端白名单环境变量（多个地址用逗号分隔），
// 用于允许 WebUI 将 catalog_base_url 指向已配置的本机 MusicBrainz 服务。
const catalogBaseEnv = "MUSICOPS_CATALOG_BASE_URL"

// normalizeCatalogBaseURL 规范化目录根地址：不能带凭据、查询、fragment 或路径；
// HTTP 仅允许本机回环或本机/内网服务，公网地址必须使用 HTTPS。
func normalizeCatalogBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Opaque != "" {
		return "", errors.New("目录地址无效：须为包含主机名的 HTTP(S) 根地址")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("目录地址不得包含凭据、查询参数或 fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", errors.New("目录地址只填服务根地址，不带路径")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("目录地址仅支持 http 或 https")
	}
	host := parsed.Hostname()
	if host == "" {
		return "", errors.New("目录地址缺少主机名")
	}
	normalized := scheme + "://" + strings.ToLower(parsed.Host)
	if scheme == "http" && !loopbackURL(normalized) && !qbittorrent.LocalServiceHost(host) {
		return "", errors.New("目录地址使用 HTTP 时仅允许本机或内网服务，公网地址须使用 HTTPS")
	}
	return normalized, nil
}

// configuredCatalogBases 返回服务端显式配置的本地 MusicBrainz 白名单：
// 设置项 app/settings/library 的 catalog_base_url 与 MUSICOPS_CATALOG_BASE_URL。
func (a *App) configuredCatalogBases() []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(raw string) {
		normalized, err := normalizeCatalogBaseURL(raw)
		if err != nil || normalized == "" || seen[normalized] {
			return
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	if a != nil && a.engine != nil {
		if settings, err := a.loadLibrarySettings(); err == nil {
			add(settings.CatalogBaseURL)
		}
	}
	for _, part := range strings.Split(os.Getenv(catalogBaseEnv), ",") {
		add(part)
	}
	return out
}

// effectiveCatalogBaseURL returns the configured local MusicBrainz origin (saved
// setting first, then the first valid environment entry) for the WebUI field.
func (a *App) effectiveCatalogBaseURL() string {
	if a != nil && a.engine != nil {
		if settings, err := a.loadLibrarySettings(); err == nil {
			if normalized, err := normalizeCatalogBaseURL(settings.CatalogBaseURL); err == nil && normalized != "" {
				return normalized
			}
		}
	}
	for _, part := range strings.Split(os.Getenv(catalogBaseEnv), ",") {
		if normalized, err := normalizeCatalogBaseURL(part); err == nil && normalized != "" {
			return normalized
		}
	}
	return ""
}

// catalogOverrideBase 校验请求体里的 catalog_base_url 覆盖。只有服务端已配置
// 的白名单地址（或测试 App 的 loopback seam）才允许；未配置或地址不一致时返回
// 明确中文错误，由调用方写入响应 error 字段，不再静默 400。
func (a *App) catalogOverrideBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	normalized, err := normalizeCatalogBaseURL(raw)
	if err != nil {
		return "", err
	}
	if a != nil && a.allowCatalogLoopbackOverride && loopbackURL(normalized) {
		return normalized, nil
	}
	if a != nil {
		for _, allowed := range a.configuredCatalogBases() {
			if normalized == allowed {
				return normalized, nil
			}
		}
	}
	return "", fmt.Errorf("目录地址未被允许：请留空使用官方 MusicBrainz，或先在「设置 → 音乐库」保存同一个本机 MusicBrainz 地址（也可用环境变量 %s 配置白名单）", catalogBaseEnv)
}

func loopbackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.Opaque != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
