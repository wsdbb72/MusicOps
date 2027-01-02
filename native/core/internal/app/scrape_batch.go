// Batch re-scrape (F10). One call identifies every selected album once and
// writes the catalogue's own fields into each track's FLAC tags. It is the
// batch counterpart of the single-file completion and deliberately narrower:
// tags only, never lyrics or covers. Artwork is a per-file decision and stays
// on the single-file path.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/ioprio"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
)

const (
	// scrapeBatchMaxFiles bounds one call: every album costs one or two
	// MusicBrainz requests at 1 req/s, so a bigger batch belongs in a
	// background job, not in one HTTP request.
	scrapeBatchMaxFiles = 200
	// scrapeBatchMaxAlbums bounds the lookups independently: 200 files from
	// 200 albums would take minutes, 200 files from 12 albums takes seconds.
	scrapeBatchMaxAlbums = 12
	// scrapeArtworkMaxFiles bounds a batch that also fetches lyrics and
	// covers: two extra reads per file, each with its own deadline.
	scrapeArtworkMaxFiles = 30
	// Artwork reads are independent per track. A small worker pool keeps a
	// large library from spending hours waiting on two serial HTTP calls at a
	// time while still avoiding an unbounded request burst.
	scrapeArtworkWorkers = 6
	// 批量刮削摘要失败列表上限，以及为文件损坏/读写致命错误保留的固定槽位数，
	// 避免大量普通跳过项把真正的坏文件错误淹没。
	scrapeSummaryMaxErrors  = 20
	scrapeSummaryFatalSlots = 8
)

func isScrapeFatalCode(code string) bool {
	switch code {
	case "TAG_READ_FAILED", "AUDIO_UNREADABLE", "FILE_CORRUPTED",
		"TAG_WRITE_FAILED", "COVER_WRITE_FAILED", "LYRICS_WRITE_FAILED",
		"RELEASE_REFRESH_FAILED", "PANIC_RECOVERED":
		return true
	default:
		return false
	}
}

func safeReadFLACTags(path string) (tags *flactags.Tags, err error) {
	defer func() {
		if r := recover(); r != nil {
			tags = nil
			err = fmt.Errorf("flac decode panic: %v", r)
		}
	}()
	return flactags.ReadFile(path)
}

func collectScrapeFailureSummary(files []scrapeFileResult, maxItems, reservedFatal int) (summary []scrapeFileResult, fatal []scrapeFileResult, totalFatal int) {
	if maxItems <= 0 {
		return []scrapeFileResult{}, []scrapeFileResult{}, 0
	}
	if reservedFatal < 0 {
		reservedFatal = 0
	}
	if reservedFatal > maxItems {
		reservedFatal = maxItems
	}
	allFatal := make([]scrapeFileResult, 0)
	allOther := make([]scrapeFileResult, 0)
	for _, f := range files {
		if f.Status != "failed" && f.Status != "skipped" {
			continue
		}
		if isScrapeFatalCode(f.Code) {
			allFatal = append(allFatal, f)
		} else {
			allOther = append(allOther, f)
		}
	}
	totalFatal = len(allFatal)
	fatalKeep := len(allFatal)
	if fatalKeep > maxItems {
		fatalKeep = maxItems
	}
	fatal = make([]scrapeFileResult, fatalKeep)
	copy(fatal, allFatal[:fatalKeep])

	// 先保留至少 reservedFatal 个致命错误槽位，再用其余跳过/非致命失败填补剩余额度，
	// 若仍有空余则继续补充剩余致命错误。
	guaranteedFatal := len(allFatal)
	if guaranteedFatal > reservedFatal {
		guaranteedFatal = reservedFatal
	}
	summary = make([]scrapeFileResult, 0, maxItems)
	summary = append(summary, allFatal[:guaranteedFatal]...)
	remainingSlots := maxItems - len(summary)
	otherTake := len(allOther)
	if otherTake > remainingSlots {
		otherTake = remainingSlots
	}
	summary = append(summary, allOther[:otherTake]...)
	remainingSlots = maxItems - len(summary)
	if remainingSlots > 0 && len(allFatal) > guaranteedFatal {
		extraFatal := allFatal[guaranteedFatal:]
		if len(extraFatal) > remainingSlots {
			extraFatal = extraFatal[:remainingSlots]
		}
		summary = append(summary, extraFatal...)
	}
	return summary, fatal, totalFatal
}

type scrapeArtworkLookup struct {
	Path, Artist, Album, Title string
	DurationMS                 int64
}

type scrapeArtworkData struct {
	Lyrics string
	Cover  []byte
	Err    error
}

// fetchScrapeArtworkBatch reads artwork independently of catalogue identity.
// This matters when MusicBrainz cannot confirm a release: the existing tags can
// still identify a usable LrcApi result, and dropping that result would make a
// selective metadata outage look like missing artwork.
func (a *App) fetchScrapeArtworkBatch(ctx context.Context, requests []scrapeArtworkLookup) map[string]scrapeArtworkData {
	out := make(map[string]scrapeArtworkData, len(requests))
	if len(requests) == 0 {
		return out
	}
	jobs := make(chan scrapeArtworkLookup)
	results := make(chan struct {
		path string
		data scrapeArtworkData
	}, len(requests))
	workers := scrapeArtworkWorkers
	if len(requests) < workers {
		workers = len(requests)
	}
	var group sync.WaitGroup
	for i := 0; i < workers; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			restore := ioprio.LowerBackground()
			defer restore()
			for request := range jobs {
				requestCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				lyrics, cover, err := a.fetchArtworkContextWithDuration(requestCtx, "", "", request.Artist, request.Album, request.Title, request.DurationMS)
				cancel()
				results <- struct {
					path string
					data scrapeArtworkData
				}{path: request.Path, data: scrapeArtworkData{Lyrics: lyrics, Cover: cover, Err: err}}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, request := range requests {
			select {
			case <-ctx.Done():
				return
			case jobs <- request:
			}
		}
	}()
	go func() {
		group.Wait()
		close(results)
	}()
	for result := range results {
		out[result.path] = result.data
	}
	for _, request := range requests {
		if _, ok := out[request.Path]; !ok {
			out[request.Path] = scrapeArtworkData{Err: ctx.Err()}
		}
	}
	return out
}

// writeScrapeArtworkSidecars is the no-catalogue fallback used by the batch
// scraper. It never changes the audio stream, so an unconfirmed release can
// still receive its independently verified .lrc and .jpg sidecars.
func (a *App) writeScrapeArtworkSidecars(path string, data scrapeArtworkData, overwrite bool) (bool, bool, error) {
	_, _, inferredTitle := scrapeIdentityFromPath(path)
	return a.writeScrapeArtworkSidecarsForTitle(path, inferredTitle, data, overwrite)
}

func (a *App) writeScrapeArtworkSidecarsForTitle(path, title string, data scrapeArtworkData, overwrite bool) (bool, bool, error) {
	if data.Err != nil {
		return false, false, data.Err
	}
	coverPath := strings.TrimSuffix(path, filepath.Ext(path)) + ".jpg"
	guard := a.guardFor(filepath.Dir(path))
	lyricsLocked := false
	for _, field := range guard.Fields {
		if strings.EqualFold(strings.TrimSpace(field), "lyrics") {
			lyricsLocked = true
			break
		}
	}
	normalizedLyrics := lrc.NormalizeLyricsForTrack(data.Lyrics, title)
	isInstrumental := lrc.IsInstrumentalTitle(title)
	wantLyrics := false
	if !lyricsLocked {
		if isInstrumental {
			// 纯音乐无论原来无歌词、占位还是错配人声歌词，都统一规范为固定两行。
			wantLyrics = overwrite || !sidecarHasExactInstrumentalLyrics(path)
		} else {
			wantLyrics = lyricsTextUsable(normalizedLyrics) && (overwrite || !hasLyricsSidecar(path))
		}
	}
	wantCover := validCoverBytes(data.Cover)
	if wantCover {
		wantCover = overwrite || (!validCoverSidecar(coverPath) && !folderHasValidCover(filepath.Dir(path)))
	}
	if !wantLyrics && !wantCover {
		return false, false, nil
	}
	sidecars, snapshotErr := snapshotFiles(lyricsSidecarPath(path), path+".lrc", coverPath)
	if snapshotErr != nil {
		return false, false, snapshotErr
	}
	rollback := func(cause error) (bool, bool, error) {
		return false, false, errors.Join(cause, restoreFileSnapshots(sidecars))
	}
	lyricsWritten, coverWritten := false, false
	if wantLyrics {
		if err := writeLyricsSidecar(path, normalizedLyrics); err != nil {
			return rollback(err)
		}
		lyricsWritten = true
	}
	if wantCover {
		if err := writeAutomationSidecar(coverPath, data.Cover); err != nil {
			return rollback(err)
		}
		coverWritten = true
	}
	_ = commitFileSnapshots(sidecars)
	return lyricsWritten, coverWritten, nil
}

type scrapeBatchRequest struct {
	Paths          []string `json:"paths"`
	CatalogBaseURL string   `json:"catalog_base_url"`
	Overwrite      bool     `json:"overwrite"`
	DryRun         bool     `json:"dry_run"`
	// WithArtwork also fetches lyrics and the cover from the saved lyrics
	// service. It is off by default and capped: each file costs two extra
	// HTTP reads, so a batch that turns it on is deliberately smaller.
	WithArtwork bool `json:"with_artwork"`
}

// scrapeFileResult is one file's outcome. Status is one of written, planned,
// unchanged, skipped, failed.
type scrapeFileResult struct {
	Path            string        `json:"path"`
	Status          string        `json:"status"`
	Code            string        `json:"code,omitempty"`
	Note            string        `json:"note,omitempty"`
	WrittenFields   []string      `json:"written_fields,omitempty"`
	KeptFields      []tagConflict `json:"kept_fields,omitempty"`
	UnchangedFields []string      `json:"unchanged_fields,omitempty"`
	LockedFields    []string      `json:"locked_fields,omitempty"`
	Lyrics          bool          `json:"lyrics,omitempty"`
	LyricsSidecar   bool          `json:"lyrics_sidecar,omitempty"`
	Cover           bool          `json:"cover,omitempty"`
	ArtworkPlanned  bool          `json:"artwork_planned,omitempty"`
}

type scrapeEntry struct {
	apiPath  string
	full     string
	tags     *flactags.Tags
	duration float64
	artist   string
	album    string
	title    string
}

type scrapeAlbumGroup struct {
	artist, album string
	entries       []scrapeEntry
}

func (a *App) scrapeDedupeKey(raw string) string {
	key := filepath.Clean(raw)
	if a != nil && a.engine != nil {
		if full, err := a.resolveLibraryPath(raw); err == nil {
			key = filepath.Clean(full)
			if resolved, evalErr := filepath.EvalSymlinks(key); evalErr == nil {
				key = filepath.Clean(resolved)
			}
		}
	}
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

// scrapeLibrary is POST /v1/library/scrape.
func (a *App) scrapeLibrary(w http.ResponseWriter, r *http.Request) {
	var body scrapeBatchRequest
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	paths := []string{}
	seen := map[string]bool{}
	for _, raw := range body.Paths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		dedupeKey := a.scrapeDedupeKey(raw)
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true
		paths = append(paths, raw)
	}
	if len(paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "请先勾选要刮削的曲目"})
		return
	}
	if len(paths) > scrapeBatchMaxFiles {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "BATCH_TOO_LARGE", "error": "一次最多刮削 200 首，请分批勾选"})
		return
	}
	if body.WithArtwork && len(paths) > scrapeArtworkMaxFiles {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "ARTWORK_BATCH_TOO_LARGE", "error": "同时取歌词和封面时一次最多 30 首，请分批勾选"})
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
	results := map[string]*scrapeFileResult{}
	genericPaths := []string{}
	genericRaw := map[string]string{}
	ordered := make([]string, 0, len(paths))
	groups := []*scrapeAlbumGroup{}
	index := map[string]*scrapeAlbumGroup{}
	for _, raw := range paths {
		ordered = append(ordered, raw)
		result := &scrapeFileResult{Path: raw}
		results[raw] = result
		full, err := a.resolveLibraryPath(raw)
		if err != nil {
			result.Status, result.Code, result.Note = "skipped", "UNSUPPORTED", "只处理音乐库里的音频文件"
			continue
		}
		if !strings.EqualFold(filepath.Ext(full), ".flac") {
			genericPaths = append(genericPaths, full)
			genericRaw[full] = raw
			continue
		}
		tags, err := safeReadFLACTags(full)
		if err != nil {
			result.Status, result.Code, result.Note = "skipped", "TAG_READ_FAILED", "标签读不出来（文件可能损坏）"
			continue
		}
		duration, ok := flacDuration(tags.StreamInfo)
		if !ok {
			result.Status, result.Code, result.Note = "skipped", "AUDIO_UNREADABLE", "读不到音频时长，无法与目录核对"
			continue
		}
		artist := strings.TrimSpace(firstNonEmpty(tags.Artist, strings.Join(tags.Artists, " / ")))
		album := strings.TrimSpace(tags.Album)
		title := strings.TrimSpace(tags.Title)
		inferredArtist, inferredAlbum, inferredTitle := scrapeIdentityFromPath(full)
		artist = cleanTagOrFallback("ARTIST", artist, inferredArtist)
		album = cleanTagOrFallback("ALBUM", album, inferredAlbum)
		title = cleanTagOrFallback("TITLE", title, inferredTitle)
		if artist == "" || album == "" || title == "" {
			result.Status, result.Code, result.Note = "skipped", "NO_TAGS", "缺艺人、专辑或曲名，且路径不足以推断"
			continue
		}
		keyArtist := strings.TrimSpace(tags.AlbumArtist)
		if keyArtist == "" {
			keyArtist = artist
		}
		key := artistnorm.Key(keyArtist) + "\x00" + foldTagText(album)
		group := index[key]
		if group == nil {
			group = &scrapeAlbumGroup{artist: keyArtist, album: album}
			index[key] = group
			groups = append(groups, group)
		}
		group.entries = append(group.entries, scrapeEntry{
			apiPath: raw, full: full, tags: tags, duration: duration, artist: artist, album: album, title: title,
		})
	}
	if len(groups) > scrapeBatchMaxAlbums {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "BATCH_TOO_LARGE", "error": "一次最多刮削 12 张专辑，请分批勾选"})
		return
	}
	summary := []map[string]any{}
	genreWritten := 0
	lyricsWritten, coverWritten := 0, 0
	lyricsSettings, _ := a.loadLyricsSettings()
	coverMode := coverWriteMode("", lyricsSettings)
	for _, group := range groups {
		tracks := make([]catalogTrackRequest, 0, len(group.entries))
		for _, entry := range group.entries {
			duration := entry.duration
			tracks = append(tracks, catalogTrackRequest{Title: entry.title, Artists: []string{entry.artist}, Duration: &duration})
		}
		lookup, err := identifyCatalogLookup(r.Context(), client, a.engine, catalogIdentifyRequest{
			Artist: group.artist, Album: group.album, Tracks: tracks,
		}, catalogBudget, catalogTTL)
		if err != nil {
			if delay, backoff := catalogBackoffDelay(err); backoff {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"ok": false, "code": "CATALOG_TEMPORARILY_UNAVAILABLE",
					"retry_after_sec": int(delay / time.Second), "error": "音乐目录服务暂时不可用，未写标签",
				})
				return
			}
		}
		view := lookup.MusicBrainz
		var artworkByPath map[string]scrapeArtworkData
		if body.WithArtwork && !body.DryRun {
			requests := make([]scrapeArtworkLookup, 0, len(group.entries))
			for _, entry := range group.entries {
				requests = append(requests, scrapeArtworkLookup{Path: entry.apiPath, Artist: entry.artist, Album: entry.album, Title: entry.title, DurationMS: int64(entry.duration * 1000)})
			}
			artworkByPath = a.fetchScrapeArtworkBatch(r.Context(), requests)
		}
		applyArtworkOnly := func(code, note string) {
			for _, entry := range group.entries {
				result := results[entry.apiPath]
				result.Status, result.Code, result.Note = "failed", code, note
				if !body.WithArtwork || body.DryRun {
					continue
				}
				lyrics, cover, artErr := a.writeScrapeArtworkSidecarsForTitle(entry.full, entry.title, artworkByPath[entry.apiPath], body.Overwrite)
				if artErr != nil {
					result.Code = "ARTWORK_UNAVAILABLE"
					result.Note = note + "；歌词或封面读取失败：" + scrub(artErr.Error())
					continue
				}
				if lyrics || cover {
					result.Status = "written"
					result.Lyrics, result.LyricsSidecar, result.Cover = lyrics, lyrics, cover
					result.Note = note + "；已按现有标签补写可独立验证的歌词或封面"
					if lyrics {
						lyricsWritten++
					}
					if cover {
						coverWritten++
					}
				}
			}
		}
		if err != nil {
			applyArtworkOnly("CATALOG_UNAVAILABLE", "目录查询失败")
			summary = append(summary, map[string]any{"artist": group.artist, "album": group.album, "confirmed": false, "note": "目录查询失败"})
			continue
		}
		if view == nil || !hasConfirmedCatalogResult(lookup) {
			applyArtworkOnly("CATALOG_UNCONFIRMED", "目录没有确认这张专辑")
			summary = append(summary, map[string]any{"artist": group.artist, "album": group.album, "confirmed": false, "note": "目录没有确认"})
			continue
		}
		albumRow := map[string]any{
			"artist": group.artist, "album": group.album, "confirmed": true,
			"release_id": view.ReleaseID, "genres": view.Genres,
		}
		// 同一张专辑只拉取一次专辑/歌手简介，避免逐曲重复请求百科与 AI 翻译。
		groupDescriptions := a.scrapeDescriptionTags(r.Context(), group.artist, group.album, view.ArtistIDs)
		for i, entry := range group.entries {
			result := results[entry.apiPath]
			func() {
				defer func() {
					if r := recover(); r != nil {
						result.Status = "failed"
						result.Code = "FILE_CORRUPTED"
						result.Note = fmt.Sprintf("音频文件损坏或解码异常，已隔离不影响其余曲目：%v", r)
					}
				}()
				if i >= len(lookup.Results) || !lookup.Results[i].IdentityConfirmed {
					result.Status, result.Code, result.Note = "failed", "CATALOG_UNCONFIRMED", "目录没有确认这首曲目"
					return
				}
				track, found := matchCatalogTrackForResult(view, entry.title, entry.duration, true)
				if !found {
					result.Status, result.Code, result.Note = "failed", "TRACK_NOT_FOUND", "目录里没有找到对应曲目"
					return
				}
				desired := desiredTags(view, track)
				// 尽力而为地补齐专辑/歌手简介：已有的字段照常走“保留/覆盖”决策。
				for key, values := range groupDescriptions {
					if _, exists := desired[key]; !exists {
						desired[key] = values
					}
				}
				updates, completion := planTagWrite(entry.tags, desired, body.Overwrite)
				var locked []string
				updates, locked = a.applyFieldLocks(filepath.Dir(entry.full), updates)
				result.LockedFields = locked
				if len(locked) > 0 {
					isLocked := map[string]bool{}
					for _, field := range locked {
						isLocked[field] = true
					}
					written := completion.Written[:0]
					for _, name := range completion.Written {
						if !isLocked[name] {
							written = append(written, name)
						}
					}
					completion.Written = written
				}
				// Lyrics and cover are per-file reads against the saved service.
				// A dry run never fetches them: the point of a dry run is to see
				// the plan without spending requests.
				var cover []byte
				embedCover := false
				writeCoverSidecar := false
				removeCoverSidecar := false
				// lyricsText is the sidecar text; the embedded tag and the sidecar
				// are decided independently so a missing tag never replaces a usable
				// .lrc and a clean tag never authorizes replacing a user sidecar.
				lyricsText := ""
				lyricsTagWritten := false
				lyricsSidecarWritten := false
				addLocked := func(field string) {
					for _, existing := range result.LockedFields {
						if existing == field {
							return
						}
					}
					result.LockedFields = append(result.LockedFields, field)
				}
				if body.WithArtwork {
					if body.DryRun {
						result.ArtworkPlanned = true
					} else {
						art := artworkByPath[entry.apiPath]
						if art.Err != nil {
							result.Status, result.Code = "failed", "ARTWORK_UNAVAILABLE"
							result.Note = "歌词或封面没有读到，文件没有改：" + scrub(art.Err.Error())
							return
						}
						if validCoverBytes(art.Cover) {
							sidecarCoverPath := strings.TrimSuffix(entry.full, filepath.Ext(entry.full)) + ".jpg"
							hasEmbeddedCover := false
							if !body.Overwrite {
								if embeddedCover, readErr := flactags.ReadFrontCover(entry.full); readErr == nil && imageBytes(embeddedCover) {
									hasEmbeddedCover = true
								}
							}
							if body.Overwrite || !hasEmbeddedCover {
								embedCover = true
							}
							if coverMode == "sidecar" {
								if body.Overwrite || (!validCoverSidecar(sidecarCoverPath) && !folderHasValidCover(filepath.Dir(entry.full))) {
									writeCoverSidecar = true
								}
							} else if body.Overwrite || embedCover {
								removeCoverSidecar = true
							}
							if embedCover || writeCoverSidecar || removeCoverSidecar {
								cover = art.Cover
							}
						}
						effectiveTitle := entry.title
						if lrc.IsInstrumentalTitle(track.Title) {
							effectiveTitle = track.Title
						}
						isInstrumental := lrc.IsInstrumentalTitle(effectiveTitle)
						fetchedLyrics := lrc.NormalizeLyricsForTrack(art.Lyrics, effectiveTitle)
						lyricsLocked := false
						for _, field := range a.guardFor(filepath.Dir(entry.full)).Fields {
							if strings.EqualFold(strings.TrimSpace(field), "lyrics") {
								lyricsLocked = true
								break
							}
						}
						if lyricsLocked {
							if isInstrumental || lyricsTextUsable(fetchedLyrics) || embeddedLyricsUsable(entry.tags.Raw["LYRICS"]) {
								addLocked("lyrics")
							}
						} else if isInstrumental {
							// 纯音乐无论原来无歌词、占位还是错配人声歌词，内嵌与侧车都统一落为固定两行。
							wantTag := !embeddedHasExactInstrumentalLyrics(entry.tags.Raw["LYRICS"])
							if wantTag {
								updates["LYRICS"] = []string{lrc.InstrumentalLyricsText}
								completion.Written = append(completion.Written, "lyrics")
								lyricsTagWritten = true
							}
							if body.Overwrite || !sidecarHasExactInstrumentalLyrics(entry.full) {
								lyricsText = lrc.InstrumentalLyricsText
							}
							if wantTag {
								var extra []string
								updates, extra = a.applyFieldLocks(filepath.Dir(entry.full), updates)
								for _, field := range extra {
									addLocked(field)
									if field == "lyrics" {
										lyricsTagWritten = false
										lyricsText = ""
									}
								}
								if len(extra) > 0 {
									written := completion.Written[:0]
									for _, name := range completion.Written {
										if name != "lyrics" {
											written = append(written, name)
										}
									}
									completion.Written = written
								}
							}
						} else {
							existingLyrics := firstUsableLyrics(entry.tags.Raw["LYRICS"])
							wantTag := lyricsTextUsable(fetchedLyrics) && (body.Overwrite || !embeddedLyricsUsable(entry.tags.Raw["LYRICS"]))
							sidecarText := ""
							if wantTag {
								updates["LYRICS"] = []string{lrc.NormalizeLyricsForTrack(fetchedLyrics, effectiveTitle)}
								completion.Written = append(completion.Written, "lyrics")
								lyricsTagWritten = true
								sidecarText = fetchedLyrics
							} else if existingLyrics != "" {
								if lyricsTextUsable(fetchedLyrics) {
									completion.Kept = append(completion.Kept, tagConflict{Field: "lyrics", Current: "已有歌词", Catalog: "目录歌词"})
								}
								sidecarText = existingLyrics
							} else if lyricsTextUsable(fetchedLyrics) {
								sidecarText = fetchedLyrics
							}
							if sidecarText != "" && (body.Overwrite || !lyricsSidecarUsable(entry.full)) {
								lyricsText = sidecarText
							}
							if wantTag {
								// A locked lyrics field wins over the fetch, exactly as
								// it wins over the catalogue.
								var extra []string
								updates, extra = a.applyFieldLocks(filepath.Dir(entry.full), updates)
								for _, field := range extra {
									addLocked(field)
									if field == "lyrics" {
										// The tag and sidecar are one user-visible field. A
										// lock on LYRICS must suppress both writes.
										lyricsTagWritten = false
										lyricsText = ""
									}
								}
								if len(extra) > 0 {
									written := completion.Written[:0]
									for _, name := range completion.Written {
										if name != "lyrics" {
											written = append(written, name)
										}
									}
									completion.Written = written
								}
							}
						}
					}
				}
				if body.DryRun {
					result.Status = "planned"
					result.WrittenFields = completion.Written
					result.KeptFields = completion.Kept
					result.UnchangedFields = completion.Unchanged
					if len(completion.Written) == 0 {
						result.Status = "unchanged"
					}
					return
				}
				if len(updates) == 0 && !embedCover && !writeCoverSidecar && !removeCoverSidecar && lyricsText == "" {
					result.Status, result.UnchangedFields = "unchanged", completion.Unchanged
					return
				}
				// One backup covers both writes: tags first, then the embedded
				// cover, so a failed cover leaves the original file in place.
				backup := ""
				// 无论封面最终是否写 sidecar，内嵌封面都会改写音频容器，
				// 因此任何会触碰音频内容的路径都必须先检查硬链接。
				if len(updates) > 0 || embedCover {
					if err := checkNotHardlinked(entry.full); err != nil {
						result.Status, result.Code, result.Note = "failed", "HARDLINK_EDIT_FORBIDDEN", "硬链接文件不能原地写标签或内嵌内容"
						return
					}
				}
				if len(updates) > 0 || embedCover {
					if backup, err = backupFile(entry.full); err != nil {
						result.Status, result.Code, result.Note = "failed", "TAG_UNAVAILABLE", "备份失败，文件没有改"
						return
					}
				}
				sidecar := strings.TrimSuffix(entry.full, filepath.Ext(entry.full)) + ".jpg"
				sidecarPaths := []string{}
				if lyricsText != "" {
					sidecarPaths = append(sidecarPaths, lyricsSidecarPath(entry.full), entry.full+".lrc")
				}
				if writeCoverSidecar || removeCoverSidecar {
					sidecarPaths = append(sidecarPaths, sidecar)
				}
				sidecars, snapshotErr := snapshotFiles(sidecarPaths...)
				if snapshotErr != nil {
					if backup != "" {
						_ = os.Remove(backup)
					}
					result.Status, result.Code, result.Note = "failed", "TAG_UNAVAILABLE", "sidecar 备份失败，文件没有改"
					return
				}
				audioWritten := false
				rollback := func(cause error) (bool, error) {
					restored := true
					resultErr := cause
					if backup != "" {
						if audioWritten {
							restored, resultErr = restoreBackupOnFailure(entry.full, backup, cause)
						} else {
							_ = os.Remove(backup)
						}
					}
					if sidecarErr := restoreFileSnapshots(sidecars); sidecarErr != nil {
						return false, errors.Join(resultErr, sidecarErr)
					}
					return restored, resultErr
				}
				fail := func(code string, cause error) {
					restored, resultErr := rollback(cause)
					result.Status, result.Code = "failed", code
					if restored {
						result.Note = "操作失败，原文件已恢复：" + resultErr.Error()
					} else {
						result.Note = "操作失败且恢复未完成；原文件备份已保留：" + resultErr.Error()
					}
				}
				if len(updates) > 0 {
					if err := writeFLACTags(entry.full, updates); err != nil {
						fail("TAG_WRITE_FAILED", err)
						return
					}
					audioWritten = true
				}
				if embedCover && cover != nil {
					updated, readErr := os.ReadFile(entry.full)
					if readErr != nil {
						fail("COVER_WRITE_FAILED", readErr)
						return
					}
					embedded, embedErr := flactags.EmbedFrontCover(updated, cover)
					if embedErr != nil || !bytes.Equal(flactags.FrontCover(embedded), cover) {
						if embedErr == nil {
							embedErr = errors.New("front cover readback mismatch")
						}
						fail("COVER_WRITE_FAILED", embedErr)
						return
					}
					if err := replaceFileAtomically(entry.full, embedded, 0); err != nil {
						fail("COVER_WRITE_FAILED", err)
						return
					}
					audioWritten = true
				}
				if lyricsText != "" {
					if err := writeLyricsSidecar(entry.full, lyricsText); err != nil {
						fail("LYRICS_WRITE_FAILED", err)
						return
					}
					lyricsSidecarWritten = true
				}
				// Apply the cover sidecar only after every operation that can fail
				// on the audio. Atomic sidecar writes preserve an existing jpg when
				// the final rename cannot commit.
				if embedCover || writeCoverSidecar || removeCoverSidecar {
					if writeCoverSidecar {
						if err := replaceFileAtomically(sidecar, cover, 0o600); err != nil {
							fail("COVER_WRITE_FAILED", err)
							return
						}
					} else if removeCoverSidecar {
						if err := os.Remove(sidecar); err != nil && !os.IsNotExist(err) {
							fail("COVER_WRITE_FAILED", err)
							return
						}
					}
					result.Cover = true
					coverWritten++
				}
				if len(updates) > 0 || audioWritten || lyricsSidecarWritten {
					if err := a.refreshPublishedDigests(entry.full); err != nil {
						fail("RELEASE_REFRESH_FAILED", err)
						return
					}
				}
				if backup != "" {
					_ = os.Remove(backup)
				}
				_ = commitFileSnapshots(sidecars)
				result.Status = "written"
				result.WrittenFields = completion.Written
				result.KeptFields = completion.Kept
				for _, field := range completion.Written {
					if field == "genre" {
						genreWritten++
					}
				}
				if lyricsTagWritten {
					result.Lyrics = true
				}
				if lyricsSidecarWritten {
					result.LyricsSidecar = true
				}
				if lyricsTagWritten || lyricsSidecarWritten {
					lyricsWritten++
				}
			}()
		}
		summary = append(summary, albumRow)
	}
	for path, result := range a.scrapeGenericFiles(r.Context(), genericPaths, client, body.Overwrite, body.DryRun, body.WithArtwork) {
		raw := genericRaw[path]
		result.Path = raw
		results[raw] = result
		for _, field := range result.WrittenFields {
			if field == "genre" {
				genreWritten++
			}
		}
		if result.Lyrics {
			lyricsWritten++
		}
		if result.Cover {
			coverWritten++
		}
	}

	files := make([]scrapeFileResult, 0, len(ordered))
	counts := map[string]int{"written": 0, "planned": 0, "unchanged": 0, "skipped": 0, "failed": 0}
	for _, raw := range ordered {
		result := results[raw]
		counts[result.Status]++
		files = append(files, *result)
	}
	failureSummary, fatalErrors, fatalCount := collectScrapeFailureSummary(files, scrapeSummaryMaxErrors, scrapeSummaryFatalSlots)
	note := "批量刮削只写标签；勾选歌词封面后才会从设置里的歌词服务取，一次最多 30 首，歌词同时写成同名 lrc（Roon / Plex / Navidrome 读文件）。"
	if body.DryRun {
		note = "预演：只报告会写哪些字段，文件没有改，也不取歌词封面。"
	}
	if fatalCount > 0 {
		note += fmt.Sprintf(" 另有 %d 个文件存在损坏或读写错误，已隔离不影响其余曲目。", fatalCount)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "dry_run": body.DryRun, "files": files, "albums": summary,
		"written": counts["written"], "planned": counts["planned"], "unchanged": counts["unchanged"],
		"skipped": counts["skipped"], "failed": counts["failed"], "genre_written": genreWritten,
		"with_artwork": body.WithArtwork, "lyrics_written": lyricsWritten, "cover_written": coverWritten,
		"fatal_count": fatalCount, "fatal_errors": fatalErrors, "failure_summary": failureSummary,
		"note": note,
	})
}

func scrapeIdentityFromPath(path string) (artist, album, title string) {
	dir := filepath.Dir(path)
	album = strings.TrimSpace(filepath.Base(dir))
	artist = strings.TrimSpace(filepath.Base(filepath.Dir(dir)))
	title = strings.TrimSpace(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	if fields := strings.Fields(title); len(fields) > 1 {
		head := strings.TrimRight(fields[0], ".-_")
		if _, err := strconv.Atoi(head); err == nil {
			title = strings.TrimSpace(strings.Join(fields[1:], " "))
		}
	}
	title = strings.TrimLeft(title, "-_. ")
	return artist, album, title
}
