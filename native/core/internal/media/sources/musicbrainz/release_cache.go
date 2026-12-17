package musicbrainz

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

func releaseURL(base, id, inc string) (*url.URL, error) {
	u, err := url.Parse(base + "/release/" + strings.ToLower(id))
	if err != nil {
		return nil, err
	}
	u.Host = strings.ToLower(u.Host)
	params := url.Values{"fmt": {"json"}}
	if inc != "" {
		params.Set("inc", inc)
	}
	u.RawQuery = params.Encode()
	return u, nil
}

type releaseCacheEntry struct {
	Status    int
	Body      string
	StoredAt  time.Time `json:"stored_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// GET 键和过期时间沿用来源缓存。读取原始返回的时间与离线署名回填共用此入口。
func readCachedRelease(directory string, u *url.URL, now time.Time) (*releaseCacheEntry, error) {
	if directory == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte("GET " + u.String()))
	key := hex.EncodeToString(sum[:])
	data, err := os.ReadFile(filepath.Join(directory, "sources", "cache", "musicbrainz", key[:2], key+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entry releaseCacheEntry
	if json.Unmarshal(data, &entry) != nil || entry.Status != 200 || !now.Before(entry.ExpiresAt) {
		return nil, nil
	}
	return &entry, nil
}

// CachedRelease 供离线回填读取新旧有效缓存。旧响应只用于已有的发行组与署名投影。
func CachedRelease(directory, base, id string, now time.Time) (*sources.Release, error) {
	for _, inc := range []string{ReleaseIncludes, legacyReleaseIncludes} {
		u, err := releaseURL(base, id, inc)
		if err != nil {
			return nil, err
		}
		entry, err := readCachedRelease(directory, u, now)
		if err != nil {
			return nil, err
		}
		if entry != nil {
			var e Entity
			if json.Unmarshal([]byte(entry.Body), &e) == nil && e.ID == id {
				r := release(e, true)
				return &r, nil
			}
		}
	}
	return nil, nil
}
