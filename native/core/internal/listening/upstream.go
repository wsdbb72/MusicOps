package listening

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// readUpstream fetches the companion bot's de-duplicated listening event feed.
// Only loopback/private hosts are accepted so a misconfigured URL cannot leak
// the upstream key to the public internet.
func (s *EventStore) readUpstream() (string, error) {
	u, err := url.Parse(s.Upstream)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" {
		return "", errors.New("upstream unavailable")
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".internal") && !isPrivateHost(host) {
		return "", errors.New("upstream unavailable")
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	if s.Key != "" {
		req.Header.Set("Authorization", "Bearer "+s.Key)
	}
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	cloned := *client
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := cloned.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	var doc struct {
		OK     bool    `json:"ok"`
		Events []Event `json:"events"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&doc); err != nil {
		return "", err
	}
	if !doc.OK {
		return "", errors.New("upstream unavailable")
	}
	raw, err := json.Marshal(doc.Events)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func isPrivateHost(host string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate()
}
