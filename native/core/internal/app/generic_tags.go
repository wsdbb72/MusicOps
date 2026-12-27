package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
)

type genericAudioInfo struct {
	Path        string
	Codec       string
	Artist      string
	AlbumArtist string
	Album       string
	Title       string
	Date        string
	Genre       string
	Track       string
	Disc        string
	Duration    float64
	Tags        map[string]string
	// Legacy APE 4.11 carries complete metadata but the bundled FFmpeg cannot
	// rewrite it. Such files remain indexable and matchable without a doomed
	// tag rewrite on every maintenance pass.
	TagWriteUnsupported bool
}

const (
	defaultGenericProbeTimeout  = 30 * time.Second
	defaultGenericFFmpegTimeout = 2 * time.Minute
)

// withDefaultFFmpegDeadline 为未携带 deadline 的调用附带默认超时，防止损坏音频导致子进程无限挂起。
func withDefaultFFmpegDeadline(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), timeout)
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

func probeGenericAudio(ctx context.Context, path string) (genericAudioInfo, error) {
	info := genericAudioInfo{Path: path, Tags: map[string]string{}}
	probeCtx, cancel := withDefaultFFmpegDeadline(ctx, defaultGenericProbeTimeout)
	defer cancel()
	raw, err := hideChildWindow(exec.CommandContext(probeCtx, "ffprobe", "-v", "error",
		"-show_entries", "stream=codec_name:format=duration:format_tags", "-of", "json", path)).Output()
	if err != nil {
		if probeCtx.Err() != nil {
			return info, probeCtx.Err()
		}
		if strings.EqualFold(filepath.Ext(path), ".ape") {
			metadata, fallbackErr := probeAPEAudio(path)
			if fallbackErr == nil {
				info.Codec = "ape"
				info.Duration = metadata.Duration
				info.Tags = metadata.Tags
				info.TagWriteUnsupported = true
				if finalizeErr := finalizeGenericAudioInfo(&info, path); finalizeErr == nil {
					return info, nil
				}
			}
			if fallbackErr != nil {
				return info, fmt.Errorf("ffprobe: %w; APE 元数据兜底: %v", err, fallbackErr)
			}
		}
		return info, err
	}
	var data struct {
		Streams []struct {
			Codec string `json:"codec_name"`
		} `json:"streams"`
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return info, err
	}
	if len(data.Streams) == 0 || strings.TrimSpace(data.Streams[0].Codec) == "" {
		return info, errors.New("音频流无法识别")
	}
	for key, value := range data.Format.Tags {
		info.Tags[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	info.Codec = strings.ToLower(data.Streams[0].Codec)
	info.Duration, _ = strconv.ParseFloat(data.Format.Duration, 64)
	if strings.EqualFold(filepath.Ext(path), ".flac") {
		// ffprobe collapses duplicate Vorbis comments into one map entry;
		// read the FLAC blocks directly so multi-artist credits survive.
		if parsed, parseErr := flactags.ReadFile(path); parseErr == nil && parsed != nil {
			for key, values := range parsed.Raw {
				if len(values) == 0 {
					continue
				}
				lower := strings.ToLower(strings.TrimSpace(key))
				switch lower {
				case "artist", "artists", "albumartist", "album_artist", "album artist":
					info.Tags[lower] = strings.Join(values, " / ")
				}
			}
		}
	}
	if err := finalizeGenericAudioInfo(&info, path); err != nil {
		return info, err
	}
	return info, nil
}

func finalizeGenericAudioInfo(info *genericAudioInfo, path string) error {
	rawArtist := firstNonEmpty(info.Tags["artist"], info.Tags["artists"])
	rawAlbumArtist := firstNonEmpty(info.Tags["albumartist"], info.Tags["album_artist"], info.Tags["album artist"])
	rawAlbum := info.Tags["album"]
	rawTitle := info.Tags["title"]
	info.Date = firstNonEmpty(info.Tags["date"], info.Tags["year"])
	info.Genre = info.Tags["genre"]
	info.Track = firstNonEmpty(info.Tags["track"], info.Tags["tracknumber"])
	info.Disc = firstNonEmpty(info.Tags["disc"], info.Tags["discnumber"])
	inferredArtist, inferredAlbum, inferredTitle := scrapeIdentityFromPath(path)
	info.Artist = cleanTagOrFallback("ARTIST", rawArtist, inferredArtist)
	info.AlbumArtist = cleanTagOrFallback("ALBUMARTIST", rawAlbumArtist, info.Artist)
	info.Album = cleanTagOrFallback("ALBUM", rawAlbum, inferredAlbum)
	info.Title = cleanTagOrFallback("TITLE", rawTitle, inferredTitle)
	if info.Duration <= 0 {
		return errors.New("音频时长无法读取")
	}
	return nil
}

func maintenanceNeedsGenericTags(info genericAudioInfo) bool {
	if genericFieldEmpty(info, "ARTIST") || genericFieldEmpty(info, "ALBUM") || genericFieldEmpty(info, "TITLE") {
		return true
	}
	if info.TagWriteUnsupported {
		return false
	}
	if genericFieldEmpty(info, "ALBUMARTIST") {
		return true
	}
	if info.Track == "" || info.Date == "" || info.Genre == "" {
		return true
	}
	return false
}

func hasConfirmedCatalogResult(lookup catalogIdentifyResponse) bool {
	for _, r := range lookup.Results {
		if r.IdentityConfirmed {
			return true
		}
	}
	return false
}

func genericMissingFields(info genericAudioInfo) map[string]bool {
	out := map[string]bool{}
	if genericFieldEmpty(info, "TITLE") {
		out["TITLE"] = true
	}
	if genericFieldEmpty(info, "ARTIST") {
		out["ARTIST"] = true
	}
	if genericFieldEmpty(info, "ALBUM") {
		out["ALBUM"] = true
	}
	if info.TagWriteUnsupported {
		return out
	}
	if strings.TrimSpace(firstNonEmpty(info.Tags["album_artist"], info.Tags["albumartist"], info.Tags["album artist"])) == "" {
		out["ALBUMARTIST"] = true
	}
	if strings.TrimSpace(info.Date) == "" {
		out["DATE"] = true
	}
	if strings.TrimSpace(info.Genre) == "" {
		out["GENRE"] = true
	}
	if strings.TrimSpace(info.Track) == "" {
		out["TRACKNUMBER"] = true
	}
	if strings.TrimSpace(info.Disc) == "" {
		out["DISCNUMBER"] = true
	}
	// 目录身份、次级分类与简介同属刮削补全范围：缺失时由后台自动维护
	// 一并补齐（这些键在 desiredTags 里只有目录确认后才存在）。
	for _, key := range []string{"STYLE", "DESCRIPTION", "ARTISTDESCRIPTION",
		"ORIGINALDATE", "LABEL", "CATALOGNUMBER", "BARCODE", "ISRC", "MOOD", "CREDITS",
		"MUSICBRAINZ_RELEASEID", "MUSICBRAINZ_RELEASEGROUPID", "MUSICBRAINZ_TRACKID", "MUSICBRAINZ_ARTISTID"} {
		if strings.TrimSpace(info.Tags[strings.ToLower(key)]) == "" {
			out[key] = true
		}
	}
	return out
}

type genericPathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	genericTagPathLocksMu sync.Mutex
	genericTagPathLocks   = map[string]*genericPathLockEntry{}
)

// lockGenericTagPath 对同一目标音频路径串行化标签读-改-写，避免并发刮削互相覆盖。
func lockGenericTagPath(path string) func() {
	key := filepath.Clean(path)
	if abs, err := filepath.Abs(key); err == nil {
		key = filepath.Clean(abs)
	}
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	genericTagPathLocksMu.Lock()
	entry := genericTagPathLocks[key]
	if entry == nil {
		entry = &genericPathLockEntry{}
		genericTagPathLocks[key] = entry
	}
	entry.refs++
	genericTagPathLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		genericTagPathLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 && genericTagPathLocks[key] == entry {
			delete(genericTagPathLocks, key)
		}
		genericTagPathLocksMu.Unlock()
	}
}

// genericFFmpegMetadataKey 把内部规范字段名映射为 FFmpeg 跨容器通用键，
// 避免 ID3v2 / MP4 写入 albumartist、tracknumber、discnumber 等非标准键而丢失。
func genericFFmpegMetadataKey(field string) string {
	switch strings.ToUpper(strings.TrimSpace(field)) {
	case "ALBUMARTIST", "ALBUM_ARTIST", "ALBUM ARTIST":
		return "album_artist"
	case "TRACKNUMBER", "TRACK":
		return "track"
	case "DISCNUMBER", "DISC":
		return "disc"
	case "DATE", "YEAR":
		return "date"
	case "ARTISTS", "ALBUMARTISTS":
		// 多艺人 Vorbis 键在 MP3/M4A 等非 FLAC 容器没有标准对应字段。
		return "artists"
	default:
		return strings.ToLower(strings.TrimSpace(field))
	}
}

// genericFFmpegMetadataArgs builds the ffmpeg rewrite arguments for
// non-FLAC formats. FFmpeg keeps only the last repeated -metadata value, so
// multi-value ARTIST cannot be represented here; FLAC uses flactags.Write
// instead to keep every ARTIST comment.
func genericFFmpegMetadataArgs(path, tempPath string, updates map[string][]string) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-y", "-i", path, "-map", "0:a:0", "-map", "0:v?", "-map_metadata", "0", "-c", "copy"}
	fields := make([]string, 0, len(updates))
	for field := range updates {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		values := updates[field]
		if len(values) == 0 {
			continue
		}
		key := genericFFmpegMetadataKey(field)
		if key == "artists" {
			// ARTISTS 是 Vorbis comment 的多艺人字段；MP3/M4A 等非 FLAC 容器
			// 不接受也不应该写出这个非标准键。
			continue
		}
		value := strings.Join(values, " / ")
		if key == "album_artist" {
			value = primaryAlbumArtistValue(values...)
		} else if key == "artist" {
			value = artistDisplayCredit(normalizedArtistValues(values))
		}
		args = append(args, "-metadata", key+"="+value)
	}
	if strings.EqualFold(filepath.Ext(path), ".mp3") {
		args = append(args, "-id3v2_version", "3", "-write_id3v1", "1")
	}
	return append(args, tempPath)
}

func genericVorbisTagKey(field string) string {
	switch strings.ToUpper(strings.TrimSpace(field)) {
	case "ALBUMARTIST", "ALBUM_ARTIST", "ALBUM ARTIST":
		return "ALBUMARTIST"
	case "TRACKNUMBER", "TRACK":
		return "TRACKNUMBER"
	case "DISCNUMBER", "DISC":
		return "DISCNUMBER"
	case "DATE", "YEAR":
		return "DATE"
	default:
		return strings.ToUpper(strings.TrimSpace(field))
	}
}

// writeGenericFLACTags applies updates directly to the Vorbis comment block.
// It preserves every other comment and the cover picture untouched, and keeps
// repeated ARTIST/ALBUMARTIST values intact instead of joining them into one
// literal "A / B" string.
func writeGenericFLACTags(ctx context.Context, path string, updates map[string][]string) ([]string, error) {
	beforeHash, err := genericAudioHash(ctx, path)
	if err != nil {
		return nil, err
	}
	current, err := flactags.ReadFile(path)
	if err != nil {
		return nil, err
	}
	merged := map[string][]string{}
	for key, values := range current.Raw {
		merged[strings.ToUpper(strings.TrimSpace(key))] = append([]string(nil), values...)
	}
	normalized := make(map[string][]string, len(updates))
	for field, values := range updates {
		key := genericVorbisTagKey(field)
		if key == "" {
			continue
		}
		normalized[key] = append([]string(nil), values...)
	}
	fields := make([]string, 0, len(normalized))
	rawArtist, hasArtist := normalized["ARTIST"]
	extraArtists, hasArtists := normalized["ARTISTS"]
	if hasArtist || hasArtists {
		raw := rawArtist
		if !hasArtist {
			raw = extraArtists
		}
		artists := normalizedArtistValues(raw)
		if hasArtists && len(extraArtists) > 0 {
			if parsed := normalizedArtistValues(extraArtists); len(parsed) > 0 {
				artists = parsed
			}
		}
		explicitDelete := hasArtist && len(rawArtist) == 0 && !hasArtists
		if explicitDelete || len(artists) == 0 {
			delete(merged, "ARTIST")
			delete(merged, "ARTISTS")
		} else if len(artists) > 1 {
			merged["ARTIST"] = []string{artistDisplayCredit(artists)}
			merged["ARTISTS"] = append([]string(nil), artists...)
			if _, explicit := normalized["ALBUMARTISTS"]; !explicit {
				merged["ALBUMARTISTS"] = append([]string(nil), artists...)
			}
		} else {
			merged["ARTIST"] = []string{artistDisplayCredit(artists)}
			if hasArtists {
				merged["ARTISTS"] = append([]string(nil), artists...)
			} else {
				delete(merged, "ARTISTS")
			}
		}
		deleteArtistAliasTags(merged)
		if hasArtist || hasArtists {
			fields = append(fields, "artist")
		}
		if hasArtists || len(artists) > 1 {
			fields = append(fields, "artists")
		}
	}
	for key, values := range normalized {
		if key == "ARTIST" || key == "ARTISTS" {
			continue
		}
		fields = append(fields, strings.ToLower(key))
		if len(values) == 0 {
			delete(merged, key)
			continue
		}
		if key == "ALBUMARTIST" && len(values) > 0 {
			if primary := primaryAlbumArtistValue(values...); primary != "" {
				values = []string{primary}
			}
		}
		if key == "ALBUMARTISTS" {
			if parsed := normalizedArtistValues(values); len(parsed) > 1 {
				values = parsed
			} else {
				delete(merged, key)
				continue
			}
		}
		merged[key] = append([]string(nil), values...)
		switch key {
		case "ALBUMARTIST", "ALBUMARTISTS":
			deleteAlbumArtistAliasTags(merged)
		}
	}
	backup, err := backupFile(path)
	if err != nil {
		return nil, err
	}
	if err := flactags.Write(path, flactags.Tags{Raw: merged}); err != nil {
		_ = os.Remove(backup)
		return nil, err
	}
	afterHash, err := genericAudioHash(ctx, path)
	if err != nil || afterHash != beforeHash {
		if restoreErr := restoreBackup(path, backup); restoreErr != nil {
			return nil, errors.Join(errors.New("写标签后音频流发生变化"), restoreErr)
		}
		return nil, errors.New("写标签后音频流发生变化")
	}
	_ = os.Remove(backup)
	sort.Strings(fields)
	fields = compactSortedStrings(fields)
	return fields, nil
}

func compactSortedStrings(values []string) []string {
	out := values[:0]
	for _, value := range values {
		if len(out) == 0 || out[len(out)-1] != value {
			out = append(out, value)
		}
	}
	return out
}

func writeGenericTags(ctx context.Context, path string, updates map[string][]string) ([]string, error) {
	if len(updates) == 0 {
		return nil, nil
	}
	unlock := lockGenericTagPath(path)
	defer unlock()
	if err := checkNotHardlinked(path); err != nil {
		return nil, err
	}
	if strings.EqualFold(filepath.Ext(path), ".flac") {
		return writeGenericFLACTags(ctx, path, updates)
	}
	beforeHash, err := genericAudioHash(ctx, path)
	if err != nil {
		return nil, err
	}
	ext := filepath.Ext(path)
	temp, err := os.CreateTemp(filepath.Dir(path), ".musicops-tags-*"+ext)
	if err != nil {
		return nil, err
	}
	tempPath := temp.Name()
	if err := temp.Close(); err != nil {
		os.Remove(tempPath)
		return nil, err
	}
	defer os.Remove(tempPath)
	args := genericFFmpegMetadataArgs(path, tempPath, updates)
	ffmpegCtx, cancel := withDefaultFFmpegDeadline(ctx, defaultGenericFFmpegTimeout)
	defer cancel()
	output, err := hideChildWindow(exec.CommandContext(ffmpegCtx, "ffmpeg", args...)).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(string(output)))
	}
	afterHash, err := genericAudioHash(ctx, tempPath)
	if err != nil || afterHash != beforeHash {
		return nil, errors.New("写标签后音频流发生变化")
	}
	backup, err := backupFile(path)
	if err != nil {
		return nil, err
	}
	if err := renameFileWithRetry(tempPath, path); err != nil {
		if restoreErr := restoreBackup(path, backup); restoreErr != nil {
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}
	_ = os.Remove(backup)
	fields := make([]string, 0, len(updates))
	for field := range updates {
		if genericFFmpegMetadataKey(field) == "artists" {
			continue
		}
		fields = append(fields, strings.ToLower(field))
	}
	return fields, nil
}

func genericAudioHash(ctx context.Context, path string) (string, error) {
	hashCtx, cancel := withDefaultFFmpegDeadline(ctx, defaultGenericFFmpegTimeout)
	defer cancel()
	raw, err := hideChildWindow(exec.CommandContext(hashCtx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-i", path, "-map", "0:a:0", "-f", "streamhash", "-hash", "sha256", "-")).Output()
	if err != nil {
		return "", err
	}
	return parseGenericAudioHash(string(raw))
}

// parseGenericAudioHash accepts both streamhash layouts emitted by supported
// FFmpeg releases: "0,a,SHA256=<hex>" and "0,a,<hex>".
func parseGenericAudioHash(raw string) (string, error) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, value, found := strings.Cut(line, "="); found {
			if hash := findSHA256Hex(value); hash != "" {
				return hash, nil
			}
		}
		if hash := findSHA256Hex(line); hash != "" {
			return hash, nil
		}
	}
	return "", errors.New("无法计算音频流指纹")
}

func findSHA256Hex(value string) string {
	for index := 0; index+64 <= len(value); index++ {
		candidate := value[index : index+64]
		if _, err := hex.DecodeString(candidate); err == nil {
			return strings.ToLower(candidate)
		}
	}
	return ""
}

type genericScrapeGroup struct {
	artist, album string
	files         []genericAudioInfo
}

func (a *App) scrapeGenericFiles(ctx context.Context, paths []string, client *musicbrainz.Client, overwrite, dryRun, withArtwork bool) map[string]*scrapeFileResult {
	results := map[string]*scrapeFileResult{}
	groups := []*genericScrapeGroup{}
	byAlbum := map[string]*genericScrapeGroup{}
	for _, path := range paths {
		results[path] = &scrapeFileResult{Path: path}
		info, err := probeGenericAudio(ctx, path)
		if err != nil {
			results[path].Status, results[path].Code, results[path].Note = "skipped", "TAG_READ_FAILED", "标签或时长读不出来"
			continue
		}
		if info.Artist == "" || info.Album == "" || info.Title == "" {
			results[path].Status, results[path].Code, results[path].Note = "skipped", "NO_TAGS", "缺艺人、专辑或曲名，且路径不足以推断"
			continue
		}
		keyArtist := strings.TrimSpace(info.AlbumArtist)
		if keyArtist == "" {
			keyArtist = info.Artist
		}
		key := artistnorm.Key(keyArtist) + "\x00" + foldTagText(info.Album)
		group := byAlbum[key]
		if group == nil {
			group = &genericScrapeGroup{artist: keyArtist, album: info.Album}
			byAlbum[key] = group
			groups = append(groups, group)
		}
		group.files = append(group.files, info)
	}
	for _, group := range groups {
		tracks := make([]catalogTrackRequest, 0, len(group.files))
		for _, info := range group.files {
			duration := info.Duration
			tracks = append(tracks, catalogTrackRequest{Title: info.Title, Artists: []string{info.Artist}, Duration: &duration})
		}
		lookup, err := identifyCatalogLookup(ctx, client, a.engine, catalogIdentifyRequest{Artist: group.artist, Album: group.album, Tracks: tracks}, catalogBudget, catalogTTL)
		var artworkByPath map[string]scrapeArtworkData
		if withArtwork && !dryRun {
			requests := make([]scrapeArtworkLookup, 0, len(group.files))
			for _, info := range group.files {
				requests = append(requests, scrapeArtworkLookup{Path: info.Path, Artist: info.Artist, Album: info.Album, Title: info.Title, DurationMS: int64(info.Duration * 1000)})
			}
			artworkByPath = a.fetchScrapeArtworkBatch(ctx, requests)
		}
		if err != nil || lookup.MusicBrainz == nil || !hasConfirmedCatalogResult(lookup) {
			for _, info := range group.files {
				result := results[info.Path]
				result.Status, result.Code, result.Note = "failed", "CATALOG_UNCONFIRMED", "目录没有确认这张专辑"
				if withArtwork && !dryRun {
					lyrics, cover, artErr := a.writeScrapeArtworkSidecarsForTitle(info.Path, info.Title, artworkByPath[info.Path], overwrite)
					if artErr != nil {
						result.Code = "ARTWORK_UNAVAILABLE"
						result.Note += "；歌词或封面读取失败：" + scrub(artErr.Error())
					} else if lyrics || cover {
						result.Status = "written"
						result.Lyrics, result.LyricsSidecar, result.Cover = lyrics, lyrics, cover
						result.Note += "；已按现有标签补写可独立验证的歌词或封面"
					}
				}
			}
			continue
		}
		for i, info := range group.files {
			result := results[info.Path]
			if i >= len(lookup.Results) || !lookup.Results[i].IdentityConfirmed {
				result.Status, result.Code, result.Note = "failed", "CATALOG_UNCONFIRMED", "目录没有确认这首曲目"
				continue
			}
			track, found := matchCatalogTrackForResult(lookup.MusicBrainz, info.Title, info.Duration, true)
			if !found {
				result.Status, result.Code, result.Note = "failed", "TRACK_NOT_FOUND", "目录里没有找到对应曲目"
				continue
			}
			desired := desiredTags(lookup.MusicBrainz, track)
			updates := map[string][]string{}
			for field, value := range desired {
				if allTagValuesGarbage(field, value) {
					continue
				}
				if overwrite || genericFieldEmpty(info, field) {
					updates[field] = value
				}
			}
			updates, locked := a.applyFieldLocks(filepath.Dir(info.Path), updates)
			result.LockedFields = locked
			if dryRun {
				for field := range updates {
					result.WrittenFields = append(result.WrittenFields, strings.ToLower(field))
				}
				result.Status = "planned"
				if len(updates) == 0 {
					result.Status = "unchanged"
				}
				continue
			}
			written, err := writeGenericTags(ctx, info.Path, updates)
			if err != nil {
				result.Status, result.Code, result.Note = "failed", "TAG_WRITE_FAILED", err.Error()
				continue
			}
			if len(written) > 0 {
				if err := a.refreshPublishedDigests(info.Path); err != nil {
					result.Status, result.Code, result.Note = "failed", "RELEASE_REFRESH_FAILED", "标签已写入但刷新发布摘要失败："+err.Error()
					continue
				}
			}
			result.WrittenFields = written
			if withArtwork {
				art := artworkByPath[info.Path]
				if art.Err != nil {
					result.Note = "标签已写入，但歌词封面服务不可用：" + scrub(art.Err.Error())
				} else {
					effectiveTitle := info.Title
					if lrc.IsInstrumentalTitle(track.Title) {
						effectiveTitle = track.Title
					}
					lyrics, cover, artErr := a.writeScrapeArtworkSidecarsForTitle(info.Path, effectiveTitle, art, overwrite)
					if artErr != nil {
						result.Note = "标签已写入，但歌词封面写入失败：" + scrub(artErr.Error())
					} else {
						result.Lyrics, result.LyricsSidecar, result.Cover = lyrics, lyrics, cover
					}
				}
			}
			if len(result.WrittenFields) > 0 || result.Cover || result.Lyrics {
				result.Status = "written"
			} else {
				result.Status = "unchanged"
			}
		}
	}
	return results
}

func genericFieldEmpty(info genericAudioInfo, field string) bool {
	switch field {
	case "TITLE":
		if info.Tags != nil {
			if raw, ok := info.Tags["title"]; ok {
				return isGarbageTagValue("TITLE", raw)
			}
			return true
		}
		return isGarbageTagValue("TITLE", info.Title)
	case "ARTIST":
		if info.Tags != nil {
			raw := firstNonEmpty(info.Tags["artist"], info.Tags["artists"])
			return isGarbageTagValue("ARTIST", raw)
		}
		return isGarbageTagValue("ARTIST", info.Artist)
	case "ALBUM":
		if info.Tags != nil {
			return isGarbageTagValue("ALBUM", info.Tags["album"])
		}
		return isGarbageTagValue("ALBUM", info.Album)
	case "ALBUMARTIST":
		if info.TagWriteUnsupported {
			return false
		}
		raw := firstNonEmpty(info.Tags["albumartist"], info.Tags["album_artist"], info.Tags["album artist"])
		return isGarbageTagValue("ALBUMARTIST", raw)
	case "DATE":
		if info.TagWriteUnsupported {
			return false
		}
		return info.Date == ""
	case "GENRE":
		if info.TagWriteUnsupported {
			return false
		}
		return info.Genre == ""
	case "TRACKNUMBER":
		if info.TagWriteUnsupported {
			return false
		}
		return info.Track == ""
	case "DISCNUMBER":
		if info.TagWriteUnsupported {
			return false
		}
		return info.Disc == ""
	default:
		return false
	}
}
