package app

// Lyrics and cover fetching against an LrcApi-compatible service
// (github.com/HisAtri/LrcApi): GET {base}{lyrics_path}?title=&artist=&album=
// answers LRC text, GET {base}{cover_path}?title=&artist=&album= answers image
// bytes, and an optional raw authorization header protects both. The saved
// settings decide the address, the paths and the credential; a request may
// override the address for one call, but the same origin rules apply.
//
// The rules that matter:
//   - plain HTTP is only allowed for a loopback host; anything else must be
//     HTTPS, so the authorization value never travels in the clear;
//   - redirects are refused: the credential is bound to the configured host;
//   - a 404 means "this service has no lyrics/cover for that track" and lets
//     the tag write continue, while a network error or 5xx refuses the write
//     (the caller reports ARTWORK_UNAVAILABLE) instead of silently writing a
//     file with half the metadata.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/qbittorrent"
)

// artworkTarget is one resolved request: the full URL without the query, the
// header name and the raw value. An empty target means "do not fetch".
type artworkTarget struct {
	URL        string
	Header     string
	Value      string
	PublicOnly bool
}

// artworkHTTPError preserves the upstream status so automation can stop a
// large batch after a service-level failure instead of retrying every file.
type artworkHTTPError struct {
	StatusCode int
}

func (e *artworkHTTPError) Error() string {
	return fmt.Sprintf("歌词/封面服务返回 HTTP %d", e.StatusCode)
}

func (t artworkTarget) configured() bool { return t.URL != "" }

// artworkTargets resolves the lyrics and cover endpoints for one call. Body
// overrides win; otherwise the saved service is used when it is not the
// placeholder address.
func (a *App) artworkTargets(bodyLyrics, bodyCover string) (artworkTarget, artworkTarget, error) {
	settings, err := a.loadLyricsSettings()
	if err != nil {
		return artworkTarget{}, artworkTarget{}, err
	}
	var lyrics, cover artworkTarget
	if strings.TrimSpace(bodyLyrics) != "" {
		base, err := artworkOverrideBase(strings.TrimSpace(bodyLyrics))
		if err != nil {
			return artworkTarget{}, artworkTarget{}, err
		}
		lyrics.URL = base + "/lyrics"
		lyrics.PublicOnly = true
	} else if base, ok := savedLyricsBase(settings); ok {
		lyrics.URL = base + settings.LyricsPath
		lyrics.Header, lyrics.Value = a.lyricsAuth(settings)
	}
	if strings.TrimSpace(bodyCover) != "" {
		base, err := artworkOverrideBase(strings.TrimSpace(bodyCover))
		if err != nil {
			return artworkTarget{}, artworkTarget{}, err
		}
		cover.URL = base + "/cover"
		cover.PublicOnly = true
	} else if base, ok := savedLyricsBase(settings); ok {
		cover.URL = base + settings.CoverPath
		cover.Header, cover.Value = a.lyricsAuth(settings)
	}
	return lyrics, cover, nil
}

// savedLyricsBase returns the configured service origin, or ok=false when the
// settings still hold the placeholder that ships with a fresh install.
func savedLyricsBase(settings lyricsSettings) (string, bool) {
	base, err := artworkBase(settings.BaseURL)
	if err != nil {
		return "", false
	}
	if strings.HasSuffix(strings.ToLower(hostOf(base)), ".invalid") {
		return "", false
	}
	return base, true
}

// artworkBase validates one base URL: HTTPS, or HTTP only for loopback.
func artworkBase(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return "", errors.New("歌词/封面地址无效")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("歌词/封面地址不得带凭据、查询或 fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", errors.New("歌词/封面地址只填服务根地址")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !loopbackURL(parsed.String()) && !qbittorrent.LocalServiceHost(parsed.Hostname()) {
			return "", errors.New("歌词/封面地址须为 HTTPS（本机或内网容器可用 HTTP）")
		}
	default:
		return "", errors.New("歌词/封面地址须为 http 或 https")
	}
	return strings.TrimRight(parsed.Scheme+"://"+parsed.Host, "/"), nil
}

// artworkOverrideBase 校验请求体里临时覆盖的歌词/封面服务地址。
// 覆盖地址只允许公网主机，禁止 loopback、私网、link-local 及云元数据地址，
// 避免已鉴权接口借请求体访问本机或内网服务。
func artworkOverrideBase(raw string) (string, error) {
	base, err := artworkBase(raw)
	if err != nil {
		return "", err
	}
	if !isPublicArtworkHost(hostOf(base)) {
		return "", errors.New("歌词/封面覆盖地址不得指向本机、私网或元数据地址")
	}
	return base, nil
}

func isPublicArtworkHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if strings.Contains(host, "%") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
			ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
			return false
		}
		_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
		return cgnat == nil || !cgnat.Contains(ip)
	}
	for _, suffix := range []string{".local", ".lan", ".internal", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	// 单标签主机名通常指向容器/局域网内部服务，不得作为公网覆盖地址。
	return strings.Contains(host, ".")
}

func isLoopbackArtworkHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func isMetadataArtworkHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return false
	}
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".metadata.google.internal") {
		return true
	}
	if host == "metadata" || host == "instance-data" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return true
		}
		if ip.Equal(net.ParseIP("169.254.169.254")) || ip.Equal(net.ParseIP("fd00:ec2::254")) {
			return true
		}
	}
	return false
}

func isLocalArtworkHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || isMetadataArtworkHost(host) {
		return false
	}
	if isLoopbackArtworkHost(host) {
		return true
	}
	return qbittorrent.LocalServiceHost(host)
}

func sameArtworkOrigin(original, next *url.URL) bool {
	if original == nil || next == nil {
		return false
	}
	return strings.EqualFold(original.Scheme, next.Scheme) && strings.EqualFold(original.Host, next.Host)
}

func validateArtworkRedirect(original, next *url.URL) error {
	if next == nil {
		return errors.New("歌词/封面服务重定向地址无效")
	}
	if next.User != nil {
		return errors.New("歌词/封面服务重定向地址不得带凭据")
	}
	if next.Scheme != "http" && next.Scheme != "https" {
		return errors.New("歌词/封面服务重定向协议不允许")
	}
	if isMetadataArtworkHost(next.Hostname()) {
		return errors.New("歌词/封面服务不得跳转到链路本地或元数据地址")
	}
	if next.Scheme == "http" && !isLocalArtworkHost(next.Hostname()) {
		return errors.New("歌词/封面服务重定向到公网时必须使用 HTTPS")
	}
	if isLoopbackArtworkHost(original.Hostname()) {
		if !isLoopbackArtworkHost(next.Hostname()) {
			return errors.New("本机歌词/封面服务只能跳转到本机回环地址")
		}
		return nil
	}
	if isLocalArtworkHost(original.Hostname()) {
		if !isLocalArtworkHost(next.Hostname()) {
			return errors.New("本机歌词/封面服务不得跳转到外部主机")
		}
		return nil
	}
	if !isPublicArtworkHost(next.Hostname()) {
		return errors.New("歌词/封面服务不得跳转到本机、私网或元数据地址")
	}
	return nil
}

func hostOf(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// lyricsAuth reads the saved authorization value. The value is sent raw: the
// service compares the header verbatim and does not expect a Bearer prefix.
func (a *App) lyricsAuth(settings lyricsSettings) (string, string) {
	if a.vault == nil {
		return "", ""
	}
	host := hostOf(settings.BaseURL)
	if host == "" {
		return "", ""
	}
	raw, ok, err := a.vault.Get(lyricsAuthRef, host)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return "", ""
	}
	header := strings.TrimSpace(settings.AuthHeader)
	if header == "" {
		header = "Authorization"
	}
	return header, raw
}

// artworkGET performs one read. A 404 is reported as (nil, false, nil): the
// service answered that it has nothing, which is not a failure of the write.
func artworkGET(ctx context.Context, target artworkTarget, query url.Values) ([]byte, bool, error) {
	parsed, err := url.Parse(target.URL)
	if err != nil {
		return nil, false, errors.New("歌词/封面地址无效")
	}
	merged := parsed.Query()
	for key, values := range query {
		for _, value := range values {
			if value != "" {
				merged.Set(key, value)
			}
		}
	}
	parsed.RawQuery = merged.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, false, err
	}
	if target.Value != "" {
		request.Header.Set(target.Header, target.Value)
	}
	// A cover is often a 301 to a CDN (the public service does exactly that),
	// so redirects are followed when no credential is attached, but every hop
	// is re-validated. With a saved authorization value only same-origin
	// redirects are allowed: that value belongs to the configured origin and
	// must not travel to wherever a redirect points.
	var transport *http.Transport
	if target.PublicOnly {
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		transport = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(addr)
				if err != nil || !isPublicArtworkHost(host) {
					return nil, errors.New("歌词/封面覆盖地址解析到本机、私网或元数据地址")
				}
				return dialer.DialContext(ctx, network, addr)
			},
		}
		defer transport.CloseIdleConnections()
	}
	client := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("歌词/封面服务重定向过多")
		}
		if target.Value != "" {
			if !sameArtworkOrigin(parsed, req.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		}
		if err := validateArtworkRedirect(parsed, req.URL); err != nil {
			return err
		}
		return nil
	}}
	if transport != nil {
		client.Transport = transport
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		// Only reachable when a credential was attached and the redirect was
		// therefore refused. Say so instead of pretending the service has no
		// lyrics: the address is misconfigured for authenticated use.
		return nil, false, errors.New("歌词/封面服务要求跳转到其他主机，带凭据时不跟随")
	}
	if response.StatusCode != http.StatusOK {
		return nil, false, &artworkHTTPError{StatusCode: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return nil, false, err
	}
	return body, true, nil
}

// parseLyricsBody accepts what LrcApi answers: plain LRC text, or a JSON object
// carrying a lyrics field (the older shape some deployments use).
func parseLyricsBody(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var decoded struct {
			Lyrics string `json:"lyrics"`
		}
		if json.Unmarshal(body, &decoded) == nil {
			return strings.TrimSpace(decoded.Lyrics)
		}
	}
	return trimmed
}
