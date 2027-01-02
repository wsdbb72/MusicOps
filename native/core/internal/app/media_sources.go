package app

// 媒体资料模块的对外接口：外部资料源（MusicBrainz、LRCLIB、Cover Art
// Archive、Fanart.tv、TheAudioDB、Wikidata、Wikipedia、Commons）、曲库文件
// 解析（library/parser）和 ffmpeg 音频分析（playback/analysis）。
//
// 所有外部查询都经过 sources.Requester 的限流、队列冷却和本地磁盘缓存；这里
// 只返回候选与客观事实，不写标签、不改曲库，也不创建下载任务。

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/artwork"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/egress"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/analysis"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/fingerprint"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/acoustid"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/commons"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/coverartarchive"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/fanarttv"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/lrclib"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/musicbrainz"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/theaudiodb"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikidata"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikipedia"
	"github.com/wsdbb72/MusicOps/native/core/internal/netproxy"
)

type mediaSources struct {
	musicbrainz *musicbrainz.Client
	lrclib      *lrclib.Client
	coverart    *coverartarchive.Client
	fanarttv    *fanarttv.Client
	theaudiodb  *theaudiodb.Client
	wikidata    *wikidata.Client
	wikipedia   *wikipedia.Client
	commons     *commons.Client
	acoustid    *acoustid.Client
}

// syncMediaEgressProxy 把 MusicOps 的统一出站代理同步给 MusicOps sources 的
// egress 客户端，避免配置了代理时外部资料源仍然直连。
func syncMediaEgressProxy() {
	active, ok := netproxy.Current()
	if !ok {
		egress.SetProxy(nil)
		return
	}
	u, err := url.Parse(active)
	if err != nil || u.Hostname() == "" {
		egress.SetProxy(nil)
		return
	}
	port := 0
	if value := u.Port(); value != "" {
		port, _ = strconv.Atoi(value)
	}
	if port <= 0 {
		if strings.EqualFold(u.Scheme, "https") {
			port = 443
		} else {
			port = 80
		}
	}
	egress.SetProxy(&egress.ProxyConfig{Scheme: strings.ToLower(u.Scheme), Host: u.Hostname(), Port: port})
}

// mediaSourceClients lazily builds the shared client set. The cache lives
// under the native state directory so repeated lookups survive restarts.
func (a *App) mediaSourceClients() *mediaSources {
	a.mediaSourcesMu.Lock()
	defer a.mediaSourcesMu.Unlock()
	if a.mediaSourcesOverride != nil {
		return a.mediaSourcesOverride
	}
	if a.mediaSourcesSet != nil {
		return a.mediaSourcesSet
	}
	syncMediaEgressProxy()
	dataDir := filepath.Join(a.Dir, "media-sources")
	keys := func(context.Context) (map[string]string, error) {
		return map[string]string{
			"project":     strings.TrimSpace(os.Getenv("MUSICOPS_FANARTTV_KEY")),
			"personal":    strings.TrimSpace(os.Getenv("MUSICOPS_FANARTTV_CLIENT_KEY")),
			"api_key":     strings.TrimSpace(os.Getenv("MUSICOPS_THEAUDIODB_KEY")),
			"application": strings.TrimSpace(os.Getenv("MUSICOPS_ACOUSTID_APPLICATION")),
			"user":        strings.TrimSpace(os.Getenv("MUSICOPS_ACOUSTID_USER")),
		}, nil
	}
	opts := sources.Options{DataDirectory: dataDir, Keys: keys}
	a.mediaSourcesSet = &mediaSources{
		musicbrainz: musicbrainz.New(opts),
		lrclib:      lrclib.New(opts),
		coverart:    coverartarchive.New(coverartarchive.Options{DataDirectory: dataDir}),
		fanarttv:    fanarttv.New(opts),
		theaudiodb:  theaudiodb.New(opts),
		wikidata:    wikidata.New(opts),
		wikipedia:   wikipedia.New(opts),
		commons:     commons.New(opts),
		acoustid:    acoustid.New(acoustid.Options{DataDirectory: dataDir, Keys: keys}),
	}
	return a.mediaSourcesSet
}

// mediaWriteSourceError maps shared source errors onto the API contract.
func mediaWriteSourceError(w http.ResponseWriter, err error) {
	var keyErr *sources.InvalidKeyError
	status, code := http.StatusBadGateway, "SOURCE_UNAVAILABLE"
	switch {
	case errors.Is(err, sources.ErrInvalidQuery):
		status, code = http.StatusBadRequest, "INVALID_QUERY"
	case errors.Is(err, sources.ErrInvalidKey), errors.As(err, &keyErr):
		status, code = http.StatusServiceUnavailable, "SOURCE_KEY_UNAVAILABLE"
	case errors.Is(err, sources.ErrNotFound):
		status, code = http.StatusNotFound, "NOT_FOUND"
	case errors.Is(err, sources.ErrRateLimited), errors.Is(err, sources.ErrTryLater):
		status, code = http.StatusTooManyRequests, "SOURCE_RATE_LIMITED"
	}
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error()})
}

// mediaSourcesHandler is GET /v1/media/sources: static declarations so a
// caller can see which capabilities and keys each merged source needs.
func (a *App) mediaSourcesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	declarations := []sources.Declaration{
		musicbrainz.Declaration(),
		lrclib.Declaration(),
		coverartarchive.Declaration(),
		fanarttv.Declaration(),
		theaudiodb.Declaration(),
		wikidata.Declaration(),
		wikipedia.Declaration(),
		commons.Declaration(),
		acoustid.Declaration(),
	}
	items := make([]map[string]any, 0, len(declarations))
	for _, d := range declarations {
		caps := make([]string, 0, len(d.Capabilities))
		for _, capability := range d.Capabilities {
			caps = append(caps, string(capability))
		}
		item := map[string]any{
			"id": d.ID, "name": d.Name, "capabilities": caps,
			"default_enabled": d.DefaultEnabled,
			"min_interval_ms": d.MinInterval.Milliseconds(),
		}
		if len(d.Keys) > 0 {
			item["keys"] = d.Keys
		}
		if len(d.OptionalKeys) > 0 {
			item["optional_keys"] = d.OptionalKeys
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "sources": items,
		"env_keys": []string{"MUSICOPS_FANARTTV_KEY", "MUSICOPS_FANARTTV_CLIENT_KEY", "MUSICOPS_THEAUDIODB_KEY", "MUSICOPS_ACOUSTID_APPLICATION", "MUSICOPS_ACOUSTID_USER"},
		"note":     "外部源结果仅为候选事实，不会自动写入标签或触发下载。Fanart.tv 与 TheAudioDB 需要通过环境变量提供 API key。",
	})
}

// mediaLyricsLookup is POST /v1/media/lyrics: exact LRCLIB lookup plus
// candidate search.
func (a *App) mediaLyricsLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Title           string `json:"title"`
		Artist          string `json:"artist"`
		Album           string `json:"album"`
		DurationSeconds int    `json:"duration"`
		Query           string `json:"query"`
		Limit           int    `json:"limit"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	title := strings.TrimSpace(body.Title)
	query := strings.TrimSpace(body.Query)
	if query != "" && title == "" {
		title = query
	}
	artist := strings.TrimSpace(body.Artist)
	if title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "至少给一个 title、query 或 artist+title"})
		return
	}
	limit := body.Limit
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	clients := a.mediaSourceClients()
	if clients.lrclib == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SOURCE_UNAVAILABLE", "error": "LRCLIB 未初始化"})
		return
	}
	ctx := r.Context()
	lyricsQuery := sources.LyricsQuery{Title: title, Artist: artist, Album: strings.TrimSpace(body.Album), DurationSeconds: body.DurationSeconds}
	var exact *sources.Lyrics
	if query == "" && artist != "" && body.DurationSeconds >= 1 {
		if found, err := clients.lrclib.LyricsFor(ctx, lyricsQuery); err == nil && (found.Synced != "" || found.Plain != "" || found.Instrumental) {
			exact = &found
		}
	}
	candidates := []sources.Lyrics{}
	searchTitle := title
	if query != "" {
		searchTitle = query
	}
	if exact == nil {
		list, err := clients.lrclib.SearchLyrics(ctx, sources.LyricsQuery{Title: searchTitle, Artist: artist, Album: strings.TrimSpace(body.Album)})
		if err != nil && !errors.Is(err, sources.ErrNotFound) {
			mediaWriteSourceError(w, err)
			return
		}
		if len(list) > limit {
			list = list[:limit]
		}
		candidates = list
	}
	views := make([]mediaLyricsView, 0, len(candidates))
	for _, item := range candidates {
		views = append(views, mediaLyricsResponse(item))
	}
	resp := map[string]any{"ok": true, "source": "lrclib", "candidates": views}
	if exact != nil {
		resp["exact"] = mediaLyricsResponse(*exact)
	}
	writeJSON(w, http.StatusOK, resp)
}

type mediaLyricsView struct {
	ID              string  `json:"id"`
	Title           string  `json:"title"`
	Artist          string  `json:"artist"`
	Album           string  `json:"album"`
	DurationSeconds float64 `json:"duration_seconds"`
	Instrumental    bool    `json:"instrumental"`
	Synced          string  `json:"synced,omitempty"`
	Plain           string  `json:"plain,omitempty"`
}

func mediaLyricsResponse(item sources.Lyrics) mediaLyricsView {
	return mediaLyricsView{
		ID: item.ID, Title: item.Title, Artist: item.Artist, Album: item.Album,
		DurationSeconds: item.DurationSeconds, Instrumental: item.Instrumental,
		Synced: item.Synced, Plain: item.Plain,
	}
}

func mediaCreditNames(credits []sources.Credit) []string {
	out := make([]string, 0, len(credits))
	for _, credit := range credits {
		if name := strings.TrimSpace(credit.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func mediaReleaseView(release sources.Release, includeTracks bool) map[string]any {
	labels := make([]map[string]any, 0, len(release.Labels))
	for _, label := range release.Labels {
		labels = append(labels, map[string]any{"name": label.Name, "catalog_number": label.CatalogNumber})
	}
	view := map[string]any{
		"id": release.ID, "title": release.Title, "disambiguation": release.Disambiguation,
		"artists": mediaCreditNames(release.Artists), "date": release.Date,
		"country": release.Country, "status": release.Status, "barcode": release.Barcode,
		"labels": labels, "track_count": release.TotalTracks, "complete": release.Complete,
		"genres": release.Genres, "group": map[string]any{
			"id": release.Group.ID, "title": release.Group.Title,
			"primary_type": release.Group.PrimaryType, "secondary_types": release.Group.SecondaryTypes,
			"first_release_date": release.Group.FirstReleaseDate,
		},
	}
	if release.ID != "" {
		view["source_url"] = "https://musicbrainz.org/release/" + release.ID
		view["cover_url"] = "https://coverartarchive.org/release/" + release.ID + "/front-250"
	}
	if len(release.Media) > 0 {
		media := make([]map[string]any, 0, len(release.Media))
		for _, medium := range release.Media {
			entry := map[string]any{
				"position": medium.Position, "format": medium.Format, "title": medium.Title,
				"track_count": medium.TrackCount,
			}
			if includeTracks {
				tracks := make([]map[string]any, 0, len(medium.Tracks))
				for _, track := range medium.Tracks {
					item := map[string]any{
						"position": track.Position, "number": track.Number, "title": track.Title,
						"length_ms": track.LengthMS, "artists": mediaCreditNames(track.Artists),
						"recording_id": track.RecordingID, "recording_title": track.RecordingTitle,
						"isrcs": track.ISRCs,
					}
					tracks = append(tracks, item)
				}
				entry["tracks"] = tracks
			}
			media = append(media, entry)
		}
		view["media"] = media
	}
	return view
}

func mediaRecordingView(recording sources.Recording) map[string]any {
	releases := make([]map[string]any, 0, len(recording.Releases))
	for _, release := range recording.Releases {
		releases = append(releases, map[string]any{
			"id": release.ID, "title": release.Title, "date": release.Date,
			"country": release.Country, "status": release.Status,
			"artists": mediaCreditNames(release.Artists),
		})
	}
	return map[string]any{
		"id": recording.ID, "title": recording.Title, "length_ms": recording.LengthMS,
		"artists": mediaCreditNames(recording.Artists), "isrcs": recording.ISRCs,
		"releases": releases,
	}
}

// mediaReleasesLookup is POST /v1/media/releases: MusicBrainz release,
// recording, barcode, catalog and ISRC lookups.
func (a *App) mediaReleasesLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		ReleaseID     string `json:"release_id"`
		Title         string `json:"title"`
		Artist        string `json:"artist"`
		TrackCount    int    `json:"track_count"`
		Barcode       string `json:"barcode"`
		CatalogNumber string `json:"catalog_number"`
		Label         string `json:"label"`
		ISRC          string `json:"isrc"`
		Recording     bool   `json:"recording"`
		DurationMS    int64  `json:"duration_ms"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	clients := a.mediaSourceClients()
	if clients.musicbrainz == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SOURCE_UNAVAILABLE", "error": "MusicBrainz 未初始化"})
		return
	}
	ctx := r.Context()
	releaseID := strings.TrimSpace(body.ReleaseID)
	if releaseID != "" {
		release, err := clients.musicbrainz.ReleaseByID(ctx, releaseID)
		if err != nil {
			mediaWriteSourceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "source": "musicbrainz", "release": mediaReleaseView(release, true)})
		return
	}
	notes := []string{}
	releases := []map[string]any{}
	recordings := []map[string]any{}
	addNotes := func(err error) bool {
		if err == nil || errors.Is(err, sources.ErrNotFound) {
			return false
		}
		mediaWriteSourceError(w, err)
		return true
	}
	if isrc := strings.TrimSpace(body.ISRC); isrc != "" {
		list, err := clients.musicbrainz.RecordingsByISRC(ctx, isrc)
		if addNotes(err) {
			return
		}
		for _, recording := range list {
			recordings = append(recordings, mediaRecordingView(recording))
		}
	}
	if barcode := strings.TrimSpace(body.Barcode); barcode != "" {
		list, err := clients.musicbrainz.ReleasesByBarcode(ctx, barcode)
		if addNotes(err) {
			return
		}
		for _, release := range list {
			releases = append(releases, mediaReleaseView(release, false))
		}
	}
	if catalog := strings.TrimSpace(body.CatalogNumber); catalog != "" {
		list, err := clients.musicbrainz.ReleasesByCatalog(ctx, catalog, strings.TrimSpace(body.Label))
		if addNotes(err) {
			return
		}
		for _, release := range list {
			releases = append(releases, mediaReleaseView(release, false))
		}
	}
	title := strings.TrimSpace(body.Title)
	if title != "" && strings.TrimSpace(body.ISRC) == "" {
		query := sources.ReleaseQuery{Title: title, Artist: strings.TrimSpace(body.Artist), TrackCount: body.TrackCount}
		list, err := clients.musicbrainz.SearchReleases(ctx, query)
		if addNotes(err) {
			return
		}
		for _, release := range list {
			releases = append(releases, mediaReleaseView(release, false))
		}
	}
	if body.Recording || strings.TrimSpace(body.ISRC) != "" {
		if title == "" {
			title = strings.TrimSpace(body.Artist)
		}
		if title != "" {
			query := sources.RecordingQuery{Title: title, Artist: strings.TrimSpace(body.Artist)}
			if body.DurationMS > 0 {
				duration := body.DurationMS
				query.LengthMS = &duration
			}
			list, err := clients.musicbrainz.SearchRecordings(ctx, query)
			if addNotes(err) {
				return
			}
			for _, recording := range list {
				recordings = append(recordings, mediaRecordingView(recording))
			}
		}
	}
	if len(releases) == 0 && len(recordings) == 0 && len(notes) == 0 {
		notes = append(notes, "没有匹配结果")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "source": "musicbrainz",
		"releases": releases, "recordings": recordings, "notes": notes,
	})
}

// mediaCoversLookup is POST /v1/media/covers: Cover Art Archive manifest
// and optional front-cover download.
func (a *App) mediaCoversLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Title  string `json:"title"`
		Artist string `json:"artist"`
		Fetch  bool   `json:"fetch"`
		Cache  bool   `json:"cache"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	kind := strings.TrimSpace(body.Kind)
	if kind == "" {
		kind = "release"
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要发行或发行组的 id"})
		return
	}
	clients := a.mediaSourceClients()
	if clients.coverart == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SOURCE_UNAVAILABLE", "error": "Cover Art Archive 未初始化"})
		return
	}
	target := sources.CoverTarget{Kind: kind, ID: id, Title: body.Title, Artist: body.Artist}
	images, err := clients.coverart.Covers(r.Context(), target)
	if err != nil {
		mediaWriteSourceError(w, err)
		return
	}
	views := make([]map[string]any, 0, len(images))
	for _, image := range images {
		views = append(views, map[string]any{
			"id": image.ID, "release_id": image.ReleaseID, "front": image.Front, "back": image.Back,
			"types": image.Types, "url": image.URL, "thumbnails": image.Thumbnails,
		})
	}
	resp := map[string]any{"ok": true, "source": "coverartarchive", "kind": kind, "id": id, "covers": views}
	if body.Fetch {
		front, err := clients.coverart.FrontCover(r.Context(), target)
		if err != nil && !errors.Is(err, sources.ErrNotFound) {
			mediaWriteSourceError(w, err)
			return
		}
		if err == nil && len(front.Data) > 0 {
			frontView := map[string]any{
				"id": front.Image.ID, "release_id": front.Image.ReleaseID, "size": front.Size,
				"content_type": http.DetectContentType(front.Data), "bytes": len(front.Data),
				"data_base64": base64.StdEncoding.EncodeToString(front.Data),
				"url":         front.Image.URL,
			}
			if body.Cache {
				store := artwork.NewStore(a.Dir)
				stored, wrote, publishErr := store.Publish(front.Data)
				if publishErr != nil {
					writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "ARTWORK_INVALID", "error": publishErr.Error()})
					return
				}
				frontView["cache"] = map[string]any{
					"storage_key": stored.Key, "mime_type": stored.MIMEType,
					"width": stored.Width, "height": stored.Height, "written": wrote,
				}
				resp["artwork_url"] = "/v1/media/artwork/" + stored.Key
			}
			resp["front"] = frontView
		} else {
			resp["note"] = "未找到可下载的主封面"
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// mediaArtworkGet is GET /v1/media/artwork/{key}: serve a cached content-addressed cover.
func (a *App) mediaArtworkGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	key := strings.TrimSpace(r.PathValue("key"))
	if profile := listening.ProfileFrom(r); profile.UserID != "" {
		if !profile.HasScope(listening.ScopeListeningRead) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"code":  "FORBIDDEN_SCOPE",
				"field": "scopes",
				"error": "当前个人令牌缺少 listening:read 权限",
			})
			return
		}
		if !personalArtworkKeyPattern.MatchString(key) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "invalid artwork key"})
			return
		}
	}
	store := artwork.NewStore(a.Dir)
	resource, err := store.Lookup(key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	etag := `"` + resource.ID + `"`
	w.Header().Set("ETag", etag)
	// 内容寻址文件不会变化，允许长期缓存并支持条件请求直接返回 304。
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	data, err := store.Read(resource)
	if err != nil {
		w.Header().Del("ETag")
		w.Header().Del("Cache-Control")
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND"})
		return
	}
	w.Header().Set("Content-Type", resource.MIMEType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// mediaArtistMediaLookup is POST /v1/media/artist-media: artist links,
// biography and portrait from Wikidata/Wikipedia/Commons/Fanart.tv/TheAudioDB.
func (a *App) mediaArtistMediaLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		MBID       string `json:"mbid"`
		WikidataID string `json:"wikidata_id"`
		Name       string `json:"name"`
		Lang       string `json:"lang"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	mbid := strings.ToLower(strings.TrimSpace(body.MBID))
	wikidataID := strings.TrimSpace(body.WikidataID)
	if mbid == "" && wikidataID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "至少提供 mbid 或 wikidata_id"})
		return
	}
	lang := strings.ToLower(strings.TrimSpace(body.Lang))
	if lang != "en" {
		lang = "zh"
	}
	clients := a.mediaSourceClients()
	if clients.wikidata == nil && clients.musicbrainz == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SOURCE_UNAVAILABLE", "error": "艺人资料源未初始化"})
		return
	}
	ctx := r.Context()
	notes := []string{}
	links := sources.ArtistLinks{Name: strings.TrimSpace(body.Name), MBID: mbid, WikidataID: wikidataID}
	if mbid != "" && clients.musicbrainz != nil {
		if resolved, err := clients.musicbrainz.ArtistLinks(ctx, links); err == nil {
			links = resolved
		} else if !errors.Is(err, sources.ErrNotFound) && !errors.Is(err, sources.ErrInvalidQuery) {
			notes = append(notes, "musicbrainz: "+err.Error())
		}
	}
	if clients.wikidata != nil {
		if resolved, err := clients.wikidata.ArtistLinks(ctx, links); err == nil {
			links = resolved
		} else if !errors.Is(err, sources.ErrNotFound) && !errors.Is(err, sources.ErrInvalidQuery) {
			notes = append(notes, "wikidata: "+err.Error())
		}
	}
	resp := map[string]any{
		"ok": true,
		"links": map[string]any{
			"name": links.Name, "mbid": links.MBID, "wikidata_id": links.WikidataID,
			"commons_file": links.CommonsFile, "wikipedia_zh": links.WikipediaZH, "wikipedia_en": links.WikipediaEN,
		},
	}
	if clients.wikipedia != nil {
		if bio, err := clients.wikipedia.ArtistBio(ctx, links, lang); err == nil && bio.Text != "" {
			resp["bio"] = a.mediaBioViewWithTranslation(ctx, links.Name, bio)
		} else if err != nil && !errors.Is(err, sources.ErrNotFound) && !errors.Is(err, sources.ErrInvalidQuery) {
			notes = append(notes, "wikipedia: "+err.Error())
		}
	}
	if _, ok := resp["bio"]; !ok && clients.theaudiodb != nil && links.MBID != "" {
		if bio, err := clients.theaudiodb.ArtistBio(ctx, links, lang); err == nil && bio.Text != "" {
			resp["bio"] = a.mediaBioViewWithTranslation(ctx, links.Name, bio)
		} else if err != nil && !errors.Is(err, sources.ErrNotFound) && !errors.Is(err, sources.ErrInvalidKey) && !errors.Is(err, sources.ErrInvalidQuery) {
			notes = append(notes, "theaudiodb: "+err.Error())
		}
	}
	imageSet := false
	imageCandidates := []func(context.Context, sources.ArtistLinks) (sources.ArtistImage, error){}
	if clients.fanarttv != nil && links.MBID != "" {
		imageCandidates = append(imageCandidates, clients.fanarttv.ArtistImage)
	}
	if clients.commons != nil && links.CommonsFile != "" {
		imageCandidates = append(imageCandidates, clients.commons.ArtistImage)
	}
	if clients.theaudiodb != nil && links.MBID != "" {
		imageCandidates = append(imageCandidates, clients.theaudiodb.ArtistImage)
	}
	for _, finder := range imageCandidates {
		image, err := finder(ctx, links)
		if err != nil {
			if errors.Is(err, sources.ErrNotFound) || errors.Is(err, sources.ErrInvalidKey) || errors.Is(err, sources.ErrInvalidQuery) {
				continue
			}
			notes = append(notes, "artist image: "+err.Error())
			continue
		}
		if len(image.Data) == 0 {
			continue
		}
		resp["image"] = map[string]any{
			"id": image.ID, "source": image.Source, "source_url": image.SourceURL,
			"author": image.Author, "license": image.License, "license_url": image.LicenseURL,
			"content_type": http.DetectContentType(image.Data), "bytes": len(image.Data),
			"data_base64": base64.StdEncoding.EncodeToString(image.Data),
		}
		imageSet = true
		break
	}
	_ = imageSet
	if len(notes) > 0 {
		resp["notes"] = notes
	}
	writeJSON(w, http.StatusOK, resp)
}

func mediaBioView(bio sources.ArtistBio) map[string]any {
	return map[string]any{
		"id": bio.ID, "text": bio.Text, "lang": bio.Lang,
		"source": bio.Source, "source_url": bio.SourceURL,
		"author": bio.Author, "license": bio.License, "license_url": bio.LicenseURL,
	}
}

// mediaBioViewWithTranslation keeps the source bio untouched and adds a
// Simplified Chinese translation when the AI is configured and the bio is not
// already Chinese. Translation is best-effort and never blocks the lookup.
func (a *App) mediaBioViewWithTranslation(ctx context.Context, artist string, bio sources.ArtistBio) map[string]any {
	view := mediaBioView(bio)
	if zh := a.translateMetadataText(ctx, bio.Text, "音乐艺人简介："+strings.TrimSpace(artist),
		"这是音乐艺人简介，请忠实翻译并概括为简体中文（约30-120字），保留人名、乐队名、专辑名、曲名等专有名词，不添加原文没有的信息。"); zh != "" {
		view["text_zh"] = lrc.AppendMusicOpsTextAttribution(zh)
		view["lang_zh"] = "zh-CN"
	}
	return view
}

// resolveLibraryRelative resolves a slash-separated relative path under the
// effective library root and rejects anything that escapes the root.
func (a *App) resolveLibraryRelative(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.ContainsRune(rel, 0) {
		return "", errors.New("文件路径为空")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("文件路径必须是曲库内的相对路径")
	}
	root := a.libraryDir()
	full := filepath.Join(root, clean)
	if !insideDir(root, full) {
		return "", errors.New("文件路径超出曲库目录")
	}
	// insideDir 的字典序检查会放过目录内指向外部的符号链接；这里解析真实路径再比对。
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", err
	}
	if !insideResolved(canonicalPath(root), realFull) {
		return "", errors.New("文件路径超出曲库目录")
	}
	info, err := os.Stat(realFull)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("目标不是普通文件")
	}
	return realFull, nil
}

// mediaParseFile is POST /v1/media/parse: parse one library audio file
// with the merged MusicOps tag/container parser.
func (a *App) mediaParseFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Path           string `json:"path"`
		IncludeArtwork bool   `json:"include_artwork"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	full, err := a.resolveLibraryRelative(body.Path)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	observation, err := parser.ParseAudioFile(full)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "PARSE_FAILED", "error": err.Error()})
		return
	}
	view := map[string]any{
		"format": observation.Format, "title": observation.Title, "artist": observation.Artist,
		"album": observation.Album, "album_artist": observation.AlbumArtist,
		"compilation": observation.Compilation, "track_number": observation.TrackNumber,
		"disc_number": observation.DiscNumber, "duration_seconds": observation.DurationSeconds,
		"codec": observation.Codec, "bit_depth": observation.BitDepth, "sample_rate": observation.SampleRate,
		"channels": observation.Channels, "bitrate": observation.Bitrate, "year": observation.Year,
		"genres": observation.Genres, "work": observation.Work, "movement_name": observation.MovementName,
		"movement_number": observation.MovementNumber, "catalog": observation.Catalog,
		"isrc": observation.ISRC, "identifiers": observation.Identifiers,
		"source_kind": observation.SourceKind, "inferred": observation.Inferred,
		"album_type_tags": observation.AlbumTypeTags, "media_type": observation.MediaType,
		"country": observation.Country, "status": observation.Status, "language": observation.Language,
		"script": observation.Script, "medium_title": observation.MediumTitle, "edition": observation.Edition,
		"label": observation.Label, "barcode": observation.Barcode, "credits": observation.Credits,
		"artist_tag_evidence": observation.ArtistTagEvidence,
		"content_fingerprint": observation.ContentFingerprint,
		"artwork": map[string]any{
			"present": len(observation.Artwork) > 0, "mime": observation.ArtworkMIME,
			"bytes": len(observation.Artwork),
		},
		"lyrics": map[string]any{
			"present": observation.Lyrics != "", "source": observation.LyricsSource,
			"length": len([]rune(observation.Lyrics)),
		},
	}
	if body.IncludeArtwork && len(observation.Artwork) > 0 {
		if art, ok := view["artwork"].(map[string]any); ok {
			art["data_base64"] = base64.StdEncoding.EncodeToString(observation.Artwork)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": filepath.ToSlash(body.Path), "observation": view})
}

// mediaAnalyzeFile is POST /v1/media/analyze: ffmpeg loudness, peak,
// silence and waveform analysis for one library file.
func (a *App) mediaAnalyzeFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Path     string `json:"path"`
		CueIndex *int32 `json:"cue_index"`
		CueEnd   *int32 `json:"cue_end"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	full, err := a.resolveLibraryRelative(body.Path)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	ctx := r.Context()
	analyzer, err := analysis.Open(ctx, "")
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "ANALYSIS_UNAVAILABLE", "error": err.Error()})
		return
	}
	file, err := os.Open(full)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": err.Error()})
		return
	}
	defer file.Close()
	result, err := analyzer.Analyze(ctx, file, body.CueIndex, body.CueEnd)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "ANALYSIS_FAILED", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "version": analyzer.Version(), "ffmpeg_version": analyzer.FFmpegVersion(),
		"integrated_lufs": result.IntegratedLUFS, "true_peak_dbtp": result.TruePeakDBTP,
		"loudness_range_lu": result.LoudnessRangeLU, "sample_peak_dbfs": result.SamplePeakDBFS,
		"duration_ms": result.DurationMS, "leading_silence_ms": result.LeadingSilenceMS,
		"trailing_silence_ms": result.TrailingSilenceMS,
		"waveform_base64":     base64.StdEncoding.EncodeToString(result.Waveform),
		"replaygain":          mediaReplayGainView(result),
	})
}

// mediaIdentify is POST /v1/media/identify: compute a Chromaprint
// fingerprint for a library file (or accept one directly) and ask AcoustID for
// MusicBrainz recording/release matches. Requires ffmpeg + fpcalc and
// MUSICOPS_ACOUSTID_APPLICATION / MUSICOPS_ACOUSTID_USER.
func (a *App) mediaIdentify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Path            string `json:"path"`
		Fingerprint     string `json:"fingerprint"`
		DurationSeconds int    `json:"duration"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	ctx := r.Context()
	fingerprintValue := strings.TrimSpace(body.Fingerprint)
	durationSeconds := body.DurationSeconds
	if strings.TrimSpace(body.Path) != "" {
		full, err := a.resolveLibraryRelative(body.Path)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, os.ErrNotExist) {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		observation, parseErr := parser.ParseAudioFile(full)
		if parseErr != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "PARSE_FAILED", "error": parseErr.Error()})
			return
		}
		if durationSeconds <= 0 {
			durationSeconds = int(observation.DurationSeconds + 0.5)
		}
		fp, err := fingerprint.Open(ctx, "", "")
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "FINGERPRINT_UNAVAILABLE", "error": err.Error()})
			return
		}
		file, openErr := os.Open(full)
		if openErr != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": openErr.Error()})
			return
		}
		defer file.Close()
		value, err := fp.File(ctx, file, nil, nil)
		if err != nil {
			status, code := http.StatusUnprocessableEntity, "FINGERPRINT_FAILED"
			if errors.Is(err, fingerprint.ErrTooShort) {
				status, code = http.StatusUnprocessableEntity, "AUDIO_TOO_SHORT"
			}
			writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error()})
			return
		}
		fingerprintValue = value
	}
	if fingerprintValue == "" || durationSeconds < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要曲库内 path，或提供 fingerprint 与 duration"})
		return
	}
	clients := a.mediaSourceClients()
	if clients.acoustid == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SOURCE_UNAVAILABLE", "error": "AcoustID 未初始化"})
		return
	}
	matches, err := clients.acoustid.LookupFingerprint(ctx, sources.Fingerprint{Value: fingerprintValue, DurationSeconds: durationSeconds})
	if err != nil {
		if errors.Is(err, sources.ErrInvalidKey) || strings.Contains(err.Error(), "invalid_key") {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ok": false, "code": "SOURCE_KEY_UNAVAILABLE", "error": err.Error(),
				"fingerprint": fingerprintValue, "duration": durationSeconds,
			})
			return
		}
		mediaWriteSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "source": "acoustid",
		"fingerprint": fingerprintValue, "duration": durationSeconds, "matches": matches,
	})
}
