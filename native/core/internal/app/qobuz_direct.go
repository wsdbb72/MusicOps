package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
)

func sanitizeDownloadFilename(name string) string {
	replacer := strings.NewReplacer(
		"/", "_", "\\", "_", ":", "_", "*", "_",
		"?", "_", "\"", "", "<", "_", ">", "_", "|", "_",
		"\r", " ", "\n", " ",
	)
	out := strings.TrimSpace(replacer.Replace(name))
	if out == "" {
		return "track"
	}
	// Truncate on a rune boundary: cutting mid-rune would send invalid UTF-8
	// in the Content-Disposition header.
	if len(out) > 160 {
		cut := 160
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = strings.TrimSpace(out[:cut])
		if out == "" {
			return "track"
		}
	}
	return out
}

// rfc5987Encode percent-encodes a filename* value as RFC 5987 requires:
// everything except attr-char (ALPHA / DIGIT / "!#$&+-.^_`|~") is escaped, so
// strict clients keep the name instead of discarding the header.
func rfc5987Encode(value string) string {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			out.WriteByte(c)
		case strings.IndexByte("!#$&+-.^_`|~", c) >= 0:
			out.WriteByte(c)
		default:
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

// qobuzDirectSearchHandler 处理 GET /v1/qobuz/search：直连已配置的 Qobuz 检索无损候选，不写入曲库或任务队列。
func (a *App) qobuzDirectSearchHandler(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少查询参数 q"})
		return
	}
	limit := 8
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 && n <= 30 {
			limit = n
		}
	}
	creds, ok := a.loadQobuzCredentials()
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "未配置 Qobuz 凭据"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	client := a.qobuzClientFor()
	token, _, err := client.ResolveToken(ctx, creds)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Qobuz 认证失败：" + err.Error()})
		return
	}
	tracks, err := client.SearchTracks(ctx, token, query, limit)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Qobuz 检索失败：" + err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(tracks))
	for _, tr := range tracks {
		if !tr.Streamable || strings.TrimSpace(tr.ID) == "" {
			continue
		}
		items = append(items, map[string]any{
			"id":          tr.ID,
			"title":       tr.Title,
			"artist":      tr.Artist,
			"album":       tr.Album,
			"duration":    tr.Duration,
			"hires":       tr.HiresStreamable,
			"bit_depth":   tr.MaxBitDepth,
			"sample_rate": tr.MaxSamplingRate,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "query": query, "items": items})
}

// qobuzDirectDownloadHandler 处理 GET/POST /v1/qobuz/direct-download：
// 通过 MusicOps 已配置的 Qobuz 凭据直接下载指定音乐并返回音频文件流，不走完整入库流程。
func (a *App) qobuzDirectDownloadHandler(w http.ResponseWriter, r *http.Request) {
	var params struct {
		TrackID  string `json:"track_id"`
		Query    string `json:"query"`
		Q        string `json:"q"`
		Artist   string `json:"artist"`
		Title    string `json:"title"`
		FormatID int    `json:"format_id"`
	}
	if r.Method == http.MethodPost {
		if err := decode(r, &params); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
		if strings.TrimSpace(params.Query) == "" {
			params.Query = params.Q
		}
	} else {
		q := r.URL.Query()
		params.TrackID = strings.TrimSpace(q.Get("track_id"))
		params.Query = strings.TrimSpace(q.Get("q"))
		if params.Query == "" {
			params.Query = strings.TrimSpace(q.Get("query"))
		}
		params.Artist = strings.TrimSpace(q.Get("artist"))
		params.Title = strings.TrimSpace(q.Get("title"))
		if rawFmt := strings.TrimSpace(q.Get("format_id")); rawFmt != "" {
			if n, err := strconv.Atoi(rawFmt); err == nil {
				params.FormatID = n
			}
		}
	}

	params.TrackID = strings.TrimSpace(params.TrackID)
	params.Query = strings.TrimSpace(params.Query)
	params.Artist = strings.TrimSpace(params.Artist)
	params.Title = strings.TrimSpace(params.Title)
	if params.Query == "" && (params.Artist != "" || params.Title != "") {
		params.Query = strings.TrimSpace(params.Artist + " " + params.Title)
	}
	if params.TrackID == "" && params.Query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请提供 track_id 或 q/query（或 artist + title）"})
		return
	}

	creds, ok := a.loadQobuzCredentials()
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "未配置 Qobuz 凭据"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	client := a.qobuzClientFor()
	token, _, err := client.ResolveToken(ctx, creds)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Qobuz 认证失败：" + err.Error()})
		return
	}

	trackID := params.TrackID
	artistName := params.Artist
	trackTitle := params.Title
	if trackID == "" {
		tracks, err := client.SearchTracks(ctx, token, params.Query, 15)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "Qobuz 检索失败：" + err.Error()})
			return
		}
		plan := SearchPlan{
			Query:          params.Query,
			ExpectedArtist: params.Artist,
			ExpectedTitle:  params.Title,
		}
		if plan.ExpectedTitle == "" {
			plan.ExpectedTitle = params.Query
		}
		ranked := rankQobuzTracks(plan, tracks)
		var picked *qobuz.Track
		if len(ranked) > 0 {
			picked = &ranked[0]
		} else if params.Artist != "" && params.Title != "" {
			// Qobuz 可能只登记艺人本名（如 Tim Bergling 而非 Avicii），且专辑
			// 艺人字段同样缺失别名；严格匹配失败后退回到仅按标题与版本严格
			// 匹配，由 Qobuz 的相关度顺序决定候选。
			relaxedPlan := plan
			relaxedPlan.ExpectedArtist = ""
			relaxed := rankQobuzTracks(relaxedPlan, tracks)
			if len(relaxed) > 0 {
				picked = &relaxed[0]
			}
		} else if params.Artist == "" && params.Title == "" {
			// 仅泛化关键词查询才退回首个可用结果；显式指定歌手/标题时必须命中核实后的候选。
			for i := range tracks {
				if tracks[i].Streamable && strings.TrimSpace(tracks[i].ID) != "" {
					picked = &tracks[i]
					break
				}
			}
		}
		if picked == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Qobuz 未找到匹配的可用无损曲目"})
			return
		}
		trackID = picked.ID
		artistName = picked.Artist
		trackTitle = picked.Title
	}

	maxFormat := qobuz.NormalizeMaxFormatID(creds.MaxFormatID)
	if params.FormatID > 0 {
		maxFormat = qobuz.NormalizeMaxFormatID(params.FormatID)
	}
	fileRes, err := client.GetBestLosslessFileURL(ctx, token, trackID, maxFormat)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "获取 Qobuz 下载流失败：" + err.Error()})
		return
	}

	maxBytes := a.incomingLimitOverride
	if maxBytes <= 0 {
		maxBytes = 256 << 20
	}
	body, err := client.DownloadAudio(ctx, fileRes.URL, maxBytes)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "下载 Qobuz 音频流失败：" + err.Error()})
		return
	}

	baseName := trackTitle
	if artistName != "" && trackTitle != "" {
		baseName = artistName + " - " + trackTitle
	} else if baseName == "" {
		baseName = "qobuz-" + trackID
	}
	ext := ".flac"
	contentType := "audio/flac"
	if strings.Contains(strings.ToLower(fileRes.MimeType), "mpeg") || strings.Contains(strings.ToLower(fileRes.MimeType), "mp3") {
		ext = ".mp3"
		contentType = "audio/mpeg"
	}
	fileName := sanitizeDownloadFilename(baseName) + ext
	asciiFallback := "qobuz-" + sanitizeDownloadFilename(trackID) + ext

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFallback, rfc5987Encode(fileName)))
	w.Header().Set("X-MusicOps-Track-ID", trackID)
	if artistName != "" {
		w.Header().Set("X-MusicOps-Track-Artist", url.QueryEscape(artistName))
	}
	if trackTitle != "" {
		w.Header().Set("X-MusicOps-Track-Title", url.QueryEscape(trackTitle))
	}
	w.Header().Set("X-MusicOps-Bit-Depth", strconv.Itoa(fileRes.BitDepth))
	w.Header().Set("X-MusicOps-Sample-Rate", fmt.Sprintf("%.1f", fileRes.SamplingRate))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
