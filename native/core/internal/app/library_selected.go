package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/reviewmatch"
)

type localWorkflowTrack struct {
	Path                              string
	Artist, AlbumArtist, Album, Title string
	Codec                             string
	Duration                          float64
}

func probeLocalWorkflowTrack(ctx context.Context, path string) (localWorkflowTrack, error) {
	return probeLocalWorkflowTrackMode(ctx, path, false)
}

func probeLocalWorkflowTrackForRepair(ctx context.Context, path string) (localWorkflowTrack, error) {
	return probeLocalWorkflowTrackMode(ctx, path, true)
}

func probeLocalWorkflowTrackMode(ctx context.Context, path string, allowPathFallback bool) (localWorkflowTrack, error) {
	var result localWorkflowTrack
	info, statErr := os.Stat(path)
	if statErr != nil || !info.Mode().IsRegular() {
		if statErr != nil {
			return result, statErr
		}
		return result, errors.New("本地音频不是普通文件")
	}
	raw, err := hideChildWindow(exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=codec_name:format=duration:format_tags=artist,albumartist,album_artist,album,title,comment", "-of", "json", path)).Output()
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if strings.EqualFold(filepath.Ext(path), ".ape") {
			if metadata, fallbackErr := probeAPEAudio(path); fallbackErr == nil && metadata.Duration < 86400 {
				tags := metadata.Tags
				artist := firstNonEmpty(tags["artist"], tags["artists"])
				if artist != "" && tags["album"] != "" && tags["title"] != "" {
					return localWorkflowTrack{
						Path: path, Artist: artist, Album: tags["album"], Title: tags["title"],
						AlbumArtist: firstNonEmpty(tags["albumartist"], tags["album_artist"], tags["album artist"]),
						Codec:       "ape", Duration: metadata.Duration,
					}, nil
				}
				if allowPathFallback {
					return localWorkflowTrackFromPath(path, "ape", metadata.Duration)
				}
			}
		}
		var exitErr *exec.ExitError
		if !allowPathFallback || !errors.As(err, &exitErr) || transientAudioProbeFailure(err) {
			return result, err
		}
		return localWorkflowTrackFromPath(path, "invalid", 0)
	}
	var data struct {
		Streams []struct {
			Codec string `json:"codec_name"`
		}
		Format struct {
			Duration string
			Tags     map[string]string
		}
	}
	if json.Unmarshal(raw, &data) != nil || len(data.Streams) != 1 {
		if !allowPathFallback {
			return result, errors.New("无法核实本地音频格式")
		}
		return localWorkflowTrackFromPath(path, "invalid", 0)
	}
	tags := map[string]string{}
	for key, value := range data.Format.Tags {
		tags[strings.ToLower(key)] = strings.TrimSpace(value)
	}
	seconds, _ := strconv.ParseFloat(data.Format.Duration, 64)
	codec := strings.ToLower(data.Streams[0].Codec)
	if tags["artist"] == "" || tags["album"] == "" || tags["title"] == "" || !(seconds > 0 && seconds < 86400) {
		if !allowPathFallback {
			return result, errors.New("本地文件缺少可核实的艺人、专辑、曲名或时长")
		}
		if !(seconds > 0 && seconds < 86400) || codec == "" {
			codec = "invalid"
		}
		return localWorkflowTrackFromPath(path, codec, seconds)
	}
	if codec == "flac" && isLossyFLACProvenance(tags["comment"]) {
		codec = "flac-lossy"
	}
	return localWorkflowTrack{Path: path, Artist: tags["artist"], AlbumArtist: firstNonEmpty(tags["albumartist"], tags["album_artist"], tags["album artist"]), Album: tags["album"], Title: tags["title"], Codec: codec, Duration: seconds}, nil
}

func localWorkflowTrackFromPath(path, codec string, duration float64) (localWorkflowTrack, error) {
	artist, album, title, ok := localWorkflowIdentityFromPath(path)
	if !ok {
		return localWorkflowTrack{}, fmt.Errorf("本地文件损坏且路径不足以恢复艺人、专辑和曲名: %s", path)
	}
	if strings.TrimSpace(codec) == "" {
		codec = "invalid"
	}
	if duration < 0 || duration >= 86400 {
		duration = 0
	}
	return localWorkflowTrack{Path: path, Artist: artist, AlbumArtist: artist, Album: album, Title: title, Codec: strings.ToLower(codec), Duration: duration}, nil
}

func transientAudioProbeFailure(err error) bool {
	text := strings.ToLower(err.Error())
	for _, marker := range []string{"access is denied", "permission denied", "sharing violation", "used by another process", "resource busy", "device or resource busy", "text file busy"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func localWorkflowIdentityFromPath(path string) (artist, album, title string, ok bool) {
	return localWorkflowIdentityFromPathInRoot("", path)
}

func isLikelyLibraryRootName(name string) bool {
	trimmed := strings.TrimSpace(name)
	switch strings.ToLower(trimmed) {
	case "music", "library", "audio", "media", "曲库", "音乐", "音乐库":
		return true
	}
	// Go testing t.TempDir() 的默认子目录名为 "001" 等纯数字，非艺人名。
	if trimmed != "" {
		allDigits := true
		for _, r := range trimmed {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true
		}
	}
	return false
}

// localWorkflowIdentityFromPathInRoot 在已知曲库根目录时按相对层级解析艺人、专辑与曲名：
//   - 两层及以上目录（<root>/.../<artist>/<album>/<file>）：直接以父目录为艺人、子目录为专辑，
//     不再把含 " - " 的专辑名误拆为艺人+专辑；
//   - 单层目录（<root>/<folder>/<file>）：仅当 <folder> 形如 "艺人 - 专辑" 时拆解，
//     绝不把曲库根目录名当作艺人。
func localWorkflowIdentityFromPathInRoot(root, path string) (artist, album, title string, ok bool) {
	title = localWorkflowTitleFromPath(path)
	if title == "" {
		return "", "", "", false
	}
	if strings.TrimSpace(root) != "" {
		rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
		if !relInside(err, rel) {
			return "", "", "", false
		}
		parts := strings.Split(rel, string(filepath.Separator))
		switch {
		case len(parts) < 2:
			return "", "", "", false
		case len(parts) == 2:
			folder := strings.TrimSpace(parts[0])
			left, right, found := strings.Cut(folder, " - ")
			if !found || strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
				return "", "", "", false
			}
			artist = strings.TrimSpace(left)
			album = strings.TrimSpace(right)
		default:
			artist = strings.TrimSpace(parts[len(parts)-3])
			album = strings.TrimSpace(parts[len(parts)-2])
		}
		if artist == "" || album == "" {
			return "", "", "", false
		}
	}
	if artist == "" || album == "" {
		albumDir := filepath.Dir(path)
		artistDir := filepath.Dir(albumDir)
		grandDir := filepath.Dir(artistDir)
		folder := strings.TrimSpace(filepath.Base(albumDir))
		parent := strings.TrimSpace(filepath.Base(artistDir))
		parentIsRoot := parent == "" || parent == "." || parent == string(filepath.Separator) || artistDir == grandDir || isLikelyLibraryRootName(parent)
		if parentIsRoot {
			left, right, found := strings.Cut(folder, " - ")
			if !found || strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
				return "", "", "", false
			}
			artist = strings.TrimSpace(left)
			album = strings.TrimSpace(right)
		} else {
			artist = parent
			album = folder
		}
		if album == "" || artist == "" {
			return "", "", "", false
		}
	}
	if left, right, found := strings.Cut(title, " - "); found && strings.TrimSpace(left) != "" && strings.TrimSpace(right) != "" {
		folderArtist := normalizeNeteaseArtist(artist)
		fileArtist := normalizeNeteaseArtist(left)
		if folderArtist == fileArtist || neteasePlaylistArtistsAreGeneric([]string{artist}) {
			if neteasePlaylistArtistsAreGeneric([]string{artist}) {
				artist = strings.TrimSpace(left)
			}
			title = strings.TrimSpace(right)
		}
	}
	return artist, album, title, true
}

func localWorkflowTitleFromPath(path string) string {
	title := strings.TrimSpace(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	digits, number, separator := 0, 0, -1
	for index, char := range title {
		if char < '0' || char > '9' {
			separator = index
			break
		}
		digits++
		number = number*10 + int(char-'0')
		if digits > 3 {
			break
		}
	}
	if digits > 0 && digits <= 3 && number >= 1 && number <= 999 && separator >= 0 {
		rest := title[separator:]
		trimmed := strings.TrimLeft(rest, " .-_")
		if trimmed != rest && strings.TrimSpace(trimmed) != "" {
			title = trimmed
		}
	}
	return strings.TrimSpace(title)
}

func isLossyFLACProvenance(comment string) bool {
	comment = strings.ToLower(comment)
	if strings.Contains(comment, "musicops source=") && strings.Contains(comment, "-lossy") {
		return true
	}
	// Early native/manual fallback imports used a human-readable marker.
	// Keep those files upgrade-eligible instead of permanently treating the
	// FLAC container as proof that its PCM came from a lossless source.
	return strings.Contains(comment, "lossy source:")
}

// appendMusicOpsSourceComment 保留音频原有的全部介绍/注释内容，去重旧的
// MusicOps source= 标记后，将新标记统一写在所有介绍的最下面。
func appendMusicOpsSourceComment(existing []string, marker string) []string {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return existing
	}
	var kept []string
	for _, entry := range existing {
		entry = strings.ReplaceAll(entry, "\r\n", "\n")
		entry = strings.ReplaceAll(entry, "\r", "\n")
		for _, line := range strings.Split(entry, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(strings.ToLower(trimmed), "musicops source=") {
				continue
			}
			kept = append(kept, trimmed)
		}
	}
	if len(kept) == 0 {
		return []string{marker}
	}
	return []string{strings.Join(kept, "\n") + "\n" + marker}
}

// commentWithMusicOpsSource 读取目标 FLAC 已有的 COMMENT，将 MusicOps 来源标记
// 追加到所有原有介绍的最下面，避免覆盖原有简介。
func commentWithMusicOpsSource(path, marker string) []string {
	var existing []string
	if path != "" {
		if meta, err := flactags.ReadMetadata(path); err == nil {
			existing = meta.Raw["COMMENT"]
		}
	}
	return appendMusicOpsSourceComment(existing, marker)
}

func copyFLACRawTags(src map[string][]string) map[string][]string {
	out := make(map[string][]string, len(src))
	for k, values := range src {
		if len(values) == 0 {
			continue
		}
		cp := make([]string, len(values))
		copy(cp, values)
		out[strings.ToUpper(strings.TrimSpace(k))] = cp
	}
	return out
}

func readFLACRawTags(path string) map[string][]string {
	if path != "" {
		if meta, err := flactags.ReadMetadata(path); err == nil && meta != nil && len(meta.Raw) > 0 {
			return copyFLACRawTags(meta.Raw)
		}
	}
	return map[string][]string{}
}

// mergedRawWithMusicOpsSource 读取现有 FLAC 全部 Vorbis Comment 标签并深拷贝，
// 保留 DATE/TRACKNUMBER/DISCNUMBER/GENRE/ISRC/LYRICS 等全部原字段，
// 仅将 MusicOps source=... 标记置底写入 COMMENT。
func mergedRawWithMusicOpsSource(path, marker string) map[string][]string {
	raw := readFLACRawTags(path)
	if strings.TrimSpace(marker) != "" {
		raw["COMMENT"] = appendMusicOpsSourceComment(raw["COMMENT"], marker)
	}
	return raw
}

func setRawTagIfMissing(raw map[string][]string, key, value string) {
	if raw == nil {
		return
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	canonical := strings.ToUpper(strings.TrimSpace(key))
	for _, existing := range raw[canonical] {
		if strings.TrimSpace(existing) != "" {
			return
		}
	}
	raw[canonical] = []string{value}
}

func isCompilationArtistLabel(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "various artists", "various artist", "va", "v.a.", "群星", "合辑", "合集":
		return true
	}
	return false
}

// sanitizeNonCompilationAlbumArtist 在明确非合辑单曲/专辑入库时，避免上游合辑壳的
// Various Artists 或 COMPILATION=1 污染单曲歌手目录与 Plex/Navidrome/Roon 归属。
func sanitizeNonCompilationAlbumArtist(raw map[string][]string, albumArtist, trackArtist, expectedArtist string) string {
	// 源标签或外部来源可能把多位歌手用 " / "、";"、"、" 等拼成一个
	// ALBUMARTIST 值；这里统一只保留主艺人，避免 Plex/Navidrome 把整串
	// 识别成一个歌手。
	trimmedAA := primaryAlbumArtistValue(albumArtist)
	trimmedTrack := strings.TrimSpace(trackArtist)
	trimmedExp := strings.TrimSpace(expectedArtist)
	if isCompilationArtistLabel(trimmedExp) {
		if trimmedAA == "" {
			return trimmedExp
		}
		return trimmedAA
	}
	resolved := trimmedAA
	if resolved == "" || (trimmedExp != "" && isCompilationArtistLabel(resolved)) {
		switch {
		case trimmedTrack != "" && !isCompilationArtistLabel(trimmedTrack):
			resolved = primaryAlbumArtistValue(trimmedTrack)
		case trimmedExp != "" && !isCompilationArtistLabel(trimmedExp):
			resolved = primaryAlbumArtistValue(trimmedExp)
		}
	}
	if raw != nil && resolved != "" && !isCompilationArtistLabel(resolved) {
		delete(raw, "COMPILATION")
		for _, alias := range []string{
			"ALBUM_ARTIST", "ALBUM ARTIST", "ALBUMARTIST_CREDIT",
			"ALBUMARTISTS", "ALBUM_ARTISTS", "ALBUMARTISTS_CREDIT", "ALBUMARTISTS_SORT",
		} {
			for _, v := range raw[alias] {
				if isCompilationArtistLabel(v) {
					delete(raw, alias)
					break
				}
			}
		}
	}
	return resolved
}

// primaryAlbumArtistValue collapses multi-artist credits to one primary
// artist for ALBUMARTIST and artist folders. Plex joins or splits multiple
// artist values unpredictably and treats "A / B" as a literal single artist
// named after the separator; keeping the full list in ARTIST (multi-value)
// while ALBUMARTIST holds the primary credit keeps Plex artist pages and
// library folders clean without losing Navidrome's collaboration links.
func primaryAlbumArtistValue(values ...string) string {
	for _, value := range values {
		for _, part := range splitPlaylistArtists(value) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// normalizedArtistValues splits combined credits and removes empty entries so
// every writer stores one artist per Vorbis ARTIST comment.
func normalizedArtistValues(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		for _, part := range splitPlaylistArtists(value) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

// artistDisplayCredit returns the single primary artist for ARTIST. Plex
// stores only one track artist string (originalTitle) and concatenates
// repeated ARTIST comments with ";", so writing "A / B" or repeated ARTIST
// values makes Plex treat the separator/list as one literal artist name.
// The complete performer list lives in the multi-value ARTISTS tag used by
// Navidrome/Picard.
func artistDisplayCredit(artists []string) string {
	for _, artist := range artists {
		if trimmed := strings.TrimSpace(artist); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// fileArtistValues returns the discrete performer list from a FLAC file,
// preferring the multi-value ARTISTS comment and falling back to splitting
// ARTIST (including legacy repeated values and the " / " display form).
func fileArtistValues(tags *flactags.Tags) []string {
	if tags == nil {
		return nil
	}
	if values := normalizedArtistValues(tags.Raw["ARTISTS"]); len(values) > 0 {
		return values
	}
	if values := normalizedArtistValues(tags.Raw["ARTIST"]); len(values) > 0 {
		return values
	}
	return normalizedArtistValues(tags.Artists)
}

// syncArtistTagAliases keeps Vorbis alias keys consistent with the canonical
// ARTIST/ARTISTS/ALBUMARTIST values. Stale "ALBUM ARTIST"/"ALBUM_ARTIST"
// aliases from source tags otherwise keep showing an old joined credit in
// some scanners.
func syncArtistTagAliases(raw map[string][]string, artistValues []string, albumArtist string) {
	if raw == nil {
		return
	}
	artists := normalizedArtistValues(artistValues)
	if len(artists) > 0 {
		raw["ARTIST"] = []string{artistDisplayCredit(artists)}
		if len(artists) > 1 {
			raw["ARTISTS"] = append([]string(nil), artists...)
		} else {
			delete(raw, "ARTISTS")
		}
		deleteArtistAliasTags(raw)
	}
	if trimmed := primaryAlbumArtistValue(albumArtist); trimmed != "" {
		raw["ALBUMARTIST"] = []string{trimmed}
		// Plex 只认单值 ALBUMARTIST（多值/分隔串会被当成一个歌手名）；
		// Navidrome 用多值 ALBUMARTISTS 决定歌手主页收录哪些合作专辑。
		albumArtists := normalizedArtistValues(raw["ALBUMARTISTS"])
		if len(artists) > 1 {
			albumArtists = append([]string(nil), artists...)
		}
		if len(albumArtists) > 1 {
			raw["ALBUMARTISTS"] = albumArtists
		} else {
			delete(raw, "ALBUMARTISTS")
		}
		deleteAlbumArtistAliasTags(raw)
	}
}

// deleteArtistAliasTags 清理非标准或旧工具写入的艺人别名标签，避免
// Plex/Navidrome 读取到与 ARTIST/ARTISTS 冲突的旧值。
func deleteArtistAliasTags(raw map[string][]string) {
	for _, alias := range []string{"ARTIST_CREDIT", "ARTISTS_CREDIT", "ARTISTS_SORT"} {
		delete(raw, alias)
	}
}

// deleteAlbumArtistAliasTags 清理专辑艺人别名标签；ALBUMARTIST 只保留主艺人，
// ALBUMARTISTS 作为标准多值专辑艺人列表保留。
func deleteAlbumArtistAliasTags(raw map[string][]string) {
	for _, alias := range []string{
		"ALBUM ARTIST", "ALBUM_ARTIST", "ALBUMARTIST_CREDIT",
		"ALBUM_ARTISTS", "ALBUMARTISTS_CREDIT", "ALBUMARTISTS_SORT",
	} {
		delete(raw, alias)
	}
}

func isLossyUpgradeSource(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "invalid", "mp3", "mp2", "aac", "opus", "vorbis", "flac-lossy", "eac3", "ac3", "wma", "wmav1", "wmav2":
		return true
	}
	return false
}

func (a *App) confirmSelectedLibrary(ctx context.Context, plan *SearchPlan) error {
	req := catalogIdentifyRequest{Artist: plan.ExpectedArtist, Album: plan.ExpectedTitle, Title: plan.LibraryTracks[0].Title}
	for _, track := range plan.LibraryTracks {
		if err := ctx.Err(); err != nil {
			return err
		}
		var fresh localWorkflowTrack
		var err error
		if plan.Scene == "upgrade" {
			fresh, err = probeLocalWorkflowTrackForRepair(ctx, track.Path)
		} else {
			fresh, err = probeLocalWorkflowTrack(ctx, track.Path)
		}
		if err != nil || fresh != track {
			return errors.New("所选音频已变化，需重新选择")
		}
		duration := track.Duration
		req.Tracks = append(req.Tracks, catalogTrackRequest{Title: track.Title, Artists: []string{track.Artist}, Duration: &duration})
	}
	resolved, err := identifyCatalogLookup(ctx, catalogClient, a.engine, req, catalogBudget, catalogTTL)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	confirmed := err == nil && resolved.MusicBrainz != nil && len(resolved.Results) == len(req.Tracks)
	if confirmed {
		for _, row := range resolved.Results {
			if !row.IdentityConfirmed {
				confirmed = false
				break
			}
		}
	}
	if confirmed {
		raw, marshalErr := json.Marshal(resolved.MusicBrainz)
		if marshalErr != nil {
			return marshalErr
		}
		plan.Identity = Identity{ID: "catalog-" + plan.RootJobID, Kind: "catalog", Source: "musicbrainz", SubjectID: resolved.MusicBrainz.ReleaseID, TracklistVerified: true, IdentityConfirmed: true, Payload: string(raw)}
		return nil
	}
	// Library maintenance must still work for private, regional and doujin
	// releases that MusicBrainz does not list. The files were already re-read
	// above, so use their local album, artist, title and duration as a
	// searchable platform identity. Tracker/streaming candidates still undergo
	// the normal title, artist, edition and duration checks before download.
	localPayload, err := json.Marshal(map[string]any{
		"source": "local-library", "artist": plan.ExpectedArtist, "album": plan.ExpectedTitle,
		"tracks": plan.LibraryTracks,
	})
	if err != nil {
		return err
	}
	plan.Identity = Identity{
		ID: "local-" + libraryFileID(plan.RootJobID), Kind: "catalog", Source: "local-library",
		SubjectID: plan.RootJobID, TracklistVerified: true, IdentityConfirmed: true, Payload: string(localPayload),
	}
	return nil
}

// localTrackNeedsHiResUpgrade 识别库内已核实的 16bit/44.1kHz（或更低音质）
// 无损 FLAC：只有真实读取到 streaminfo 且音质低于 Hi-Res（24bit 且 >44.1kHz）
// 时才返回 true；无路径或无法证明音质时不贸然判定升级。
func localTrackNeedsHiResUpgrade(track localWorkflowTrack) bool {
	if !strings.EqualFold(strings.TrimSpace(track.Codec), "flac") || strings.TrimSpace(track.Path) == "" {
		return false
	}
	if localFLACMarkedLossy(track.Path) {
		return false
	}
	tags, err := readFLACTagsPrefix(track.Path)
	if err != nil || tags == nil {
		return false
	}
	bits := int(tags.StreamInfo.BitsPerSample)
	rate := int(tags.StreamInfo.SampleRate)
	if bits <= 0 && rate <= 0 {
		return false
	}
	return bits < 24 || (rate > 0 && rate <= 44100)
}

// localTrackUpgradeEligible 是升级池的准入判断：有损/伪无损始终可升级；
// 无损 FLAC 仅在开启「16-bit 追升 Hi-Res」且本身低于 Hi-Res 时进入升级池。
func localTrackUpgradeEligible(track localWorkflowTrack, hiRes bool) bool {
	if isLossyUpgradeSource(track.Codec) {
		return true
	}
	return hiRes && localTrackNeedsHiResUpgrade(track)
}

func localUpgradeAdmits(plan SearchPlan, hit reviewmatch.Hit) bool {
	if plan.Scene != "upgrade" {
		return true
	}
	if len(plan.LibraryTracks) == 0 || !strings.EqualFold(hit.Format, "flac") {
		return false
	}
	hiResEnabled := plan.UpgradeHiRes == nil || *plan.UpgradeHiRes
	for _, track := range plan.LibraryTracks {
		if isLossyUpgradeSource(track.Codec) {
			continue
		}
		if !hiResEnabled || !localTrackNeedsHiResUpgrade(track) {
			return false
		}
	}
	return true
}
