// Package scrobble 实现 Last.fm 与 ListenBrainz 的听歌记录与正在播放协议提交。
// 它不依赖数据库；调用方提供凭据与曲目列表，并按返回的错误类别决定是否重试。
package scrobble

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/buildinfo"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

var (
	ErrInvalid        = errors.New("invalid_input")
	ErrCredential     = errors.New("invalid_credential")
	ErrUnavailable    = errors.New("upstream_unavailable")
	ErrRateLimited    = errors.New("rate_limited")
	ErrListenRejected = errors.New("upstream_rejected")
)

// Track 是一次听歌记录或正在播放通知的曲目信息。
type Track struct {
	PlayID        string `json:"play_id,omitempty"`
	Artist        string `json:"artist"`
	Title         string `json:"title"`
	Album         string `json:"album,omitempty"`
	AlbumArtist   string `json:"album_artist,omitempty"`
	RecordingMBID string `json:"recording_mbid,omitempty"`
	ReleaseMBID   string `json:"release_mbid,omitempty"`
	DurationMS    int    `json:"duration_ms,omitempty"`
	TrackNumber   int    `json:"track_number,omitempty"`
	Timestamp     int64  `json:"timestamp,omitempty"`
}

func (t Track) key(index int) string {
	if strings.TrimSpace(t.PlayID) != "" {
		return t.PlayID
	}
	return strconv.Itoa(index)
}

func (t Track) validate() error {
	if strings.TrimSpace(t.Artist) == "" || strings.TrimSpace(t.Title) == "" {
		return fmt.Errorf("%w: artist and title are required", ErrInvalid)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Last.fm

const lastBatchSize = 50

// LastFM 提交 Last.fm 协议请求。BaseURL 为空时使用官方端点。
type LastFM struct {
	HTTPClient *http.Client
	BaseURL    string
}

func (c *LastFM) client() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *LastFM) endpoint() string {
	if c != nil && strings.TrimSpace(c.BaseURL) != "" {
		return c.BaseURL
	}
	return "https://ws.audioscrobbler.com/2.0/"
}

type lastResponse struct {
	Code      int    `json:"error"`
	Message   string `json:"message"`
	Scrobbles struct {
		Scrobble json.RawMessage `json:"scrobble"`
	} `json:"scrobbles"`
	NowPlaying json.RawMessage `json:"nowplaying"`
}

func lastFailure(code int) error {
	switch code {
	case 0:
		return nil
	case 4, 9, 14, 15:
		return ErrCredential
	case 6:
		return ErrListenRejected
	case 11, 16, 29:
		return ErrRateLimited
	default:
		return ErrUnavailable
	}
}

func (c *LastFM) call(ctx context.Context, apiKey, secret string, form url.Values) (lastResponse, error) {
	if strings.TrimSpace(apiKey) == "" || strings.TrimSpace(secret) == "" {
		return lastResponse{}, ErrCredential
	}
	form.Set("api_key", apiKey)
	names := make([]string, 0, len(form))
	for name := range form {
		if name != "format" && name != "callback" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	hash := md5.New()
	for _, name := range names {
		hash.Write([]byte(name))
		hash.Write([]byte(form.Get(name)))
	}
	hash.Write([]byte(secret))
	form.Set("api_sig", hex.EncodeToString(hash.Sum(nil)))
	form.Set("format", "json")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return lastResponse{}, ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", sources.UserAgent())
	resp, err := c.client().Do(req)
	if err != nil {
		return lastResponse{}, ErrUnavailable
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return lastResponse{}, ErrUnavailable
	}
	var out lastResponse
	if err := json.Unmarshal(body, &out); err != nil {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return out, ErrCredential
		case http.StatusTooManyRequests:
			return out, ErrRateLimited
		case http.StatusBadRequest:
			return out, ErrListenRejected
		default:
			return out, ErrUnavailable
		}
	}
	if err := lastFailure(out.Code); err != nil {
		return out, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return out, ErrRateLimited
	}
	if resp.StatusCode >= 500 {
		return out, ErrUnavailable
	}
	if resp.StatusCode >= 400 {
		return out, fmt.Errorf("%w: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	return out, nil
}

// NowPlaying 发送 track.updateNowPlaying。
func (c *LastFM) NowPlaying(ctx context.Context, apiKey, secret, sessionKey string, t Track) error {
	if err := t.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(sessionKey) == "" {
		return ErrCredential
	}
	form := url.Values{"method": {"track.updateNowPlaying"}, "sk": {sessionKey}}
	form.Set("artist", t.Artist)
	form.Set("track", t.Title)
	if t.Album != "" {
		form.Set("album", t.Album)
	}
	if t.AlbumArtist != "" {
		form.Set("albumArtist", t.AlbumArtist)
	}
	if t.RecordingMBID != "" {
		form.Set("mbid", t.RecordingMBID)
	}
	if t.DurationMS > 0 {
		form.Set("duration", strconv.Itoa(t.DurationMS/1000))
	}
	if t.TrackNumber > 0 {
		form.Set("trackNumber", strconv.Itoa(t.TrackNumber))
	}
	res, err := c.call(ctx, apiKey, secret, form)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(res.NowPlaying)) == 0 {
		return ErrUnavailable
	}
	return nil
}

// IgnoredTrack 描述 Last.fm 拒绝或忽略的一条记录。
type IgnoredTrack struct {
	Key  string `json:"key"`
	Code string `json:"code"`
}

// ScrobbleResult 是 track.scrobble 的提交结果。
type ScrobbleResult struct {
	Submitted int            `json:"submitted"`
	Delivered []string       `json:"delivered"`
	Ignored   []IgnoredTrack `json:"ignored"`
}

// Scrobble 提交最多 50 首一批（超出自动分批）的听歌记录。
func (c *LastFM) Scrobble(ctx context.Context, apiKey, secret, sessionKey string, tracks []Track) (ScrobbleResult, error) {
	if len(tracks) == 0 {
		return ScrobbleResult{}, fmt.Errorf("%w: tracks are required", ErrInvalid)
	}
	if strings.TrimSpace(sessionKey) == "" {
		return ScrobbleResult{}, ErrCredential
	}
	result := ScrobbleResult{Delivered: []string{}, Ignored: []IgnoredTrack{}}
	for start := 0; start < len(tracks); start += lastBatchSize {
		end := min(start+lastBatchSize, len(tracks))
		batch := tracks[start:end]
		form := url.Values{"method": {"track.scrobble"}, "sk": {sessionKey}}
		for i, t := range batch {
			if err := t.validate(); err != nil {
				return result, err
			}
			suffix := "[" + strconv.Itoa(i) + "]"
			ts := t.Timestamp
			if ts <= 0 {
				ts = time.Now().Unix()
			}
			form.Set("timestamp"+suffix, strconv.FormatInt(ts, 10))
			form.Set("artist"+suffix, t.Artist)
			form.Set("track"+suffix, t.Title)
			for key, value := range map[string]string{
				"album": t.Album, "albumArtist": t.AlbumArtist, "mbid": t.RecordingMBID,
			} {
				if value != "" {
					form.Set(key+suffix, value)
				}
			}
			if t.TrackNumber > 0 {
				form.Set("trackNumber"+suffix, strconv.Itoa(t.TrackNumber))
			}
			if t.DurationMS > 0 {
				form.Set("duration"+suffix, strconv.Itoa(t.DurationMS/1000))
			}
		}
		res, err := c.call(ctx, apiKey, secret, form)
		if err != nil {
			return result, err
		}
		raw := bytes.TrimSpace(res.Scrobbles.Scrobble)
		if len(raw) == 0 {
			return result, ErrUnavailable
		}
		if raw[0] == '{' {
			raw = append(append([]byte{'['}, raw...), ']')
		}
		var items []struct {
			Ignored struct {
				Code string `json:"code"`
			} `json:"ignoredMessage"`
		}
		if err := json.Unmarshal(raw, &items); err != nil || len(items) != len(batch) {
			return result, ErrUnavailable
		}
		for i, item := range items {
			result.Submitted++
			code := item.Ignored.Code
			if code == "0" {
				result.Delivered = append(result.Delivered, batch[i].key(start+i))
				continue
			}
			result.Ignored = append(result.Ignored, IgnoredTrack{Key: batch[i].key(start + i), Code: code})
		}
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// ListenBrainz

const (
	listenBatchSize = 1000
	maxListenBytes  = 10240
	maxSubmitBytes  = 10240000
)

// ListenBrainz 提交 ListenBrainz 听歌记录。BaseURL 为空时使用官方端点。
type ListenBrainz struct {
	HTTPClient *http.Client
	BaseURL    string
}

func (c *ListenBrainz) client() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *ListenBrainz) endpoint() string {
	if c != nil && strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://api.listenbrainz.org"
}

type additionalInfo struct {
	Recording   string `json:"recording_mbid,omitempty"`
	Release     string `json:"release_mbid,omitempty"`
	Duration    int    `json:"duration_ms,omitempty"`
	Position    int    `json:"tracknumber,omitempty"`
	Client      string `json:"submission_client"`
	Version     string `json:"submission_client_version"`
	AlbumArtist string `json:"release_artist_name,omitempty"`
}

type listenMetadata struct {
	Artist string         `json:"artist_name"`
	Title  string         `json:"track_name"`
	Album  string         `json:"release_name,omitempty"`
	Info   additionalInfo `json:"additional_info"`
}

type listen struct {
	At    *int64         `json:"listened_at,omitempty"`
	Track listenMetadata `json:"track_metadata"`
}

type submission struct {
	Type    string            `json:"listen_type"`
	Payload []json.RawMessage `json:"payload"`
}

// ListenBrainzResult 是 submit-listens 的提交结果。
type ListenBrainzResult struct {
	Sent    int      `json:"sent"`
	Dropped []string `json:"dropped"`
	Type    string   `json:"listen_type"`
}

func clientVersion() string {
	value := buildinfo.Current().Version
	if value == "" {
		value = "dev"
	}
	return value
}

// Submit 提交 listening 事件（正在播放或历史记录）。imported=true 时使用 import 类型。
func (c *ListenBrainz) Submit(ctx context.Context, token string, tracks []Track, playing, imported bool) (ListenBrainzResult, error) {
	if strings.TrimSpace(token) == "" {
		return ListenBrainzResult{}, ErrCredential
	}
	if len(tracks) == 0 {
		return ListenBrainzResult{}, fmt.Errorf("%w: tracks are required", ErrInvalid)
	}
	if len(tracks) > listenBatchSize {
		tracks = tracks[:listenBatchSize]
	}
	payload := submission{Type: "import"}
	size := len(`{"listen_type":"playing_now","payload":[]}`)
	result := ListenBrainzResult{Dropped: []string{}}
	var submitted []string
	for i, t := range tracks {
		if err := t.validate(); err != nil {
			return result, err
		}
		item := listen{Track: listenMetadata{
			Artist: t.Artist, Title: t.Title, Album: t.Album,
			Info: additionalInfo{
				Recording: t.RecordingMBID, Release: t.ReleaseMBID, Duration: t.DurationMS,
				Position: t.TrackNumber, Client: "MusicOps", Version: clientVersion(), AlbumArtist: t.AlbumArtist,
			},
		}}
		if !playing {
			ts := t.Timestamp
			if ts <= 0 {
				ts = time.Now().Unix()
			}
			item.At = &ts
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return result, err
		}
		if len(raw) > maxListenBytes {
			result.Dropped = append(result.Dropped, t.key(i))
			continue
		}
		if size+len(raw)+1 > maxSubmitBytes {
			for j := i; j < len(tracks); j++ {
				result.Dropped = append(result.Dropped, tracks[j].key(j))
			}
			break
		}
		payload.Payload = append(payload.Payload, raw)
		submitted = append(submitted, t.key(i))
		size += len(raw) + 1
	}
	if len(submitted) == 0 {
		result.Type = "import"
		return result, nil
	}
	if playing {
		payload.Type = "playing_now"
	} else if len(submitted) == 1 && !imported {
		payload.Type = "single"
	}
	result.Type = payload.Type
	body, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint()+"/1/submit-listens", bytes.NewReader(body))
	if err != nil {
		return result, ErrUnavailable
	}
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", sources.UserAgent())
	resp, err := c.client().Do(req)
	if err != nil {
		return result, ErrUnavailable
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return result, ErrUnavailable
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return result, ErrCredential
	case http.StatusBadRequest:
		return result, ErrListenRejected
	case http.StatusTooManyRequests:
		return result, ErrRateLimited
	default:
		if resp.StatusCode >= 500 {
			return result, ErrUnavailable
		}
		return result, fmt.Errorf("%w: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	var out struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil || out.Status != "ok" {
		return result, ErrUnavailable
	}
	result.Sent = len(submitted)
	return result, nil
}
