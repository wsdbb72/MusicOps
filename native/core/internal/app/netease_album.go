package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/scheduler"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

type neteaseAlbumArtist struct{ Name string }
type neteaseAlbumRow struct {
	ID           int64
	Name         string
	No           int
	Artists, AR  []neteaseAlbumArtist
	Duration, DT int
}

func decodeNeteaseAlbum(raw []byte, anchor *neteaseSong) ([]neteaseSong, error) {
	var data struct {
		Code  int
		Album struct {
			ID          int64
			Name        string
			Size        int
			PicURL      string `json:"picUrl"`
			PublishTime int64  `json:"publishTime"`
			Songs       []neteaseAlbumRow
		}
		Songs []neteaseAlbumRow
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, neteaseContractError("发行版 JSON 结构异常：%v", err)
	}
	if data.Code != 200 || data.Album.ID != anchor.AlbumID || normalizeKey(data.Album.Name) != normalizeKey(anchor.Album) {
		return nil, errors.New("网易云返回的发行版与已匹配曲目不一致")
	}
	rows := data.Songs
	if len(rows) == 0 {
		rows = data.Album.Songs
	}
	if len(rows) < 1 || len(rows) > 100 || len(rows) != data.Album.Size {
		return nil, neteaseContractError("专辑轨道清单不完整或超过 100 首")
	}
	seen := map[int64]bool{}
	found := false
	out := make([]neteaseSong, 0, len(rows))
	for _, row := range rows {
		if row.ID <= 0 || seen[row.ID] || strings.TrimSpace(row.Name) == "" {
			return nil, neteaseContractError("专辑含无效曲目")
		}
		seen[row.ID] = true
		artists := row.Artists
		if len(artists) == 0 {
			artists = row.AR
		}
		credited := make([]string, 0, len(artists))
		for _, artist := range artists {
			if strings.TrimSpace(artist.Name) != "" {
				credited = append(credited, artist.Name)
			}
		}
		if row.ID == anchor.ID {
			if anchor.Name == "" || normalizeKey(row.Name) == normalizeKey(anchor.Name) {
				found = true
				if anchor.Name == "" {
					anchor.Name = row.Name
				}
				if len(anchor.Artists) == 0 {
					anchor.Artists = append([]string(nil), credited...)
				} else if !playlistArtistsMatch(anchor.Artists, credited) {
					found = false
				}
			}
		}
		duration := row.Duration
		if duration == 0 {
			duration = row.DT
		}
		if len(credited) == 0 || duration <= 0 {
			return nil, neteaseContractError("专辑曲目缺少艺人或时长")
		}
		out = append(out, neteaseSong{ID: row.ID, Name: row.Name, Artists: credited, Album: data.Album.Name, AlbumID: data.Album.ID, DurationMS: duration, TrackNumber: row.No, PublishTime: data.Album.PublishTime, CoverURL: data.Album.PicURL, CatalogVerified: true})
	}
	if !found && anchor.ID > 0 {
		return nil, errors.New("网易云专辑清单没有包含匹配的目标曲目")
	}
	if anchor.ID == 0 {
		if len(out) == 0 {
			return nil, errors.New("网易云专辑清单为空")
		}
		if strings.TrimSpace(anchor.Name) == "" {
			anchor.Name = out[0].Name
		}
		if len(anchor.Artists) == 0 {
			anchor.Artists = append([]string(nil), out[0].Artists...)
		}
		if anchor.DurationMS == 0 {
			anchor.DurationMS = out[0].DurationMS
		}
	}
	return out, nil
}

// recoverNeteasePlaylistIDs rehydrates durable IDs for jobs created before the
// search plan carried them. It first uses the job's persisted M3U. Older M3Us
// predate the ID headers, so it refreshes that same ordered playlist once from
// the user's saved NetEase credential and merges IDs by title, artist and
// album without changing the selected track order.
func (a *App) recoverNeteasePlaylistIDs(ctx context.Context, batchID string, plan *SearchPlan) bool {
	if ctx == nil || ctx.Err() != nil || plan == nil || !isNeteasePlaylistBatch(batchID) {
		return false
	}
	if plan.Identity.IdentityConfirmed && (plan.NeteaseSongID > 0 || plan.NeteaseAlbumID > 0) {
		return true
	}
	a.neteaseRecoveryMu.Lock()
	defer a.neteaseRecoveryMu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	rows, name, err := a.playlistTrackRows(batchID)
	if err == nil && recoverNeteaseSubscriptionPlan(rows, plan) {
		return true
	}
	if err == nil && recoverIDsFromPlaylistRows(rows, plan) {
		return true
	}
	remoteID := neteasePlaylistIDFromBatch(batchID)
	if ctx.Err() != nil || remoteID == "" {
		return false
	}
	remote, err := a.fetchRemotePlaylist(ctx, "netease", remoteID, "")
	if ctx.Err() != nil || err != nil || len(remote.Tracks) == 0 {
		return false
	}
	if len(rows) == 0 {
		rows = remote.Tracks
		name = remote.Name
	} else {
		updated := mergeNeteasePlaylistIDs(rows, remote.Tracks)
		if updated == 0 && !recoverIDsFromPlaylistRows(rows, plan) {
			return false
		}
		if name == "" {
			name = remote.Name
		}
		if ctx.Err() != nil {
			return false
		}
		data := encodeM3U(name, rows)
		path := a.workPath("incoming", playlistFileName(batchID))
		temp, createErr := os.CreateTemp(filepath.Dir(path), ".playlist-ids-*.tmp")
		if createErr != nil {
			return false
		}
		tempName := temp.Name()
		_, writeErr := temp.Write(data)
		closeErr := temp.Close()
		if writeErr != nil || closeErr != nil {
			_ = os.Remove(tempName)
			return false
		}
		if ctx.Err() != nil {
			_ = os.Remove(tempName)
			return false
		}
		if renameErr := renameFileWithRetry(tempName, path); renameErr != nil {
			_ = os.Remove(tempName)
			return false
		}
	}
	return recoverNeteaseSubscriptionPlan(rows, plan) || recoverIDsFromPlaylistRows(rows, plan)
}

func recoverNeteaseSubscriptionPlan(rows []playlistTrack, plan *SearchPlan) bool {
	if plan == nil || plan.Identity.IdentityConfirmed || strings.TrimSpace(plan.ExpectedTitle) == "" {
		return false
	}
	wantAlbum := normalizePlaylistAlbumTitle(plan.ExpectedTitle)
	selected := make([]playlistTrack, 0, 1)
	for _, row := range rows {
		if row.NeteaseSongID <= 0 || normalizePlaylistAlbumTitle(row.Album) != wantAlbum {
			continue
		}
		if artist := strings.TrimSpace(plan.ExpectedArtist); artist != "" && !playlistArtistsMatch(splitPlaylistArtists(artist), splitPlaylistArtists(row.Artist)) {
			continue
		}
		selected = append(selected, row)
	}
	if len(selected) == 0 {
		return false
	}
	albumID := selected[0].NeteaseAlbumID
	for _, row := range selected[1:] {
		if albumID <= 0 || row.NeteaseAlbumID != albumID {
			return false
		}
	}
	// Source recovery must not make a NetEase-origin playlist exclusive.
	// The batch id already routes NetEase as the first fallback after the
	// four-site search; setting NeteaseOnly here would disable that search.
	plan.NeteaseTrackOnly = len(selected) == 1
	if len(selected) == 1 {
		plan.PlaylistTrack = selected[0].Title
		plan.ExpectedArtist = firstNonEmpty(plan.ExpectedArtist, selected[0].Artist)
		plan.NeteaseSongID = selected[0].NeteaseSongID
	}
	plan.NeteaseAlbumID = albumID
	payload, err := json.Marshal(selected)
	if err != nil {
		return false
	}
	plan.Identity = Identity{
		ID: evidenceID(plan.RootJobID, 0, "playlist-identity"), Kind: "api", Source: "netease",
		SubjectID: fmt.Sprintf("netease:album:%d:%d", albumID, len(selected)), TracklistVerified: true,
		IdentityConfirmed: true, Payload: string(payload),
	}
	return true
}

func recoverIDsFromPlaylistRows(rows []playlistTrack, plan *SearchPlan) bool {
	if plan == nil {
		return false
	}
	if plan.NeteaseSongID > 0 {
		return true
	}
	title := strings.TrimSpace(neteasePlaylistTitle(*plan))
	if title == "" {
		return false
	}
	wantArtists := splitPlaylistArtists(plan.ExpectedArtist)
	wantAlbum := normalizePlaylistAlbumTitle(plan.ExpectedTitle)
	matches := make([]playlistTrack, 0, 1)
	for _, row := range rows {
		if row.NeteaseSongID <= 0 || normalizeKey(row.Title) != normalizeKey(title) {
			continue
		}
		if len(wantArtists) == 0 || playlistArtistsMatch(wantArtists, splitPlaylistArtists(row.Artist)) {
			matches = append(matches, row)
		}
	}
	if len(matches) == 0 && len(wantArtists) == 0 && wantAlbum != "" {
		for _, row := range rows {
			if row.NeteaseSongID > 0 && normalizeKey(row.Title) == normalizeKey(title) && normalizePlaylistAlbumTitle(row.Album) == wantAlbum {
				matches = append(matches, row)
			}
		}
	}
	if len(matches) > 1 && wantAlbum != "" {
		filtered := matches[:0]
		for _, row := range matches {
			if normalizePlaylistAlbumTitle(row.Album) == wantAlbum {
				filtered = append(filtered, row)
			}
		}
		matches = filtered
	}
	if len(matches) == 0 {
		return false
	}
	chosen := matches[0]
	for _, row := range matches[1:] {
		if row.NeteaseSongID != chosen.NeteaseSongID || row.NeteaseAlbumID != chosen.NeteaseAlbumID {
			return false
		}
	}
	plan.PlaylistTrack = firstNonEmpty(plan.PlaylistTrack, chosen.Title)
	plan.NeteaseSongID = chosen.NeteaseSongID
	if chosen.NeteaseAlbumID > 0 {
		plan.NeteaseAlbumID = chosen.NeteaseAlbumID
	}
	return plan.NeteaseSongID > 0
}

func mergeNeteasePlaylistIDs(local, remote []playlistTrack) int {
	updated := 0
	for i := range local {
		if local[i].NeteaseSongID > 0 && local[i].NeteaseAlbumID > 0 {
			continue
		}
		var match *playlistTrack
		for j := range remote {
			candidate := &remote[j]
			if candidate.NeteaseSongID <= 0 || normalizeKey(candidate.Title) != normalizeKey(local[i].Title) ||
				!playlistArtistsMatch(splitPlaylistArtists(local[i].Artist), splitPlaylistArtists(candidate.Artist)) {
				continue
			}
			if normalizePlaylistAlbumTitle(candidate.Album) != normalizePlaylistAlbumTitle(local[i].Album) {
				continue
			}
			if match != nil && (match.NeteaseSongID != candidate.NeteaseSongID || match.NeteaseAlbumID != candidate.NeteaseAlbumID) {
				match = nil
				break
			}
			match = candidate
		}
		if match == nil {
			continue
		}
		local[i].NeteaseSongID = match.NeteaseSongID
		local[i].NeteaseAlbumID = match.NeteaseAlbumID
		updated++
	}
	return updated
}

func neteasePlaylistIDFromBatch(batchID string) string {
	slug := strings.TrimPrefix(batchID, "pl-netease-")
	if slug == batchID {
		slug = strings.TrimPrefix(batchID, "sub-netease-")
	}
	if end := strings.IndexByte(slug, '-'); end > 0 {
		slug = slug[:end]
	}
	if remoteIDPatterns["netease"].MatchString(slug) {
		return slug
	}
	return ""
}

// artistFeatureKeywords 按从长到短的顺序匹配 featured-artist 连接词
// （"A feat. B"、"A ft. B"、"A featuring B"）。词前的空白避免命中
// Feather、Daft Punk 等名字；允许 feat./ft. 后紧跟日文/中文名（如
// "halyosy feat.初音ミク"）。
var artistFeatureKeywords = []string{"featuring", "feat.", "feat", "ft.", "ft"}

func matchArtistFeatureKeyword(runes []rune, pos int) (int, bool) {
	rest := strings.ToLower(string(runes[pos:]))
	for _, keyword := range artistFeatureKeywords {
		if !strings.HasPrefix(rest, keyword) {
			continue
		}
		end := pos + len([]rune(keyword))
		if end >= len(runes) {
			continue
		}
		next := runes[end]
		switch keyword {
		case "feat.", "ft.":
			// 点号已经给出明确词边界，后面允许空格或直接跟艺人名。
		case "feat", "ft":
			// 无点号时后面必须是空白或点号，避免命中 Feather 等单词。
			if !unicode.IsSpace(next) && next != '.' {
				continue
			}
		case "featuring":
			if unicode.IsLetter(next) || unicode.IsDigit(next) {
				continue
			}
		}
		return end, true
	}
	return 0, false
}

func splitPlaylistArtists(raw string) []string {
	// Commas frequently belong to one performer name (for example
	// "Grover Washington, Jr."), and ASCII slash is valid inside names such as
	// "AC/DC". A full-width solidus is the source-platform separator even when
	// it is not padded with spaces. Split that unconditionally, split an ASCII
	// slash only when at least one side has whitespace, and split semicolons /
	// ideographic commas unconditionally. NetEase also supplies a discrete
	// artist array once a hit is available.
	//
	// 分隔符只在括号/方括号外生效："ぷりますてら (転少女、祭屋、ノワール)"、
	// "トゲナシトゲアリ [...]"、"讃州中学勇者部（...）" 这类组合名里的
	// 顿号或分号属于名字本身，不能被拆成多个歌手。
	runes := []rune(raw)
	out := []string{}
	add := func(part []rune) {
		if value := strings.TrimSpace(string(part)); value != "" {
			out = append(out, value)
		}
	}
	depth := 0
	start := 0
	for i := 0; i < len(runes); {
		r := runes[i]
		// 调用方会先把逗号、&、" / " 等归一再换成 \n；换行本身就是拆分边界。
		if r == '\n' || r == '\r' {
			add(runes[start:i])
			start = i + 1
			i++
			continue
		}
		switch r {
		case '(', '（', '[', '【', '{':
			depth++
			i++
			continue
		case ')', '）', ']', '】', '}':
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth > 0 {
			i++
			continue
		}
		if r == '、' || r == ';' || r == '；' {
			add(runes[start:i])
			start = i + 1
			i++
			continue
		}
		if r == '/' || r == '／' {
			leftSpace := i > 0 && unicode.IsSpace(runes[i-1])
			rightSpace := i+1 < len(runes) && unicode.IsSpace(runes[i+1])
			if r == '／' || leftSpace || rightSpace {
				add(runes[start:i])
				start = i + 1
				i++
				continue
			}
			i++
			continue
		}
		if r == '•' {
			// 旧版 1.0.89 的 ARTIST 单值展示串可能用 " • " 连接，读回时仍要兼容拆开。
			leftSpace := i > 0 && unicode.IsSpace(runes[i-1])
			rightSpace := i+1 < len(runes) && unicode.IsSpace(runes[i+1])
			if leftSpace && rightSpace {
				add(runes[start:i])
				start = i + 1
				i++
				continue
			}
			i++
			continue
		}
		if unicode.IsSpace(r) {
			j := i
			for j < len(runes) && unicode.IsSpace(runes[j]) {
				j++
			}
			if keywordEnd, ok := matchArtistFeatureKeyword(runes, j); ok {
				add(runes[start:i])
				k := keywordEnd
				for k < len(runes) && unicode.IsSpace(runes[k]) {
					k++
				}
				start = k
				i = k
				continue
			}
		}
		i++
	}
	add(runes[start:])
	return out
}

func flattenPlaylistArtists(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, splitPlaylistArtists(value)...)
	}
	return out
}

// neteaseAlbumContinue is not a failed acquisition. It proves that NetEase did
// not publish usable audio, so the outer fallback walk may safely continue with
// the next configured source without completing the job early.
type neteaseAlbumContinue struct {
	message string
	class   string
}

func (e *neteaseAlbumContinue) Error() string { return e.message }

func (a *App) acquireNeteaseAlbum(ctx context.Context, execution *scheduler.Execution, held taskrepo.Token, job workflow.Job, plan SearchPlan) (scheduler.Outcome, error) {
	if err := ctx.Err(); err != nil {
		return scheduler.Outcome{}, err
	}
	a.recoverNeteasePlaylistIDs(ctx, job.BatchID, &plan)
	if err := ctx.Err(); err != nil {
		return scheduler.Outcome{}, err
	}
	review := func(message, class string) (scheduler.Outcome, error) {
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		return a.finishAcquire(held, job, "candidate", message, class, nil)
	}
	finishSkip := func(message string) (scheduler.Outcome, error) {
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		return a.finishSkipAcquire(held, job, message)
	}
	finishPlaylist := func(message string, receipts []publishReceipt, missing ...string) (scheduler.Outcome, error) {
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		return a.finishPlaylistStreams(held, job, receipts, message, missing...)
	}
	artist := publishComponent(firstNonEmpty(plan.AlbumArtist, plan.ExpectedArtist))
	album := publishComponent(plan.ExpectedTitle)
	directTrack := func(song *neteaseSong, fallbackReason, fallbackClass string) (scheduler.Outcome, error) {
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		if plan.PlaylistTrack == "" {
			plan.PlaylistTrack = neteasePlaylistTitle(plan)
		}
		var path, note, class string
		if song == nil {
			// The caller already performed the catalogue search. A second
			// identical request only delays the source-specific engine fallback.
			path, note, class, _ = a.stageNeteaseEngineFallback(ctx, plan, fallbackReason, fallbackClass)
		} else {
			path, note, class, _ = a.stageNeteaseSongWithEngine(ctx, plan, song)
		}
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		directTrackIdentity := playlistTrackFromPlan(plan)
		if song != nil {
			directTrackIdentity = mergePlaylistTrack(playlistTrack{
				Artist: strings.Join(song.Artists, " / "), Title: song.Name,
				Album:         firstNonEmpty(song.Album, directTrackIdentity.Album),
				NeteaseSongID: song.ID, NeteaseAlbumID: song.AlbumID,
			}, directTrackIdentity)
		}
		// 直取失败（暂时不可取、待重试）也要保留歌单原始位置绑定。
		a.ensurePlaylistPlacementForTrack(job, plan, directTrackIdentity)
		if path == "" {
			if class == downloadpolicy.ClassNoResult {
				return scheduler.Outcome{}, &neteaseAlbumContinue{
					message: note + "；网易云内置接口与下载引擎均确认无可用音源", class: class,
				}
			}
			if isTemporaryStreamFailure(class) {
				message := "网易云音频暂时不可取：" + note
				if job.SearchRetryCount >= 3 {
					return scheduler.Outcome{}, &neteaseAlbumContinue{message: message + "；已有限重试三轮", class: class}
				}
				return review(message+"；将由自动核对重试", "STREAM_RETRY")
			}
			return review(note, class)
		}
		if song != nil && song.CatalogVerified {
			// When the album endpoint was unavailable, the exact source
			// recording we just retrieved provides the comparison duration.
			if tags, err := readFLACTagsPrefix(path); err == nil && tags.StreamInfo.SampleRate != 0 {
				source := *song
				source.DurationMS = int(tags.StreamInfo.TotalSamples * 1000 / uint64(tags.StreamInfo.SampleRate))
				local := a.verifiedPlaylistAlbumTracks(a.libraryDir(), artist, album, plan.ExpectedTitle)
				if verifiedNeteaseTrackPresent(local, &source) {
					removePublishedStreamStaging(a.workPath("incoming"), path, "scraped-"+filepath.Base(path))
					return finishSkip("已核实目标曲目在库；网易云暂未提供可验证的专辑清单")
				}
			}
		}
		item, err := a.ingestPlaylistStream(ctx, job, plan, path, 1)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return scheduler.Outcome{}, ctxErr
			}
			return review(err.Error(), "STREAM_INGEST_FAILED")
		}
		return finishPlaylist("网易云发行版未确认，已按原曲兜底取到可用音频；等待发布校验", []publishReceipt{item})
	}
	if plan.PlaylistTrack == "" {
		plan.PlaylistTrack = neteasePlaylistTitle(plan)
	}
	cookie := a.neteaseCookie()
	if cookie == "" {
		return review("网易云专辑补齐需要登录", "NETEASE_AUTH_REQUIRED")
	}
	var anchor *neteaseSong
	var err error
	if plan.NeteaseSongID > 0 {
		anchor = &neteaseSong{ID: plan.NeteaseSongID, AlbumID: plan.NeteaseAlbumID, Name: plan.PlaylistTrack, Album: plan.ExpectedTitle, Artists: splitPlaylistArtists(plan.ExpectedArtist), CatalogVerified: true}
	} else if plan.NeteaseAlbumID > 0 && strings.TrimSpace(plan.ExpectedTitle) != "" {
		// Album-only NetEase jobs (multi-track subscriptions) carry the album id
		// but no song id; use the album id directly instead of searching the
		// album title as if it were a song.
		anchor = &neteaseSong{ID: 0, AlbumID: plan.NeteaseAlbumID, Name: plan.PlaylistTrack, Album: plan.ExpectedTitle, Artists: splitPlaylistArtists(plan.ExpectedArtist)}
	} else {
		anchor, err = a.neteaseSearchSong(ctx, plan)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return scheduler.Outcome{}, ctxErr
	}
	if err != nil {
		return directTrack(nil, "未核实到包含目标曲目的网易云发行版："+err.Error(), classifyNeteaseFailure(err))
	}
	if anchor == nil || anchor.AlbumID <= 0 {
		return directTrack(anchor, "未核实到包含目标曲目的网易云发行版", downloadpolicy.ClassNoResult)
	}
	raw, err := a.neteaseGet(ctx, a.neteaseBase()+"/api/v1/album/"+strconv.FormatInt(anchor.AlbumID, 10), cookie)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return scheduler.Outcome{}, ctxErr
	}
	if err != nil {
		return directTrack(anchor, "无法读取网易云专辑清单："+err.Error(), classifyNeteaseFailure(err))
	}
	tracks, err := decodeNeteaseAlbum(raw, anchor)
	if err != nil {
		return directTrack(anchor, err.Error(), classifyNeteaseFailure(err))
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return scheduler.Outcome{}, ctxErr
	}
	local := a.verifiedPlaylistAlbumTracks(a.libraryDir(), artist, album, plan.ExpectedTitle)
	receipts := make([]publishReceipt, 0, len(tracks))
	missing := []string{}
	var ingestFailure error
	temporaryFailure := false
	order := make([]int, len(tracks))
	for i := range order {
		order[i] = i
	}
	// The playlist row that created this job must be processed first. A large
	// compilation can exceed the bounded staging cache; completing every extra
	// album track before the requested one makes the whole job look stuck.
	if plan.NeteaseSongID > 0 {
		for pos, index := range order {
			if tracks[index].ID == plan.NeteaseSongID {
				copy(order[1:pos+1], order[:pos])
				order[0] = index
				break
			}
		}
	}
	for processed, index := range order {
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		song := &tracks[index]
		if plan.NeteaseTrackOnly {
			if anchor.ID > 0 && song.ID != anchor.ID {
				continue
			}
			if anchor.ID == 0 && strings.TrimSpace(plan.PlaylistTrack) != "" && normalizeKey(song.Name) != normalizeKey(plan.PlaylistTrack) {
				continue
			}
		}
		if err := execution.Checkpoint(ctx, "netease_album", float64(processed)*100/float64(len(order)), song.Name); err != nil {
			return scheduler.Outcome{}, err
		}
		if verifiedNeteaseTrackPresent(local, song) {
			continue
		}
		trackPlan := plan
		trackPlan.PlaylistTrack = song.Name
		trackPlan.NeteaseSongID = song.ID
		// 每首歌在尝试取源前先绑定原歌单位置；暂时失败进入下一轮重试时
		// 位置与任务绑定保持不变，成功入库后再由回执回调回填。
		trackIdentity := playlistTrack{
			Artist: strings.Join(song.Artists, " / "), Title: song.Name,
			Album:         firstNonEmpty(song.Album, normalizePlaylistAlbumTitle(plan.ExpectedTitle)),
			Duration:      strconv.Itoa(song.DurationMS / 1000),
			NeteaseSongID: song.ID, NeteaseAlbumID: song.AlbumID,
		}
		a.ensurePlaylistPlacementForTrack(job, trackPlan, trackIdentity)
		var path, note, class string
		if !plan.NeteaseOnly && a.qobuzEnabledAndSaved() {
			qPath, _, _, qHandled := a.tryQobuzStream(ctx, trackPlan)
			if qHandled && qPath != "" {
				path = qPath
				note = "qobuz 最高优先级无损 FLAC"
				class = downloadpolicy.ClassDownload
			}
		}
		if path == "" {
			path, note, class, _ = a.stageNeteaseSongWithEngine(ctx, trackPlan, song)
		}
		if err := ctx.Err(); err != nil {
			return scheduler.Outcome{}, err
		}
		if path == "" {
			if isTemporaryStreamFailure(class) {
				temporaryFailure = true
			}
			missing = append(missing, song.Name+"："+note)
			continue
		}
		// Ingest each staged track immediately. Holding a whole 100-track album
		// in incoming/ exhausted the SSD cache before publication could begin.
		item, err := a.ingestPlaylistStream(ctx, job, trackPlan, path, index+1)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return scheduler.Outcome{}, ctxErr
			}
			if !errors.Is(err, audiorelease.ErrConflict) && !errors.Is(err, audiorelease.ErrRejected) {
				return review(err.Error(), "STREAM_INGEST_FAILED")
			}
			ingestFailure = err
			// One rejected track must not discard the verified tracks that
			// already published. Record it as missing and let the release advance;
			// retain the publication error if no track was published.
			missing = append(missing, song.Name+"："+err.Error())
			continue
		}
		receipts = append(receipts, item)
	}
	if temporaryFailure {
		message := fmt.Sprintf("网易云音频暂时不可取；本轮已入库 %d 首，仍缺 %d 首：%s", len(receipts), len(missing), firstMissing(missing))
		if job.SearchRetryCount < 3 {
			return review(message+"；将由自动核对重试", "STREAM_RETRY")
		}
		if len(receipts) == 0 {
			if plan.NeteaseOnly {
				return finishSkip(message + "；已有限重试三轮")
			}
			return scheduler.Outcome{}, &neteaseAlbumContinue{message: message + "；已有限重试三轮", class: downloadpolicy.ClassNoResult}
		}
		return finishPlaylist(message+"；已有限重试三轮，先校验本轮已入库曲目", receipts, missing...)
	}
	if len(receipts) == 0 {
		if ingestFailure != nil {
			if neteaseIngestFailureIsTerminal(job, plan) {
				return finishSkip("网易云发行版没有可安全发布的新曲目；保留库内现有文件并自动结束：" + ingestFailure.Error())
			}
			return review(ingestFailure.Error(), "STREAM_INGEST_FAILED")
		}
		if len(missing) > 0 {
			// NetEase is the first source for a NetEase-origin playlist, not a
			// terminal source. With no published receipt, return control to the
			// outer fallback walk so MiGu, Qianqian, JOOX and later providers can
			// still acquire the target without another token request.
			message := "网易云已核实该发行版但未提供可用音频：" + missing[0]
			if plan.NeteaseOnly {
				return finishSkip(message + "；仅网易云模式已自动结束")
			}
			return scheduler.Outcome{}, &neteaseAlbumContinue{message: message, class: downloadpolicy.ClassNoResult}
		}
		if plan.NeteaseTrackOnly {
			return finishSkip("网易云歌单目标曲目已在库")
		}
		return finishSkip("网易云专辑的全部曲目已在库")
	}
	return finishPlaylist(fmt.Sprintf("网易云发行版共 %d 首，取到 %d 首可用音频，%d 首未取得；等待发布校验", len(tracks), len(receipts), len(missing)), receipts, missing...)
}

func verifiedNeteaseTrackPresent(local map[string][]string, song *neteaseSong) bool {
	return verifiedNeteaseTrackPresentWithPrecision(local, song, 0)
}

func verifiedNeteaseTrackPresentWithPrecision(local map[string][]string, song *neteaseSong, truncatedMS int64) bool {
	if song == nil || song.DurationMS <= 0 {
		return false
	}
	tolerance := int64(1500)
	if song.CatalogVerified {
		// Match padding differences only for an identified catalogue track.
		// The folder, title and credited artists must still match.
		tolerance = 3000
	}
	for _, file := range local[normalizeKey(song.Name)] {
		tags, err := readFLACTagsPrefix(file)
		if err != nil || tags.StreamInfo.SampleRate == 0 || normalizeKey(tags.Title) != normalizeKey(song.Name) || !playlistArtistsMatch(song.Artists, tags.Artists) {
			continue
		}
		duration := int64(tags.StreamInfo.TotalSamples) * 1000 / int64(tags.StreamInfo.SampleRate)
		delta := duration - int64(song.DurationMS)
		if delta >= -tolerance && delta <= tolerance+truncatedMS {
			return true
		}
	}
	return false
}
func isTemporaryStreamFailure(class string) bool {
	switch class {
	case downloadpolicy.ClassRateLimited, downloadpolicy.ClassNetwork:
		return true
	default:
		return false
	}
}

// A confirmed NetEase playlist row carries durable song and album ids. A
// library collision is then a terminal, non-destructive outcome for this
// attempt: retrying the same exact recording cannot choose a different path.
// After the bounded search retries, the same rule applies even when an older
// plan has not recovered its ids yet.
func neteaseIngestFailureIsTerminal(job workflow.Job, plan SearchPlan) bool {
	return plan.NeteaseSongID > 0 && plan.NeteaseAlbumID > 0 || job.SearchRetryCount >= 3
}
func firstMissing(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return items[0]
}
