// Package qobuz implements a pure-Go Qobuz lossless/Hi-Res track search and
// download client modeled after streamrip and qobuz-dl.
//
// It extracts the web player's app_id and candidate signing secrets from
// play.qobuz.com, authenticates via a user_auth_token (or legacy email/password
// login when accepted), signs track/getFileUrl requests, and downloads verified
// lossless FLAC streams (24-bit/192kHz -> 24-bit/96kHz -> 16-bit/44.1kHz).
package qobuz

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultWebBaseURL = "https://play.qobuz.com"
	DefaultAPIBaseURL = "https://www.qobuz.com/api.json/0.2"
	DefaultUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:128.0) Gecko/20100101 Firefox/128.0"

	FormatMP3         = 5
	FormatFLAC16      = 6  // 16-bit / 44.1 kHz CD FLAC
	FormatFLAC24_96   = 7  // 24-bit / <= 96 kHz Hi-Res FLAC
	FormatFLAC24_192  = 27 // 24-bit / <= 192 kHz Hi-Res FLAC
	defaultProbeTrack = "19512574"
)

var (
	ErrAuthRequired = errors.New("qobuz: authentication required or token expired")
	ErrRateLimited  = errors.New("qobuz: rate limited")
	ErrNoLossless   = errors.New("qobuz: no full lossless stream available")
	ErrBundleParse  = errors.New("qobuz: failed to extract app_id or secrets from web bundle")
	ErrTooLarge     = errors.New("qobuz: audio payload exceeds size limit")
	ErrInvalidAudio = errors.New("qobuz: downloaded payload is not FLAC audio")
)

var (
	reBundleScript = regexp.MustCompile(`<script[^>]+src="(/resources/\d+\.\d+\.\d+-[a-z]\d{3}/bundle\.js)"`)
	reAppID        = regexp.MustCompile(`production:\{api:\{appId:"(\d{9})",appSecret:"\w{32}"`)
	reInitialSeed  = regexp.MustCompile(`[a-z]\.initialSeed\("([\w=]+)",window\.utimezone\.([a-z]+)\)`)

	// downloadSem limits concurrent in-memory FLAC downloads across clients
	// so parallel Hi-Res downloads cannot exhaust process memory.
	downloadSem = make(chan struct{}, 2)
)

// Credentials holds user-supplied Qobuz credentials. Secrets are never logged
// or returned by API responses.
type Credentials struct {
	Email         string `json:"email,omitempty"`
	Password      string `json:"password,omitempty"`
	UserID        string `json:"user_id,omitempty"`
	UserAuthToken string `json:"user_auth_token,omitempty"`
	MaxFormatID   int    `json:"max_format_id,omitempty"`
}

// Config configures a Qobuz API client. All fields are optional and default to
// official Qobuz endpoints.
type Config struct {
	WebBaseURL         string
	APIBaseURL         string
	UserAgent          string
	HTTPClient         *http.Client
	DownloadHTTPClient *http.Client
	Now                func() time.Time
	AppID              string
	AppSecrets         []string
	// MinRequestInterval is the minimum spacing between outbound Qobuz API
	// requests. Values <= 0 use the conservative default.
	MinRequestInterval time.Duration
	// ForbiddenCooldown is how long a 403 pauses further outbound requests
	// after a fast ErrRateLimited response. Values <= 0 use the default.
	ForbiddenCooldown time.Duration
}

// Track is a normalized search result item returned by Qobuz track/search.
type Track struct {
	ID              string  `json:"id"`
	Title           string  `json:"title"`
	Version         string  `json:"version,omitempty"`
	Artist          string  `json:"artist"`
	Album           string  `json:"album"`
	AlbumID         string  `json:"album_id,omitempty"`
	AlbumArtist     string  `json:"album_artist,omitempty"`
	TrackNumber     int     `json:"track_number,omitempty"`
	DiscNumber      int     `json:"disc_number,omitempty"`
	ReleaseDate     string  `json:"release_date,omitempty"`
	Genre           string  `json:"genre,omitempty"`
	CoverURL        string  `json:"cover_url,omitempty"`
	Duration        int     `json:"duration"`
	MaxBitDepth     int     `json:"maximum_bit_depth,omitempty"`
	MaxSamplingRate float64 `json:"maximum_sampling_rate,omitempty"`
	Streamable      bool    `json:"streamable"`
	HiresStreamable bool    `json:"hires_streamable"`
	ISRC            string  `json:"isrc,omitempty"`
}

// FullTitle combines Title with Version when the version is not already part
// of Title (e.g. "Remastered", "Live").
func (t Track) FullTitle() string {
	title := strings.TrimSpace(t.Title)
	version := strings.TrimSpace(t.Version)
	if version == "" || strings.Contains(strings.ToLower(title), strings.ToLower(version)) {
		return title
	}
	return title + " (" + version + ")"
}

// FileURLResult is the signed stream URL response from track/getFileUrl.
type FileURLResult struct {
	URL          string  `json:"url"`
	FormatID     int     `json:"format_id"`
	BitDepth     int     `json:"bit_depth"`
	SamplingRate float64 `json:"sampling_rate"`
	MimeType     string  `json:"mime_type"`
	Sample       bool    `json:"sample"`
	Duration     int     `json:"duration"`
}

// VerifyResult summarizes a live credential verification check.
type VerifyResult struct {
	OK              bool   `json:"ok"`
	AppID           string `json:"app_id,omitempty"`
	UserID          string `json:"user_id,omitempty"`
	CredentialLabel string `json:"credential_label,omitempty"`
	Lossless        bool   `json:"lossless"`
	HiRes           bool   `json:"hires"`
	SecretReady     bool   `json:"secret_ready"`
	Class           string `json:"class,omitempty"`
	Message         string `json:"message"`
}

// Client talks to Qobuz's web bundle and JSON API.
type Client struct {
	webBase      string
	apiBase      string
	userAgent    string
	http         *http.Client
	downloadHTTP *http.Client
	now          func() time.Time

	mu           sync.Mutex
	appID        string
	appSecrets   []string
	activeSecret string
	fetchedAt    time.Time

	minInterval       time.Duration
	forbiddenCooldown time.Duration
	lastRequest       time.Time
	cooldownUntil     time.Time
}

const (
	defaultQobuzMinRequestInterval  = 120 * time.Millisecond
	defaultQobuzForbiddenCooldown   = 10 * time.Minute
	defaultQobuzRateLimitedCooldown = 60 * time.Second
)

// NewClient constructs a Client with safe defaults.
func NewClient(cfg Config) *Client {
	webBase := strings.TrimRight(strings.TrimSpace(cfg.WebBaseURL), "/")
	if webBase == "" {
		webBase = DefaultWebBaseURL
	}
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultAPIBaseURL
	}
	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = DefaultUserAgent
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 35 * time.Second}
	} else {
		cloned := *httpClient
		httpClient = &cloned
	}
	httpClient.CheckRedirect = wrapRedirectStripAuth(httpClient.CheckRedirect)

	downloadClient := cfg.DownloadHTTPClient
	if downloadClient == nil {
		if cfg.HTTPClient != nil {
			// Reuse caller's custom transport (e.g. httptest or proxy) without
			// capping large Hi-Res FLAC body transfers to a short total timeout.
			cloned := *cfg.HTTPClient
			cloned.Timeout = 10 * time.Minute
			downloadClient = &cloned
		} else {
			downloadClient = &http.Client{Timeout: 10 * time.Minute}
		}
	} else {
		cloned := *downloadClient
		downloadClient = &cloned
	}
	downloadClient.CheckRedirect = wrapRedirectStripAuth(downloadClient.CheckRedirect)
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	minInterval := cfg.MinRequestInterval
	if minInterval <= 0 {
		minInterval = defaultQobuzMinRequestInterval
	}
	forbiddenCooldown := cfg.ForbiddenCooldown
	if forbiddenCooldown <= 0 {
		forbiddenCooldown = defaultQobuzForbiddenCooldown
	}
	return &Client{
		webBase:           webBase,
		apiBase:           apiBase,
		userAgent:         ua,
		http:              httpClient,
		downloadHTTP:      downloadClient,
		now:               nowFn,
		appID:             strings.TrimSpace(cfg.AppID),
		appSecrets:        append([]string(nil), cfg.AppSecrets...),
		minInterval:       minInterval,
		forbiddenCooldown: forbiddenCooldown,
	}
}

// waitRequestSlot applies a simple client-side request spacing and pauses all
// outbound Qobuz traffic after a 403/429 cooldown. During cooldown it fails fast
// with ErrRateLimited instead of retrying against a protected endpoint. It
// never attempts to solve captchas or bypass access controls.
func (c *Client) waitRequestSlot(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	now := time.Now()
	if !c.cooldownUntil.IsZero() && now.Before(c.cooldownUntil) {
		c.mu.Unlock()
		return ErrRateLimited
	}
	slot := now
	if c.lastRequest.After(slot) {
		slot = c.lastRequest
	}
	c.lastRequest = slot.Add(c.minInterval)
	c.mu.Unlock()
	if wait := slot.Sub(now); wait > 0 {
		if !waitQobuzBackoff(ctx, wait) {
			return ctx.Err()
		}
	}
	return nil
}

func (c *Client) noteResponseStatus(status int) {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return
	}
	now := time.Now()
	cooldown := c.forbiddenCooldown
	if status == http.StatusTooManyRequests {
		cooldown = defaultQobuzRateLimitedCooldown
		if cooldown > c.forbiddenCooldown {
			cooldown = c.forbiddenCooldown
		}
	}
	until := now.Add(cooldown)
	c.mu.Lock()
	if until.After(c.cooldownUntil) {
		c.cooldownUntil = until
	}
	c.mu.Unlock()
}

// NormalizeMaxFormatID clamps a user format preference to a lossless Qobuz
// format ID (27, 7, or 6). Default is 27 (best available Hi-Res FLAC).
func NormalizeMaxFormatID(id int) int {
	switch id {
	case FormatFLAC16, FormatFLAC24_96, FormatFLAC24_192:
		return id
	default:
		return FormatFLAC24_192
	}
}

// LosslessFormatLadder returns the lossless format IDs to try from highest to
// lowest up to maxFormatID.
func LosslessFormatLadder(maxFormatID int) []int {
	switch NormalizeMaxFormatID(maxFormatID) {
	case FormatFLAC16:
		return []int{FormatFLAC16}
	case FormatFLAC24_96:
		return []int{FormatFLAC24_96, FormatFLAC16}
	default:
		return []int{FormatFLAC24_192, FormatFLAC24_96, FormatFLAC16}
	}
}

// EnsureAppBundle fetches and caches app_id and candidate signing secrets from
// play.qobuz.com if not already present (or older than 6 hours).
func (c *Client) EnsureAppBundle(ctx context.Context) (string, []string, error) {
	c.mu.Lock()
	if c.appID != "" && len(c.appSecrets) > 0 && (c.fetchedAt.IsZero() || c.now().Sub(c.fetchedAt) < 6*time.Hour) {
		id := c.appID
		secrets := append([]string(nil), c.appSecrets...)
		c.mu.Unlock()
		return id, secrets, nil
	}
	c.mu.Unlock()

	loginBody, status, err := c.getText(ctx, c.webBase+"/login", nil)
	if err != nil {
		return "", nil, fmt.Errorf("qobuz login page: %w", err)
	}
	if status != http.StatusOK {
		return "", nil, fmt.Errorf("qobuz login page returned HTTP %d", status)
	}
	match := reBundleScript.FindStringSubmatch(loginBody)
	if len(match) < 2 {
		return "", nil, fmt.Errorf("%w: bundle script tag not found", ErrBundleParse)
	}
	bundleBody, status, err := c.getText(ctx, c.webBase+match[1], nil)
	if err != nil {
		return "", nil, fmt.Errorf("qobuz bundle.js: %w", err)
	}
	if status != http.StatusOK {
		return "", nil, fmt.Errorf("qobuz bundle.js returned HTTP %d", status)
	}
	appID, secrets, err := ParseBundleJS(bundleBody)
	if err != nil {
		return "", nil, err
	}

	c.mu.Lock()
	c.appID = appID
	c.appSecrets = append([]string(nil), secrets...)
	c.activeSecret = ""
	c.fetchedAt = c.now()
	c.mu.Unlock()
	return appID, secrets, nil
}

// ParseBundleJS extracts app_id and candidate signing secrets from Qobuz's
// web player bundle.js using the same timezone seed algorithm as streamrip.
func ParseBundleJS(bundle string) (string, []string, error) {
	appMatch := reAppID.FindStringSubmatch(bundle)
	if len(appMatch) < 2 {
		return "", nil, fmt.Errorf("%w: appId not found", ErrBundleParse)
	}
	appID := appMatch[1]

	seedMatches := reInitialSeed.FindAllStringSubmatch(bundle, -1)
	if len(seedMatches) == 0 {
		return "", nil, fmt.Errorf("%w: initialSeed entries not found", ErrBundleParse)
	}
	type tzEntry struct {
		tz    string
		parts []string
	}
	order := make([]*tzEntry, 0, len(seedMatches))
	byTZ := make(map[string]*tzEntry, len(seedMatches))
	for _, m := range seedMatches {
		tz := strings.ToLower(m[2])
		entry := &tzEntry{tz: tz, parts: []string{m[1]}}
		order = append(order, entry)
		byTZ[tz] = entry
	}
	// streamrip / qobuz-dl move the second timezone to the front so the primary
	// European/US secret is tested first.
	if len(order) >= 2 {
		order[0], order[1] = order[1], order[0]
	}

	tzAlts := make([]string, 0, len(order))
	for _, entry := range order {
		if len(entry.tz) > 0 {
			tzAlts = append(tzAlts, strings.ToUpper(entry.tz[:1])+entry.tz[1:])
		}
	}
	reInfo := regexp.MustCompile(`name:"\w+/(` + strings.Join(tzAlts, "|") + `)",info:"([\w=]+)",extras:"([\w=]+)"`)
	for _, m := range reInfo.FindAllStringSubmatch(bundle, -1) {
		tz := strings.ToLower(m[1])
		if entry, ok := byTZ[tz]; ok {
			entry.parts = append(entry.parts, m[2], m[3])
		}
	}

	secrets := make([]string, 0, len(order))
	seen := make(map[string]bool, len(order))
	for _, entry := range order {
		joined := strings.Join(entry.parts, "")
		if len(joined) <= 44 {
			continue
		}
		trimmed := joined[:len(joined)-44]
		decoded, err := base64.StdEncoding.DecodeString(trimmed)
		if err != nil {
			continue
		}
		secret := strings.TrimSpace(string(decoded))
		if secret != "" && !seen[secret] {
			seen[secret] = true
			secrets = append(secrets, secret)
		}
	}
	if len(secrets) == 0 {
		return "", nil, fmt.Errorf("%w: no valid decoded secrets", ErrBundleParse)
	}
	return appID, secrets, nil
}

// ResolveToken returns an active user_auth_token from Credentials. If
// UserAuthToken is already set it is used directly; otherwise it attempts the
// legacy email/password user/login endpoint.
func (c *Client) ResolveToken(ctx context.Context, creds Credentials) (string, string, error) {
	if tok := strings.TrimSpace(creds.UserAuthToken); tok != "" {
		return tok, strings.TrimSpace(creds.UserID), nil
	}
	email := strings.TrimSpace(creds.Email)
	password := creds.Password
	if email == "" || password == "" {
		return "", "", ErrAuthRequired
	}
	appID, _, err := c.EnsureAppBundle(ctx)
	if err != nil {
		return "", "", err
	}
	sum := md5.Sum([]byte(password))
	md5Pass := hex.EncodeToString(sum[:])

	form := url.Values{
		"email":    {email},
		"password": {md5Pass},
		"app_id":   {appID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+"/user/login", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("X-App-Id", appID)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", "", ErrRateLimited
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", "", fmt.Errorf("%w (HTTP %d; Qobuz 网页端已启用 OAuth/验证码，请配置 user_auth_token)", ErrAuthRequired, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("qobuz user/login returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		UserAuthToken string `json:"user_auth_token"`
		User          struct {
			ID json.Number `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", "", fmt.Errorf("qobuz user/login decode: %w", err)
	}
	if strings.TrimSpace(payload.UserAuthToken) == "" {
		return "", "", ErrAuthRequired
	}
	return strings.TrimSpace(payload.UserAuthToken), payload.User.ID.String(), nil
}

// SearchTracks queries Qobuz track/search with the caller's auth token.
func (c *Client) SearchTracks(ctx context.Context, token, query string, limit int) ([]Track, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 12
	}
	appID, _, err := c.EnsureAppBundle(ctx)
	if err != nil {
		return nil, err
	}
	params := url.Values{
		"query":  {query},
		"limit":  {strconv.Itoa(limit)},
		"app_id": {appID},
	}
	endpoint := c.apiBase + "/track/search?" + params.Encode()
	headers := map[string]string{
		"X-App-Id":          appID,
		"X-User-Auth-Token": strings.TrimSpace(token),
	}
	body, status, err := c.getBytes(ctx, endpoint, headers, 4<<20)
	if err != nil {
		return nil, err
	}
	if err := checkAPIStatus("track/search", status); err != nil {
		return nil, err
	}
	var decoded struct {
		Tracks struct {
			Items []struct {
				ID              json.Number `json:"id"`
				Title           string      `json:"title"`
				Version         string      `json:"version"`
				Duration        int         `json:"duration"`
				TrackNumber     int         `json:"track_number"`
				MediaNumber     int         `json:"media_number"`
				MaxBitDepth     int         `json:"maximum_bit_depth"`
				MaxSamplingRate float64     `json:"maximum_sampling_rate"`
				Streamable      bool        `json:"streamable"`
				HiresStreamable bool        `json:"hires_streamable"`
				ISRC            string      `json:"isrc"`
				Performer       struct {
					Name string `json:"name"`
				} `json:"performer"`
				Album struct {
					ID                  string `json:"id"`
					Title               string `json:"title"`
					ReleaseDateOriginal string `json:"release_date_original"`
					Genre               struct {
						Name string `json:"name"`
					} `json:"genre"`
					Image struct {
						Large string `json:"large"`
						Small string `json:"small"`
					} `json:"image"`
					Artist struct {
						Name string `json:"name"`
					} `json:"artist"`
				} `json:"album"`
			} `json:"items"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("qobuz track/search decode: %w", err)
	}
	out := make([]Track, 0, len(decoded.Tracks.Items))
	for _, item := range decoded.Tracks.Items {
		artist := strings.TrimSpace(item.Performer.Name)
		if artist == "" {
			artist = strings.TrimSpace(item.Album.Artist.Name)
		}
		coverURL := strings.TrimSpace(item.Album.Image.Large)
		if coverURL == "" {
			coverURL = strings.TrimSpace(item.Album.Image.Small)
		}
		out = append(out, Track{
			ID:              strings.TrimSpace(item.ID.String()),
			Title:           strings.TrimSpace(item.Title),
			Version:         strings.TrimSpace(item.Version),
			Artist:          artist,
			Album:           strings.TrimSpace(item.Album.Title),
			AlbumID:         strings.TrimSpace(item.Album.ID),
			AlbumArtist:     strings.TrimSpace(item.Album.Artist.Name),
			TrackNumber:     item.TrackNumber,
			DiscNumber:      item.MediaNumber,
			ReleaseDate:     strings.TrimSpace(item.Album.ReleaseDateOriginal),
			Genre:           strings.TrimSpace(item.Album.Genre.Name),
			CoverURL:        coverURL,
			Duration:        item.Duration,
			MaxBitDepth:     item.MaxBitDepth,
			MaxSamplingRate: item.MaxSamplingRate,
			Streamable:      item.Streamable,
			HiresStreamable: item.HiresStreamable,
			ISRC:            strings.TrimSpace(item.ISRC),
		})
	}
	return out, nil
}

// SignFileURL computes the Qobuz MD5 request_sig for track/getFileUrl.
func SignFileURL(trackID string, formatID int, ts int64, secret string) string {
	raw := fmt.Sprintf("trackgetFileUrlformat_id%dintentstreamtrack_id%s%d%s", formatID, trackID, ts, secret)
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GetFileURL requests a signed stream URL for a specific track and format_id,
// automatically probing candidate app_secrets until one is accepted.
func (c *Client) GetFileURL(ctx context.Context, token, trackID string, formatID int) (FileURLResult, error) {
	appID, secrets, err := c.EnsureAppBundle(ctx)
	if err != nil {
		return FileURLResult{}, err
	}
	c.mu.Lock()
	active := c.activeSecret
	c.mu.Unlock()

	candidates := make([]string, 0, len(secrets)+1)
	if active != "" {
		candidates = append(candidates, active)
	}
	for _, s := range secrets {
		if s != active {
			candidates = append(candidates, s)
		}
	}

	var lastErr error
	allBadRequest := len(candidates) > 0
	for _, secret := range candidates {
		res, status, err := c.getFileURLWithSecret(ctx, appID, token, trackID, formatID, secret)
		if err == nil {
			c.mu.Lock()
			c.activeSecret = secret
			c.mu.Unlock()
			return res, nil
		}
		lastErr = err
		// HTTP 400 indicates an invalid app_secret signature; try next secret.
		if status == http.StatusBadRequest {
			continue
		}
		allBadRequest = false
		return FileURLResult{}, err
	}
	// If every cached signing secret returned HTTP 400 and the bundle came from
	// play.qobuz.com, force-refresh bundle.js once to self-heal rotated secrets.
	c.mu.Lock()
	canRefresh := allBadRequest && !c.fetchedAt.IsZero()
	if canRefresh {
		c.appID = ""
		c.appSecrets = nil
		c.activeSecret = ""
		c.fetchedAt = time.Time{}
	}
	c.mu.Unlock()
	if canRefresh {
		if newAppID, newSecrets, refErr := c.EnsureAppBundle(ctx); refErr == nil {
			for _, secret := range newSecrets {
				res, status, err := c.getFileURLWithSecret(ctx, newAppID, token, trackID, formatID, secret)
				if err == nil {
					c.mu.Lock()
					c.activeSecret = secret
					c.mu.Unlock()
					return res, nil
				}
				lastErr = err
				if status != http.StatusBadRequest {
					return FileURLResult{}, err
				}
			}
		}
	}
	if lastErr == nil {
		lastErr = ErrBundleParse
	}
	return FileURLResult{}, lastErr
}

func (c *Client) getFileURLWithSecret(ctx context.Context, appID, token, trackID string, formatID int, secret string) (FileURLResult, int, error) {
	ts := c.now().Unix()
	sig := SignFileURL(trackID, formatID, ts, secret)
	params := url.Values{
		"request_ts":  {strconv.FormatInt(ts, 10)},
		"request_sig": {sig},
		"track_id":    {trackID},
		"format_id":   {strconv.Itoa(formatID)},
		"intent":      {"stream"},
	}
	endpoint := c.apiBase + "/track/getFileUrl?" + params.Encode()
	headers := map[string]string{
		"X-App-Id":          appID,
		"X-User-Auth-Token": strings.TrimSpace(token),
	}
	body, status, err := c.getBytes(ctx, endpoint, headers, 1<<20)
	if err != nil {
		return FileURLResult{}, status, err
	}
	if err := checkAPIStatus("track/getFileUrl", status); err != nil {
		return FileURLResult{}, status, err
	}
	var res FileURLResult
	if err := json.Unmarshal(body, &res); err != nil {
		return FileURLResult{}, status, fmt.Errorf("qobuz track/getFileUrl decode: %w", err)
	}
	return res, status, nil
}

// GetBestLosslessFileURL tries lossless Qobuz formats from highest (up to
// maxFormatID) down to 16-bit CD FLAC. Sample clips and lossy MP3 responses
// are rejected so only full lossless FLAC streams are returned.
func (c *Client) GetBestLosslessFileURL(ctx context.Context, token, trackID string, maxFormatID int) (FileURLResult, error) {
	var lastErr error
	for _, fmtID := range LosslessFormatLadder(maxFormatID) {
		res, err := c.GetFileURL(ctx, token, trackID, fmtID)
		if err != nil {
			if errors.Is(err, ErrAuthRequired) || errors.Is(err, ErrRateLimited) {
				return FileURLResult{}, err
			}
			lastErr = err
			continue
		}
		if strings.TrimSpace(res.URL) == "" || res.Sample || (res.FormatID > 0 && res.FormatID < FormatFLAC16) {
			lastErr = ErrNoLossless
			continue
		}
		return res, nil
	}
	if lastErr == nil {
		lastErr = ErrNoLossless
	}
	return FileURLResult{}, lastErr
}

// maxDownloadAudioBytes caps a single in-memory Qobuz FLAC download at 256 MiB.
// Paired with downloadSem (2), total in-flight memory stays capped at 512 MiB.
const maxDownloadAudioBytes int64 = 256 << 20

// DownloadAudio fetches the FLAC bytes from a signed Qobuz file URL, enforcing
// a byte ceiling and verifying the fLaC header.
func (c *Client) DownloadAudio(ctx context.Context, fileURL string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 || maxBytes > maxDownloadAudioBytes {
		maxBytes = maxDownloadAudioBytes
	}
	select {
	case downloadSem <- struct{}{}:
		defer func() { <-downloadSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	dlClient := c.downloadHTTP
	if dlClient == nil {
		dlClient = c.http
	}
	backoff := []time.Duration{350 * time.Millisecond, 1000 * time.Millisecond}
	var lastErr error
	for attempt := 0; attempt <= len(backoff); attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", c.userAgent)
		if err := c.waitRequestSlot(ctx); err != nil {
			return nil, err
		}
		resp, err := dlClient.Do(req)
		if err != nil {
			lastErr = err
			if attempt >= len(backoff) || ctx.Err() != nil {
				return nil, err
			}
			if !waitQobuzBackoff(ctx, backoff[attempt]) {
				return nil, ctx.Err()
			}
			continue
		}
		c.noteResponseStatus(resp.StatusCode)
		if resp.StatusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return nil, ErrRateLimited
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			resp.Body.Close()
			return nil, ErrAuthRequired
		}
		if resp.StatusCode >= 500 && resp.StatusCode < 600 {
			lastErr = fmt.Errorf("qobuz audio download returned HTTP %d", resp.StatusCode)
			resp.Body.Close()
			if attempt >= len(backoff) {
				return nil, lastErr
			}
			if !waitQobuzBackoff(ctx, backoff[attempt]) {
				return nil, ctx.Err()
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			status := resp.StatusCode
			resp.Body.Close()
			return nil, fmt.Errorf("qobuz audio download returned HTTP %d", status)
		}
		if resp.ContentLength > maxBytes {
			resp.Body.Close()
			return nil, ErrTooLarge
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if attempt >= len(backoff) || ctx.Err() != nil {
				return nil, readErr
			}
			if !waitQobuzBackoff(ctx, backoff[attempt]) {
				return nil, ctx.Err()
			}
			continue
		}
		if int64(len(data)) > maxBytes {
			return nil, ErrTooLarge
		}
		if len(data) < 4 || string(data[:4]) != "fLaC" {
			return nil, ErrInvalidAudio
		}
		return data, nil
	}
	return nil, lastErr
}

// Verify checks that Qobuz credentials can authenticate, search, and sign a
// lossless file URL request.
func (c *Client) Verify(ctx context.Context, creds Credentials) VerifyResult {
	appID, _, err := c.EnsureAppBundle(ctx)
	if err != nil {
		return VerifyResult{OK: false, Class: "network", Message: "无法获取 Qobuz 应用参数：" + err.Error()}
	}
	token, userID, err := c.ResolveToken(ctx, creds)
	if err != nil {
		class := "network"
		if errors.Is(err, ErrAuthRequired) {
			class = "auth"
		} else if errors.Is(err, ErrRateLimited) {
			class = "rate_limited"
		}
		return VerifyResult{OK: false, AppID: appID, Class: class, Message: err.Error()}
	}
	tracks, err := c.SearchTracks(ctx, token, "Daft Punk Get Lucky", 1)
	if err != nil {
		class := "network"
		if errors.Is(err, ErrAuthRequired) {
			class = "auth"
		} else if errors.Is(err, ErrRateLimited) {
			class = "rate_limited"
		}
		return VerifyResult{OK: false, AppID: appID, UserID: userID, Class: class, Message: "Qobuz 检索校验失败：" + err.Error()}
	}
	probeID := defaultProbeTrack
	if len(tracks) > 0 && tracks[0].ID != "" {
		probeID = tracks[0].ID
	}
	fileRes, err := c.GetBestLosslessFileURL(ctx, token, probeID, NormalizeMaxFormatID(creds.MaxFormatID))
	if err != nil {
		class := "no_result"
		if errors.Is(err, ErrAuthRequired) {
			class = "auth"
		} else if errors.Is(err, ErrRateLimited) {
			class = "rate_limited"
		}
		return VerifyResult{
			OK: false, AppID: appID, UserID: userID, Class: class,
			Message: "Qobuz 令牌可检索，但未能获取完整无损流（请确认订阅有效）：" + err.Error(),
		}
	}
	return VerifyResult{
		OK:          true,
		AppID:       appID,
		UserID:      userID,
		Lossless:    fileRes.FormatID >= FormatFLAC16,
		HiRes:       fileRes.FormatID >= FormatFLAC24_96,
		SecretReady: true,
		Message:     fmt.Sprintf("Qobuz 连接正常（最高无损格式 %d，%d-bit / %.1f kHz）", fileRes.FormatID, fileRes.BitDepth, fileRes.SamplingRate),
	}
}

func checkAPIStatus(op string, status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w (%s HTTP %d)", ErrAuthRequired, op, status)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w (%s HTTP 429)", ErrRateLimited, op)
	default:
		return fmt.Errorf("qobuz %s returned HTTP %d", op, status)
	}
}

func (c *Client) getText(ctx context.Context, rawURL string, headers map[string]string) (string, int, error) {
	b, status, err := c.getBytes(ctx, rawURL, headers, 32<<20)
	return string(b), status, err
}

func wrapRedirectStripAuth(prev func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) > 0 && req.URL != nil && via[0].URL != nil && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("X-User-Auth-Token")
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
}

func waitQobuzBackoff(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Client) getBytes(ctx context.Context, rawURL string, headers map[string]string, limit int64) ([]byte, int, error) {
	backoff := []time.Duration{350 * time.Millisecond, 1000 * time.Millisecond}
	var lastErr error
	var lastStatus int
	for attempt := 0; attempt <= len(backoff); attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("User-Agent", c.userAgent)
		for k, v := range headers {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		if err := c.waitRequestSlot(ctx); err != nil {
			return nil, 0, err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			if attempt >= len(backoff) || ctx.Err() != nil {
				return nil, 0, err
			}
			if !waitQobuzBackoff(ctx, backoff[attempt]) {
				return nil, 0, ctx.Err()
			}
			continue
		}
		c.noteResponseStatus(resp.StatusCode)
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))
		status := resp.StatusCode
		resp.Body.Close()
		lastStatus = status
		if readErr != nil {
			lastErr = readErr
			if attempt >= len(backoff) || ctx.Err() != nil {
				return nil, status, readErr
			}
			if !waitQobuzBackoff(ctx, backoff[attempt]) {
				return nil, status, ctx.Err()
			}
			continue
		}
		if status >= 500 && status < 600 && attempt < len(backoff) {
			lastErr = fmt.Errorf("qobuz HTTP %d", status)
			if !waitQobuzBackoff(ctx, backoff[attempt]) {
				return nil, status, ctx.Err()
			}
			continue
		}
		return body, status, nil
	}
	return nil, lastStatus, lastErr
}
