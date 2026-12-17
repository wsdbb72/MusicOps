package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/uuid"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

// ReleaseSnapshotReader 按抓取时间从新到旧访问指定发行的快照；采用一条后停止读取。
type ReleaseSnapshotReader func(ctx context.Context, id string, since time.Time, use func(request string, body []byte, fetched time.Time) bool) error

// LookupRelease 为管家优先取字段足够的已有资料，命中时返回原抓取时间。
func (c *Client) LookupRelease(ctx context.Context, id string, fields []string, snapshots ReleaseSnapshotReader) (Entity, *time.Time, error) {
	if !uuid.Valid(id) {
		return Entity{}, nil, sources.ErrInvalidQuery
	}
	id = strings.ToLower(id)
	ordered := slices.Clone(fields)
	slices.Sort(ordered)
	include := strings.Join(slices.Compact(ordered), " ")
	address, err := releaseURL(c.baseURL, id, include)
	if err != nil {
		return Entity{}, nil, err
	}
	resource := c.baseURL + "/release/" + id
	// 升级前的对话按字段原顺序散列，后台整理使用两种固定组合。
	legacy := map[string]string{include: address.String()}
	for _, have := range []string{strings.Join(fields, " "), ReleaseIncludes, legacyReleaseIncludes} {
		if _, exists := legacy[have]; !exists {
			u, err := releaseURL(c.baseURL, id, have)
			if err != nil {
				return Entity{}, nil, err
			}
			legacy[have] = u.String()
		}
	}
	var release Entity
	use := func(have string, raw []byte) bool {
		held := strings.Fields(have)
		if !includesReleaseFields(held, fields) {
			return false
		}
		var entity Entity
		if json.Unmarshal(raw, &entity) != nil || !strings.EqualFold(entity.ID, id) || !releaseFieldsPresent(entity, fields) {
			return false
		}
		if len(held) != len(fields) || slices.ContainsFunc(fields, func(wanted string) bool { return !slices.Contains(held, wanted) }) {
			selectReleaseFields(&entity, fields)
		}
		release = entity
		return true
	}
	fetched, cacheErr := c.requests.UseCachedJSONVariant(ctx, resource, legacy, use)
	if cacheErr != nil && !errors.Is(cacheErr, sources.ErrNotFound) {
		return Entity{}, nil, cacheErr
	}
	if snapshots != nil {
		since := c.now().Add(-30 * 24 * time.Hour)
		if fetched.After(since) {
			since = fetched
		}
		err := snapshots(ctx, id, since, func(request string, body []byte, at time.Time) bool {
			u, err := url.ParseRequestURI(request)
			if err != nil || u.Path != address.Path || !at.After(since) || !use(u.Query().Get("inc"), body) {
				return false
			}
			fetched, cacheErr = at, nil
			return true
		})
		if err != nil && (ctx.Err() != nil || fetched.IsZero()) {
			return Entity{}, nil, err
		}
	}
	if cacheErr != nil {
		return Entity{}, nil, cacheErr
	}
	if !fetched.IsZero() {
		return release, &fetched, nil
	}
	incomplete := false
	err = c.requests.GetJSONVariant(ctx, address.String(), resource, include, func(at time.Time, body []byte) bool {
		if !at.IsZero() && use(include, body) {
			fetched = at
			return true
		}
		return false
	}, func(body []byte) (bool, bool) {
		var entity Entity
		if json.Unmarshal(body, &entity) != nil || !strings.EqualFold(entity.ID, id) {
			return false, false
		}
		if slices.Contains(fields, "recordings") && !completeReleaseTracks(entity) {
			incomplete = true
			return false, false
		}
		release = entity
		return false, true
	})
	if incomplete {
		return Entity{}, nil, sources.ErrIncompleteList
	}
	if !fetched.IsZero() {
		return release, &fetched, err
	}
	return release, nil, err
}

func includesReleaseFields(have, want []string) bool {
	for _, field := range want {
		if !slices.Contains(have, field) && !(field == "media" && slices.Contains(have, "recordings")) {
			return false
		}
	}
	return true
}

func releaseFieldsPresent(e Entity, fields []string) bool {
	for _, field := range fields {
		switch field {
		case "artist-credits":
			if e.ArtistCredit == nil {
				return false
			}
		case "labels":
			if e.LabelInfo == nil {
				return false
			}
		case "release-groups":
			if e.ReleaseGroup == nil {
				return false
			}
		case "media", "discids", "recordings", "isrcs":
			if e.Media == nil {
				return false
			}
			if (field == "recordings" || field == "isrcs") && !completeReleaseTracks(e) {
				return false
			}
			for _, m := range e.Media {
				if field == "discids" && m.Discs == nil {
					return false
				}
				if field == "isrcs" && slices.ContainsFunc(m.Tracks, func(t Track) bool { return t.Recording == nil }) {
					return false
				}
			}
		}
	}
	return true
}

func completeReleaseTracks(e Entity) bool {
	if e.Media == nil {
		return false
	}
	total := 0
	for _, m := range e.Media {
		if m.DeclaredTrackCount != nil && *m.DeclaredTrackCount != len(m.Tracks) || m.Tracks == nil && m.DeclaredTrackCount == nil {
			return false
		}
		total += len(m.Tracks)
	}
	return e.TrackCount == nil || *e.TrackCount == total
}

// 较宽的快照只投影本次请求需要的厂牌、署名与曲表。
func selectReleaseFields(e *Entity, fields []string) {
	credits := slices.Contains(fields, "artist-credits")
	if !credits {
		e.ArtistCredit = nil
	}
	if !slices.Contains(fields, "labels") {
		e.LabelInfo = nil
	}
	if !slices.Contains(fields, "release-groups") {
		e.ReleaseGroup = nil
	}
	isrcs, discs := slices.Contains(fields, "isrcs"), slices.Contains(fields, "discids")
	tracks := slices.Contains(fields, "recordings") || isrcs
	if !tracks && !discs && !slices.Contains(fields, "media") {
		e.Media = nil
	}
	for i := range e.Media {
		m := &e.Media[i]
		if !discs {
			m.Discs = nil
		}
		if !tracks {
			m.Tracks = nil
		}
		for j := range m.Tracks {
			t := &m.Tracks[j]
			if !credits {
				t.ArtistCredit = nil
				if t.Recording != nil {
					t.Recording.ArtistCredit = nil
				}
			}
			if !isrcs && t.Recording != nil {
				t.Recording.ISRCs = nil
			}
		}
	}
}
