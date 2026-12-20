package app

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
)

// artistSearchSources 是歌手搜索的固定数据源名称。
const (
	artistSourceMusicBrainz = "musicbrainz"
	artistSourceITunes      = "itunes"
	artistSourceNetEase     = "netease"
)

// artistSearchSourceOrder 固定了并发结果合并时的遍历顺序。各源可以以任意顺序返回，
// 但展开、去重和补全始终按此顺序进行，保证两次相同搜索得到完全一致的结果。
var artistSearchSourceOrder = []string{
	artistSourceMusicBrainz,
	artistSourceITunes,
	artistSourceNetEase,
}

// 各源排序权重（数值越大越靠前）。查询包含 CJK 字符时优先覆盖大陆曲库的网易云，
// 拉丁字母查询时优先 MusicBrainz 权威目录，其次 iTunes，最后网易云。
const (
	artistWeightCJKNetEase       = 40
	artistWeightCJKMusicBrainz   = 30
	artistWeightCJKITunes        = 20
	artistWeightLatinMusicBrainz = 40
	artistWeightLatinITunes      = 30
	artistWeightLatinNetEase     = 20
)

const (
	// artistSearchSourceTimeout 限制每个数据源的抓取时间；超时或失败时该源按缺失跳过，不影响其他源。
	artistSearchSourceTimeout = 8 * time.Second
	// artistSearchEnrichTimeout 限制高分候选详情补全的总耗时。
	artistSearchEnrichTimeout = 4 * time.Second
	// artistSearchEnrichLimit 最多补全的候选数量（按最终排序后的前几个精确/近似命中）。
	artistSearchEnrichLimit = 3
	// artistCandidateLimit 是接口返回的歌手候选上限。
	artistCandidateLimit = 8
)

// intakeJSONGetter 抽象一次 JSON GET，便于在测试中注入桩响应而无需访问外网。
type intakeJSONGetter func(ctx context.Context, rawURL string, out any) error

type artistSearchSources struct {
	musicbrainz func(ctx context.Context, query string) ([]mbArtistCandidate, error)
	itunes      func(ctx context.Context, query string) ([]mbArtistCandidate, error)
	netease     func(ctx context.Context, query string) ([]mbArtistCandidate, error)
	enrich      func(ctx context.Context, candidate *mbArtistCandidate)
}

func artistSearchQueryIsCJK(query string) bool {
	for _, r := range query {
		switch {
		case unicode.Is(unicode.Han, r):
			return true
		case r >= 0x3040 && r <= 0x30FF:
			return true
		case r >= 0xAC00 && r <= 0xD7AF:
			return true
		}
	}
	return false
}

func artistSourceWeight(source string, cjk bool) int {
	if cjk {
		switch source {
		case artistSourceNetEase:
			return artistWeightCJKNetEase
		case artistSourceMusicBrainz:
			return artistWeightCJKMusicBrainz
		case artistSourceITunes:
			return artistWeightCJKITunes
		}
		return 0
	}
	switch source {
	case artistSourceMusicBrainz:
		return artistWeightLatinMusicBrainz
	case artistSourceITunes:
		return artistWeightLatinITunes
	case artistSourceNetEase:
		return artistWeightLatinNetEase
	}
	return 0
}

func artistSourceRank(source string) int {
	for i, name := range artistSearchSourceOrder {
		if name == source {
			return i
		}
	}
	return len(artistSearchSourceOrder)
}

// artistCandidateSource 推断候选的主要来源。内部 source 字段优先，其次按 MBID 前缀判断。
func artistCandidateSource(c mbArtistCandidate) string {
	if c.source != "" {
		return c.source
	}
	if len(c.Sources) > 0 && c.Sources[0] != "" {
		return c.Sources[0]
	}
	return artistSourceFromID(c.MBID)
}

func artistSourceFromID(id string) string {
	id = strings.TrimSpace(id)
	switch {
	case strings.HasPrefix(id, "itunes-artist:"):
		return artistSourceITunes
	case strings.HasPrefix(id, "netease-artist:"):
		return artistSourceNetEase
	default:
		return artistSourceMusicBrainz
	}
}

func artistCandidateSources(c mbArtistCandidate) []string {
	if len(c.Sources) > 0 {
		return c.Sources
	}
	return []string{artistCandidateSource(c)}
}

func artistCandidateWeight(c mbArtistCandidate, cjk bool) int {
	best := 0
	for _, source := range artistCandidateSources(c) {
		if w := artistSourceWeight(source, cjk); w > best {
			best = w
		}
	}
	return best
}

func artistCandidateNormalizedName(c mbArtistCandidate) string {
	name := strings.TrimSpace(c.Name)
	return artistnorm.Key(name) + "\x00" + strings.ToLower(name)
}

// artistCandidateLess 是全序比较：精确名优先，其次来源权重、分数、归一化名称、
// 主要来源、来源 ID 与展示字段。所有字段都参与比较，任何网络完成顺序都不会影响结果。
func artistCandidateLess(a, b mbArtistCandidate, cjk bool) bool {
	if a.ExactMatch != b.ExactMatch {
		return a.ExactMatch
	}
	aw, bw := artistCandidateWeight(a, cjk), artistCandidateWeight(b, cjk)
	if aw != bw {
		return aw > bw
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if an, bn := artistCandidateNormalizedName(a), artistCandidateNormalizedName(b); an != bn {
		return an < bn
	}
	if as, bs := artistCandidateSource(a), artistCandidateSource(b); as != bs {
		return as < bs
	}
	if aid, bid := strings.ToLower(strings.TrimSpace(a.MBID)), strings.ToLower(strings.TrimSpace(b.MBID)); aid != bid {
		return aid < bid
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	if a.Country != b.Country {
		return a.Country < b.Country
	}
	return a.Disambiguation < b.Disambiguation
}

func mergeStringListUnique(base []string, extra []string, limit int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(base)+len(extra))
	appendValues := func(values []string) {
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			key := strings.ToLower(value)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, value)
			if limit > 0 && len(out) >= limit {
				return
			}
		}
	}
	appendValues(base)
	if limit <= 0 || len(out) < limit {
		appendValues(extra)
	}
	return out
}

func mergeArtistSources(base []string, extra []string) []string {
	merged := mergeStringListUnique(base, extra, 0)
	sort.SliceStable(merged, func(i, j int) bool {
		ri, rj := artistSourceRank(merged[i]), artistSourceRank(merged[j])
		if ri != rj {
			return ri < rj
		}
		return merged[i] < merged[j]
	})
	return merged
}

func artistCandidateExactMatch(c mbArtistCandidate, query string) bool {
	want := artistnorm.Key(query)
	if want == "" {
		return false
	}
	names := append([]string{c.Name}, c.Aliases...)
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if strings.EqualFold(name, strings.TrimSpace(query)) || artistnorm.Key(name) == want {
			return true
		}
	}
	return false
}

// artistCandidateNearExact 用于筛选值得补全详情的候选：精确命中或整词前后缀命中。
func artistCandidateNearExact(c mbArtistCandidate, query string) bool {
	if c.ExactMatch || artistCandidateExactMatch(c, query) {
		return true
	}
	queryTokens := artistNameTokens(query)
	if len(queryTokens) == 0 {
		return false
	}
	names := append([]string{c.Name}, c.Aliases...)
	for _, name := range names {
		tokens := artistNameTokens(name)
		if len(tokens) <= len(queryTokens) {
			continue
		}
		if tokensSuffixEqual(tokens, queryTokens) || tokensPrefixEqual(tokens, queryTokens) {
			return true
		}
	}
	return false
}

func artistNameTokens(value string) []string {
	value = strings.ToLower(strings.TrimSpace(value))
	fields := strings.FieldsFunc(value, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if key := artistnorm.Key(field); key != "" {
			out = append(out, key)
		}
	}
	return out
}

func tokensSuffixEqual(tokens, suffix []string) bool {
	if len(suffix) == 0 || len(tokens) < len(suffix) {
		return false
	}
	offset := len(tokens) - len(suffix)
	for i := range suffix {
		if tokens[offset+i] != suffix[i] {
			return false
		}
	}
	return true
}

func tokensPrefixEqual(tokens, prefix []string) bool {
	if len(prefix) == 0 || len(tokens) < len(prefix) {
		return false
	}
	for i := range prefix {
		if tokens[i] != prefix[i] {
			return false
		}
	}
	return true
}

func normalizeArtistCandidate(c mbArtistCandidate, source string, query string) mbArtistCandidate {
	c.Name = strings.TrimSpace(c.Name)
	c.MBID = strings.TrimSpace(c.MBID)
	c.Country = strings.TrimSpace(c.Country)
	c.Region = strings.TrimSpace(c.Region)
	c.Disambiguation = strings.TrimSpace(c.Disambiguation)
	c.ActiveYears = strings.TrimSpace(c.ActiveYears)
	c.source = source
	c.Sources = mergeArtistSources(c.Sources, []string{source})
	if c.Region == "" {
		c.Region = c.Country
	}
	if c.Country == "" {
		c.Country = c.Region
	}
	c.Aliases = mergeStringListUnique(nil, c.Aliases, 6)
	c.Genres = mergeStringListUnique(nil, c.Genres, 4)
	c.TopSongs = mergeStringListUnique(nil, c.TopSongs, 3)
	if artistCandidateExactMatch(c, query) {
		c.ExactMatch = true
	}
	return c
}

func mergeArtistCandidateFields(dst *mbArtistCandidate, extra mbArtistCandidate) {
	dst.Sources = mergeArtistSources(dst.Sources, extra.Sources)
	if extra.ExactMatch {
		dst.ExactMatch = true
	}
	if extra.Score > dst.Score {
		dst.Score = extra.Score
	}
	if dst.Country == "" {
		dst.Country = extra.Country
	}
	if dst.Region == "" {
		dst.Region = extra.Region
	}
	if dst.Disambiguation == "" {
		dst.Disambiguation = extra.Disambiguation
	}
	if dst.ActiveYears == "" {
		dst.ActiveYears = extra.ActiveYears
	}
	if extra.AlbumCount > dst.AlbumCount {
		dst.AlbumCount = extra.AlbumCount
	}
	dst.Aliases = mergeStringListUnique(dst.Aliases, extra.Aliases, 6)
	dst.Genres = mergeStringListUnique(dst.Genres, extra.Genres, 4)
	dst.TopSongs = mergeStringListUnique(dst.TopSongs, extra.TopSongs, 3)
}

// mergeArtistCandidates 在已排序的候选上做确定性去重：
//   - 同一来源同一 ID 的重复条目直接合并（如分地区查询的 iTunes 结果）；
//   - 不同来源之间按 artistnorm.Key 归并异名同人（如周杰伦/Jay Chou），保留排序最靠前的候选并合并其他字段；
//   - 同一来源但不同 ID 的同名歌手视为不同艺人，保留两条以便前端用地区/消歧信息区分。
//
// 遍历顺序固定为排序后的顺序，因此保留哪一条及合并后的字段完全确定。
func mergeArtistCandidates(sortedRaw []mbArtistCandidate) []mbArtistCandidate {
	out := make([]mbArtistCandidate, 0, len(sortedRaw))
	sourceRefs := make([]map[string]string, 0, len(sortedRaw))
	byRef := map[string]int{}
	byKey := map[string]int{}
	for _, c := range sortedRaw {
		source := artistCandidateSource(c)
		ref := strings.ToLower(strings.TrimSpace(c.MBID))
		if ref != "" {
			if idx, ok := byRef[source+"\x00"+ref]; ok {
				mergeArtistCandidateFields(&out[idx], c)
				continue
			}
		}
		key := artistnorm.Key(c.Name)
		if key != "" {
			if idx, ok := byKey[key]; ok {
				existingRef, seen := sourceRefs[idx][source]
				// 同一来源已有不同 ID 的同名歌手时，说明存在同名不同艺人（或同源多条精确记录），
				// 不能把它们并入第一条；只有来源未出现过或引用相同才允许合并。
				if !seen || existingRef == ref {
					mergeArtistCandidateFields(&out[idx], c)
					if ref != "" {
						if sourceRefs[idx] == nil {
							sourceRefs[idx] = map[string]string{}
						}
						sourceRefs[idx][source] = ref
						byRef[source+"\x00"+ref] = idx
					}
					continue
				}
			}
		}
		idx := len(out)
		out = append(out, c)
		refs := map[string]string{}
		if ref != "" {
			refs[source] = ref
			byRef[source+"\x00"+ref] = idx
		}
		sourceRefs = append(sourceRefs, refs)
		if key != "" {
			if _, exists := byKey[key]; !exists {
				byKey[key] = idx
			}
		}
	}
	return out
}

// searchArtistsDeterministic 并发抓取固定顺序的三个来源，等待全部完成后按统一规则合并排序。
// 任一来源失败或超时都按缺失跳过且不返回错误；最终顺序只取决于排序键，不取决于网络完成顺序。
func searchArtistsDeterministic(ctx context.Context, query string, sources artistSearchSources) []mbArtistCandidate {
	query = strings.TrimSpace(query)
	if query == "" {
		return []mbArtistCandidate{}
	}
	cjk := artistSearchQueryIsCJK(query)
	results := make([][]mbArtistCandidate, len(artistSearchSourceOrder))
	var wg sync.WaitGroup
	for i, source := range artistSearchSourceOrder {
		var fetch func(context.Context, string) ([]mbArtistCandidate, error)
		switch source {
		case artistSourceMusicBrainz:
			fetch = sources.musicbrainz
		case artistSourceITunes:
			fetch = sources.itunes
		case artistSourceNetEase:
			fetch = sources.netease
		}
		if fetch == nil {
			continue
		}
		wg.Add(1)
		go func(index int, source string, fetch func(context.Context, string) ([]mbArtistCandidate, error)) {
			defer wg.Done()
			sourceCtx, cancel := context.WithTimeout(ctx, artistSearchSourceTimeout)
			defer cancel()
			items, err := fetch(sourceCtx, query)
			if err != nil {
				return
			}
			results[index] = items
		}(i, source, fetch)
	}
	wg.Wait()

	raw := make([]mbArtistCandidate, 0, 24)
	for i, source := range artistSearchSourceOrder {
		for _, item := range results[i] {
			if strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.MBID) == "" {
				continue
			}
			raw = append(raw, normalizeArtistCandidate(item, source, query))
		}
	}
	sort.Slice(raw, func(i, j int) bool {
		return artistCandidateLess(raw[i], raw[j], cjk)
	})
	merged := mergeArtistCandidates(raw)
	sort.Slice(merged, func(i, j int) bool {
		return artistCandidateLess(merged[i], merged[j], cjk)
	})
	if len(merged) > artistCandidateLimit {
		merged = merged[:artistCandidateLimit]
	}
	if sources.enrich != nil && len(merged) > 0 {
		enrichCtx, cancel := context.WithTimeout(ctx, artistSearchEnrichTimeout)
		defer cancel()
		enriched := 0
		for i := range merged {
			if enriched >= artistSearchEnrichLimit {
				break
			}
			if !artistCandidateNearExact(merged[i], query) {
				continue
			}
			sources.enrich(enrichCtx, &merged[i])
			enriched++
		}
	}
	return merged
}

func (a *App) defaultArtistSearchSources() artistSearchSources {
	return artistSearchSources{
		musicbrainz: func(ctx context.Context, query string) ([]mbArtistCandidate, error) {
			items, err := fetchMusicBrainzArtistCandidatesWith(ctx, query, httpGetJSON)
			return items, err
		},
		itunes: func(ctx context.Context, query string) ([]mbArtistCandidate, error) {
			items, err := fetchITunesArtistCandidatesWith(ctx, query, httpGetJSON)
			return items, err
		},
		netease: func(ctx context.Context, query string) ([]mbArtistCandidate, error) {
			return a.neteaseSearchArtistCandidates(ctx, query)
		},
		enrich: a.enrichArtistCandidate,
	}
}

// searchIntakeArtists 供接口处理器调用，使用当前 App 的 NetEase 基础地址与 Cookie 设置。
func (a *App) searchIntakeArtists(ctx context.Context, query string) ([]mbArtistCandidate, error) {
	return searchArtistsDeterministic(ctx, query, a.defaultArtistSearchSources()), nil
}

func (a *App) enrichArtistCandidate(ctx context.Context, candidate *mbArtistCandidate) {
	if candidate == nil {
		return
	}
	switch artistCandidateSource(*candidate) {
	case artistSourceNetEase:
		a.enrichNeteaseArtistCandidate(ctx, candidate)
	case artistSourceMusicBrainz:
		enrichMusicBrainzArtistCandidateWith(ctx, candidate, httpGetJSON)
	case artistSourceITunes:
		enrichITunesArtistCandidateWith(ctx, candidate, httpGetJSON)
	}
}

func enrichMusicBrainzArtistCandidateWith(ctx context.Context, candidate *mbArtistCandidate, getJSON intakeJSONGetter) {
	if candidate == nil || strings.TrimSpace(candidate.MBID) == "" || getJSON == nil {
		return
	}
	endpoint := "https://musicbrainz.org/ws/2/artist/" + url.PathEscape(candidate.MBID) + "?inc=genres+tags+aliases&fmt=json"
	var resp struct {
		Country string `json:"country"`
		Area    struct {
			Name string `json:"name"`
		} `json:"area"`
		LifeSpan struct {
			Begin string `json:"begin"`
			End   string `json:"end"`
		} `json:"life-span"`
		Genres []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Tags []struct {
			Name string `json:"name"`
		} `json:"tags"`
		Aliases []struct {
			Name string `json:"name"`
		} `json:"aliases"`
	}
	if err := getJSON(ctx, endpoint, &resp); err != nil {
		return
	}
	if candidate.Region == "" {
		candidate.Region = firstNonEmpty(resp.Country, strings.TrimSpace(resp.Area.Name))
	}
	if candidate.Country == "" {
		candidate.Country = firstNonEmpty(resp.Country, strings.TrimSpace(resp.Area.Name))
	}
	begin := extractReleaseYear(resp.LifeSpan.Begin)
	end := extractReleaseYear(resp.LifeSpan.End)
	if begin != "" && end != "" {
		if begin == end {
			candidate.ActiveYears = begin
		} else {
			candidate.ActiveYears = begin + "-" + end
		}
	} else if begin != "" {
		candidate.ActiveYears = begin + "-"
	} else if end != "" {
		candidate.ActiveYears = "-" + end
	}
	genres := make([]string, 0, len(resp.Genres)+len(resp.Tags))
	for _, genre := range resp.Genres {
		genres = append(genres, genre.Name)
	}
	for _, tag := range resp.Tags {
		genres = append(genres, tag.Name)
	}
	candidate.Genres = mergeStringListUnique(candidate.Genres, genres, 4)
	aliases := make([]string, 0, len(resp.Aliases))
	for _, alias := range resp.Aliases {
		aliases = append(aliases, alias.Name)
	}
	candidate.Aliases = mergeStringListUnique(candidate.Aliases, aliases, 6)
}

func enrichITunesArtistCandidateWith(ctx context.Context, candidate *mbArtistCandidate, getJSON intakeJSONGetter) {
	if candidate == nil || getJSON == nil {
		return
	}
	aid := strings.TrimPrefix(strings.TrimSpace(candidate.MBID), "itunes-artist:")
	if aid == "" || aid == candidate.MBID {
		return
	}
	country := strings.TrimSpace(candidate.Country)
	if country == "" {
		country = "US"
	}
	endpoint := fmt.Sprintf("https://itunes.apple.com/lookup?id=%s&entity=album&country=%s&limit=200", url.QueryEscape(aid), url.QueryEscape(country))
	var resp struct {
		Results []struct {
			WrapperType  string `json:"wrapperType"`
			CollectionID int64  `json:"collectionId"`
		} `json:"results"`
	}
	if err := getJSON(ctx, endpoint, &resp); err != nil {
		return
	}
	seen := map[int64]bool{}
	count := 0
	for _, item := range resp.Results {
		if item.WrapperType != "collection" || item.CollectionID <= 0 || seen[item.CollectionID] {
			continue
		}
		seen[item.CollectionID] = true
		count++
	}
	if count > 0 {
		candidate.AlbumCount = count
	}
}
