package app

// 听歌记录与正在播放：封装 Last.fm 与 ListenBrainz 协议提交，凭据优先取请求
// 字段，其次取环境变量；绝不回显或记录凭据。只做协议转发，不落库、不改标签。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/listening"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/egress"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/scrobble"
)

type mediaScrobbleTrack struct {
	scrobble.Track
	PlayedSeconds *float64 `json:"played_seconds,omitempty"`
}

type mediaScrobbleSkipped struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// mediaScrobbleClient 返回用于听歌记录转发的 HTTP 客户端。测试可注入
// mediaScrobbleHTTPClient；生产环境惰性构造带地址策略、超时与出站代理的 egress 客户端。
func (a *App) mediaScrobbleClient() *http.Client {
	if a.mediaScrobbleHTTPClient != nil {
		return a.mediaScrobbleHTTPClient
	}
	a.mediaScrobbleMu.Lock()
	defer a.mediaScrobbleMu.Unlock()
	if a.mediaScrobbleEgress != nil {
		return a.mediaScrobbleEgress
	}
	syncMediaEgressProxy()
	client, err := egress.NewClient(egress.Options{
		Policy: egress.PublicOnly, MaxRedirects: 0, Timeout: 30 * time.Second,
	})
	if err != nil {
		return http.DefaultClient
	}
	a.mediaScrobbleEgress = client
	return client
}

func mediaScrobbleTrackKey(track scrobble.Track, index int) string {
	if key := strings.TrimSpace(track.PlayID); key != "" {
		return key
	}
	return strconv.Itoa(index)
}

// mediaFilterScrobbleTracks 校验 played_seconds，并在 require_threshold 时按
// 播放门槛过滤（门槛 T = min(时长/2, 240 秒)，容差 1 秒；时长未知时只校验数值范围）。
func mediaFilterScrobbleTracks(input []mediaScrobbleTrack, playing, requireThreshold bool) ([]scrobble.Track, []mediaScrobbleSkipped, error) {
	tracks := make([]scrobble.Track, 0, len(input))
	skipped := []mediaScrobbleSkipped{}
	for i, item := range input {
		key := mediaScrobbleTrackKey(item.Track, i)
		track := item.Track
		if strings.TrimSpace(track.PlayID) == "" {
			// 保留原始下标作为结果键，跳过项不会让后续曲目的结果键错位。
			track.PlayID = key
		}
		if playing {
			tracks = append(tracks, track)
			continue
		}
		if item.PlayedSeconds != nil && !listening.ValidPlayedSeconds(*item.PlayedSeconds) {
			return nil, nil, fmt.Errorf("%w: 第 %d 首 played_seconds 需为大于 0 且不超过 86400 的秒数", scrobble.ErrInvalid, i+1)
		}
		if requireThreshold {
			if item.PlayedSeconds == nil {
				skipped = append(skipped, mediaScrobbleSkipped{Key: key, Reason: "missing_played_seconds"})
				continue
			}
			durationSeconds := 0.0
			if item.DurationMS > 0 {
				durationSeconds = float64(item.DurationMS) / 1000
			}
			if !listening.MeetsThreshold(durationSeconds, *item.PlayedSeconds) {
				skipped = append(skipped, mediaScrobbleSkipped{Key: key, Reason: "below_threshold"})
				continue
			}
		}
		tracks = append(tracks, track)
	}
	return tracks, skipped, nil
}

func mediaWriteScrobbleError(w http.ResponseWriter, err error) {
	status, code := http.StatusBadGateway, "SCROBBLE_UPSTREAM_UNAVAILABLE"
	switch {
	case errors.Is(err, scrobble.ErrInvalid):
		status, code = http.StatusBadRequest, "INVALID_REQUEST"
	case errors.Is(err, scrobble.ErrCredential):
		status, code = http.StatusUnprocessableEntity, "INVALID_CREDENTIAL"
	case errors.Is(err, scrobble.ErrListenRejected):
		status, code = http.StatusUnprocessableEntity, "SCROBBLE_REJECTED"
	case errors.Is(err, scrobble.ErrRateLimited):
		status, code = http.StatusTooManyRequests, "SCROBBLE_RATE_LIMITED"
	}
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error()})
}

func mediaEnvOr(value, envName string) string {
	if strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(os.Getenv(envName))
}

func mediaEnvConfigured(name string) bool {
	return strings.TrimSpace(os.Getenv(name)) != ""
}

// mediaScrobbleStatus is GET /v1/media/scrobble/status.
func (a *App) mediaScrobbleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"lastfm": map[string]any{
			"configured": mediaEnvConfigured("MUSICOPS_LASTFM_API_KEY") && mediaEnvConfigured("MUSICOPS_LASTFM_SHARED_SECRET") && mediaEnvConfigured("MUSICOPS_LASTFM_SESSION_KEY"),
			"env":        []string{"MUSICOPS_LASTFM_API_KEY", "MUSICOPS_LASTFM_SHARED_SECRET", "MUSICOPS_LASTFM_SESSION_KEY"},
			"endpoint":   "https://ws.audioscrobbler.com/2.0/",
		},
		"listenbrainz": map[string]any{
			"configured": mediaEnvConfigured("MUSICOPS_LISTENBRAINZ_TOKEN"),
			"env":        []string{"MUSICOPS_LISTENBRAINZ_TOKEN"},
			"endpoint":   "https://api.listenbrainz.org",
		},
		"note": "凭据也可在单次请求中以 api_key/shared_secret/session_key 或 token 传入；接口不会保存或回显凭据。",
	})
}

// mediaScrobbleLastFM is POST /v1/media/scrobble/lastfm.
func (a *App) mediaScrobbleLastFM(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Playing          bool                 `json:"playing"`
		RequireThreshold bool                 `json:"require_threshold"`
		APIKey           string               `json:"api_key"`
		SharedSecret     string               `json:"shared_secret"`
		SessionKey       string               `json:"session_key"`
		Tracks           []mediaScrobbleTrack `json:"tracks"`
	}
	if err := decodeLimit(r, &body, 4<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	apiKey := mediaEnvOr(body.APIKey, "MUSICOPS_LASTFM_API_KEY")
	secret := mediaEnvOr(body.SharedSecret, "MUSICOPS_LASTFM_SHARED_SECRET")
	sessionKey := mediaEnvOr(body.SessionKey, "MUSICOPS_LASTFM_SESSION_KEY")
	if apiKey == "" || secret == "" || sessionKey == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "code": "INVALID_REQUEST",
			"error": "缺少 Last.fm 凭据：需要 api_key、shared_secret、session_key（或环境变量 MUSICOPS_LASTFM_API_KEY / MUSICOPS_LASTFM_SHARED_SECRET / MUSICOPS_LASTFM_SESSION_KEY）",
		})
		return
	}
	if len(body.Tracks) == 0 || len(body.Tracks) > 1000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "tracks 需要 1 到 1000 首"})
		return
	}
	tracks, skipped, filterErr := mediaFilterScrobbleTracks(body.Tracks, body.Playing, body.RequireThreshold)
	if filterErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": filterErr.Error()})
		return
	}
	client := &scrobble.LastFM{HTTPClient: a.mediaScrobbleClient(), BaseURL: a.mediaLastFMBase}
	if body.Playing {
		if err := client.NowPlaying(r.Context(), apiKey, secret, sessionKey, tracks[0]); err != nil {
			mediaWriteScrobbleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "lastfm", "playing": true, "submitted": 1})
		return
	}
	if len(tracks) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "service": "lastfm", "playing": false,
			"submitted": 0, "delivered": []string{}, "ignored": []scrobble.IgnoredTrack{},
			"skipped": skipped, "skipped_count": len(skipped),
		})
		return
	}
	result, err := client.Scrobble(r.Context(), apiKey, secret, sessionKey, tracks)
	if err != nil {
		mediaWriteScrobbleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "service": "lastfm", "playing": false,
		"submitted": result.Submitted, "delivered": result.Delivered, "ignored": result.Ignored,
		"skipped": skipped, "skipped_count": len(skipped),
	})
}

// mediaScrobbleListenBrainz is POST /v1/media/scrobble/listenbrainz.
func (a *App) mediaScrobbleListenBrainz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Playing          bool                 `json:"playing"`
		Imported         bool                 `json:"imported"`
		RequireThreshold bool                 `json:"require_threshold"`
		Token            string               `json:"token"`
		Tracks           []mediaScrobbleTrack `json:"tracks"`
	}
	if err := decodeLimit(r, &body, 4<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	token := mediaEnvOr(body.Token, "MUSICOPS_LISTENBRAINZ_TOKEN")
	if token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "code": "INVALID_REQUEST",
			"error": "缺少 ListenBrainz 凭据：需要 token 或环境变量 MUSICOPS_LISTENBRAINZ_TOKEN",
		})
		return
	}
	if len(body.Tracks) == 0 || len(body.Tracks) > 1000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "tracks 需要 1 到 1000 首"})
		return
	}
	tracks, skipped, filterErr := mediaFilterScrobbleTracks(body.Tracks, body.Playing, body.RequireThreshold)
	if filterErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": filterErr.Error()})
		return
	}
	if len(tracks) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "service": "listenbrainz", "playing": false,
			"submitted": 0, "dropped": []string{}, "listen_type": "",
			"skipped": skipped, "skipped_count": len(skipped),
		})
		return
	}
	if body.Playing && len(tracks) > 1 {
		// ListenBrainz 的 playing_now 只接受单条正在播放记录。
		tracks = tracks[:1]
	}
	client := &scrobble.ListenBrainz{HTTPClient: a.mediaScrobbleClient(), BaseURL: a.mediaListenBrainzBase}
	result, err := client.Submit(r.Context(), token, tracks, body.Playing, body.Imported)
	if err != nil {
		mediaWriteScrobbleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "service": "listenbrainz", "playing": body.Playing,
		"submitted": result.Sent, "dropped": result.Dropped, "listen_type": result.Type,
		"skipped": skipped, "skipped_count": len(skipped),
	})
}
