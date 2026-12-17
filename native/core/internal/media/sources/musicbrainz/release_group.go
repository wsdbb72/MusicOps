package musicbrainz

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/uuid"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

// ReleaseGroupDetails 先用关联列表。达到关联版本上限或需要补曲数时，按组分页读取带介质的发行列表。
func (c *Client) ReleaseGroupDetails(ctx context.Context, id string, withMedia bool, include ...string) (Entity, error) {
	return c.releaseGroupDetails(ctx, id, withMedia, false, include)
}

// 识别用版本摘要保留来源顺序与厂牌、编号，供已有本地标识的版本优先核对。
func (c *Client) ReleaseGroupForMatch(ctx context.Context, id string) (sources.ReleaseGroupDetails, error) {
	group, err := c.releaseGroupDetails(ctx, id, true, true, nil)
	if err != nil {
		return sources.ReleaseGroupDetails{}, err
	}
	editions := releases(group.Releases)
	for i := range editions {
		editions[i].Group = group.GroupMetadata()
	}
	return sources.ReleaseGroupDetails{ID: group.ID, Title: group.Title, Editions: editions, Complete: true}, nil
}

func (c *Client) releaseGroupDetails(ctx context.Context, id string, withMedia, withLabels bool, include []string) (Entity, error) {
	if !slices.Contains(include, "releases") {
		include = append(slices.Clone(include), "releases")
	}
	group, err := c.Lookup(ctx, "release-group", id, include)
	if err != nil {
		return Entity{}, err
	}
	if group.ID != id {
		return Entity{}, sources.ErrUnavailable
	}
	if group.Releases == nil {
		return Entity{}, sources.ErrIncompleteList
	}
	if len(group.Releases) >= 25 || slices.ContainsFunc(group.Releases, func(r Entity) bool {
		return withMedia && len(r.Media) == 0 || withLabels && r.LabelInfo == nil
	}) {
		browseIncludes := "media"
		if withLabels {
			browseIncludes = "media labels"
		}
		var editions []Entity
		total := -1
		for {
			params := url.Values{"release-group": {id}, "limit": {"100"}, "offset": {strconv.Itoa(len(editions))}, "inc": {browseIncludes}}
			var page struct {
				Count    *int     `json:"release-count"`
				Offset   *int     `json:"release-offset"`
				Releases []Entity `json:"releases"`
			}
			incomplete := false
			err := c.get(ctx, "release", params, func(body []byte) (bool, bool) {
				if json.Unmarshal(body, &page) != nil {
					return false, false
				}
				incomplete = page.Count == nil || page.Offset == nil || *page.Offset != len(editions) || len(page.Releases) == 0 ||
					len(page.Releases) > 100 || len(editions)+len(page.Releases) > *page.Count || total >= 0 && *page.Count != total
				return false, !incomplete
			})
			if incomplete {
				return Entity{}, sources.ErrIncompleteList
			}
			if err != nil {
				return Entity{}, err
			}
			total = *page.Count
			editions = append(editions, page.Releases...)
			if len(editions) == *page.Count {
				break
			}
		}
		group.Releases = editions
	}
	seen := make(map[string]bool, len(group.Releases))
	for _, edition := range group.Releases {
		if !uuid.Valid(edition.ID) || seen[strings.ToLower(edition.ID)] {
			return Entity{}, sources.ErrIncompleteList
		}
		seen[strings.ToLower(edition.ID)] = true
	}
	return group, nil
}
