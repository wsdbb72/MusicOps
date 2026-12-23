package listening

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	resp, err := client.Do(req)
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
	if strings.HasPrefix(host, "127.") || strings.HasPrefix(host, "10.") || host == "::1" {
		return true
	}
	if strings.HasPrefix(host, "192.168.") {
		return true
	}
	if strings.HasPrefix(host, "172.") {
		var second int
		_, err := fmt.Sscanf(host, "172.%d.", &second)
		return err == nil && second >= 16 && second <= 31
	}
	return false
}
