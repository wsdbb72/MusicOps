package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stubJSONGetter(t *testing.T, decide func(rawURL string) (any, error)) intakeJSONGetter {
	t.Helper()
	return func(_ context.Context, rawURL string, out any) error {
		payload, err := decide(rawURL)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		return json.Unmarshal(encoded, out)
	}
}

func TestNeteaseArtistSearchParsesAliasesAndDedupes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/search/get" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("type") != "100" || r.URL.Query().Get("s") != "周杰伦" {
			t.Errorf("unexpected query=%v", r.URL.Query())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"result":{"artists":[
			{"id":6452,"name":"周杰伦","alias":["Jay Chou","周傑倫","Jay Chou","周杰伦"],"area":"华语","albumSize":15},
			{"id":6452,"name":"周杰伦","alias":["重复"],"area":"华语"},
			{"id":6453,"name":"林俊杰","alias":["JJ Lin"],"area":"华语"},
			{"id":6499,"name":"周傑倫","alias":[],"area":"华语"},
			{"id":0,"name":"无效ID","alias":[]},
			{"id":6454,"name":"  ","alias":[]}
		]}}`))
	}))
	defer server.Close()
	application := &App{neteaseBases: map[string]string{"api": server.URL}}
	artists, err := application.neteaseSearchArtistCandidates(context.Background(), "周杰伦")
	if err != nil {
		t.Fatal(err)
	}
	if len(artists) != 2 {
		t.Fatalf("artists=%+v", artists)
	}
	first := artists[0]
	if first.MBID != "netease-artist:6452" || first.NeteaseID != "6452" || first.Name != "周杰伦" {
		t.Fatalf("first=%+v", first)
	}
	if first.Country != "华语" || first.Region != "华语" || first.AlbumCount != 15 {
		t.Fatalf("region=%q/%q albums=%d", first.Country, first.Region, first.AlbumCount)
	}
	if strings.Join(first.Aliases, "|") != "Jay Chou|周傑倫" {
		t.Fatalf("aliases=%v", first.Aliases)
	}
	if len(first.Sources) != 1 || first.Sources[0] != artistSourceNetEase || first.Score != neteaseArtistSearchScore {
		t.Fatalf("sources=%v score=%d", first.Sources, first.Score)
	}
	if artists[1].MBID != "netease-artist:6453" || artists[1].Name != "林俊杰" {
		t.Fatalf("second=%+v", artists[1])
	}
}

func TestNeteaseArtistSearchFallsBackToWebEndpoint(t *testing.T) {
	var fallbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/search/get":
			_, _ = w.Write([]byte(`{"code":405,"msg":"操作频繁"}`))
		case "/api/search/get/web":
			fallbackCalls.Add(1)
			if r.URL.Query().Get("type") != "100" {
				t.Errorf("fallback type=%q", r.URL.Query().Get("type"))
			}
			_, _ = w.Write([]byte(`{"code":200,"result":{"artists":[{"id":42,"name":"陈奕迅","alias":["Eason Chan"],"area":"华语"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application := &App{neteaseBases: map[string]string{"api": server.URL}}
	artists, err := application.neteaseSearchArtistCandidates(context.Background(), "陈奕迅")
	if err != nil || len(artists) != 1 || artists[0].NeteaseID != "42" || fallbackCalls.Load() != 1 {
		t.Fatalf("artists=%+v err=%v fallback=%d", artists, err, fallbackCalls.Load())
	}
}

func TestNeteaseArtistSearchExplicitEmptyResult(t *testing.T) {
	candidates, err := decodeNeteaseArtistSearch([]byte(`{"code":200,"result":{"artists":[]}}`))
	if err != nil || len(candidates) != 0 {
		t.Fatalf("candidates=%+v err=%v", candidates, err)
	}
}

func deterministicSourceSet(delays map[string]time.Duration) artistSearchSources {
	mbItems := []mbArtistCandidate{
		{MBID: "11111111-1111-1111-1111-111111111111", Name: "周杰伦", Country: "TW", Disambiguation: "singer", Score: 100},
		{MBID: "22222222-2222-2222-2222-222222222222", Name: "林俊杰", Country: "SG", Score: 80},
	}
	itunesItems := []mbArtistCandidate{
		{MBID: "itunes-artist:42", Name: "Jay Chou", Country: "TW", Score: 90},
		{MBID: "itunes-artist:43", Name: "林俊杰", Country: "TW", Score: 88},
	}
	neteaseItems := []mbArtistCandidate{
		{MBID: "netease-artist:6452", NeteaseID: "6452", Name: "周杰伦", Country: "华语", Region: "华语", Aliases: []string{"Jay Chou", "周傑倫"}, Score: 95},
	}
	wrapped := func(source string, items []mbArtistCandidate) func(context.Context, string) ([]mbArtistCandidate, error) {
		return func(ctx context.Context, _ string) ([]mbArtistCandidate, error) {
			if delay := delays[source]; delay > 0 {
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return append([]mbArtistCandidate(nil), items...), nil
		}
	}
	return artistSearchSources{
		musicbrainz: wrapped(artistSourceMusicBrainz, mbItems),
		itunes:      wrapped(artistSourceITunes, itunesItems),
		netease:     wrapped(artistSourceNetEase, neteaseItems),
	}
}

func TestArtistSearchDeterministicMergeOrderAcrossCompletionOrders(t *testing.T) {
	orders := []map[string]time.Duration{
		{artistSourceMusicBrainz: 30 * time.Millisecond, artistSourceITunes: 15 * time.Millisecond, artistSourceNetEase: 0},
		{artistSourceMusicBrainz: 0, artistSourceITunes: 30 * time.Millisecond, artistSourceNetEase: 15 * time.Millisecond},
		{artistSourceMusicBrainz: 15 * time.Millisecond, artistSourceITunes: 0, artistSourceNetEase: 30 * time.Millisecond},
		{},
	}
	var baseline string
	for i, delays := range orders {
		got := searchArtistsDeterministic(context.Background(), "周杰伦", deterministicSourceSet(delays))
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			baseline = string(encoded)
		} else if string(encoded) != baseline {
			t.Fatalf("order run %d changed:\n%s\nwant:\n%s", i, encoded, baseline)
		}
	}
	var got []mbArtistCandidate
	if err := json.Unmarshal([]byte(baseline), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("merged=%+v", got)
	}
	first := got[0]
	if first.Name != "周杰伦" || !first.ExactMatch || first.MBID != "netease-artist:6452" {
		t.Fatalf("first=%+v", first)
	}
	// 网易云与 MusicBrainz/iTunes 的同一艺人（含别名 Jay Chou）应合并为一条，并保留网易云最高权重结果。
	if strings.Join(first.Sources, ",") != "musicbrainz,itunes,netease" {
		t.Fatalf("sources=%v", first.Sources)
	}
	if first.Score != 100 {
		t.Fatalf("merged score=%d want max 100", first.Score)
	}
	second := got[1]
	if second.Name != "林俊杰" || second.ExactMatch {
		t.Fatalf("second=%+v", second)
	}
	// MB 权重高于 iTunes，同一名字归并后保留 MBID 并合并来源。
	if !strings.HasPrefix(second.MBID, "22222222-") || strings.Join(second.Sources, ",") != "musicbrainz,itunes" {
		t.Fatalf("second=%+v", second)
	}
}

func TestArtistSearchWeightsAndExactMatchPrecedence(t *testing.T) {
	sources := artistSearchSources{
		musicbrainz: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{
				{MBID: "11111111-1111-1111-1111-111111111111", Name: "HoneyWorks", Score: 100},
				{MBID: "33333333-3333-3333-3333-333333333333", Name: "CHiCO with HoneyWorks", Score: 100},
			}, nil
		},
		itunes: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{{MBID: "itunes-artist:7", Name: "HoneyWorks", Score: 90}}, nil
		},
		netease: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{{MBID: "netease-artist:8", Name: "HoneyWorks", Score: 95}}, nil
		},
	}
	got := searchArtistsDeterministic(context.Background(), "HoneyWorks", sources)
	if len(got) != 2 {
		t.Fatalf("got=%+v", got)
	}
	if got[0].Name != "HoneyWorks" || !got[0].ExactMatch || got[0].MBID != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("latin query should prefer MusicBrainz exact: %+v", got[0])
	}
	if strings.Join(got[0].Sources, ",") != "musicbrainz,itunes,netease" {
		t.Fatalf("sources=%v", got[0].Sources)
	}
	if got[1].Name != "CHiCO with HoneyWorks" || got[1].ExactMatch {
		t.Fatalf("different act absorbed or reordered: %+v", got[1])
	}
}

func TestArtistSearchCJKPrefersNeteaseOverMusicBrainz(t *testing.T) {
	got := searchArtistsDeterministic(context.Background(), "陈奕迅", artistSearchSources{
		musicbrainz: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{{MBID: "11111111-1111-1111-1111-111111111111", Name: "陈奕迅", Score: 100}}, nil
		},
		netease: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{{MBID: "netease-artist:3", Name: "陈奕迅", Score: 95}}, nil
		},
	})
	if len(got) != 1 || got[0].MBID != "netease-artist:3" {
		t.Fatalf("got=%+v", got)
	}
	if strings.Join(got[0].Sources, ",") != "musicbrainz,netease" {
		t.Fatalf("sources=%v", got[0].Sources)
	}
}

func TestArtistSearchKeepsDistinctSameNameArtistsFromSameSource(t *testing.T) {
	got := searchArtistsDeterministic(context.Background(), "Nirvana", artistSearchSources{
		musicbrainz: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{
				{MBID: "11111111-1111-1111-1111-111111111111", Name: "Nirvana", Country: "US", Disambiguation: "US rock band", Score: 100},
				{MBID: "22222222-2222-2222-2222-222222222222", Name: "Nirvana", Country: "GB", Disambiguation: "UK band", Score: 100},
				{MBID: "11111111-1111-1111-1111-111111111111", Name: "Nirvana", Country: "US", Disambiguation: "US rock band", Score: 100},
			}, nil
		},
	})
	if len(got) != 2 {
		t.Fatalf("same-source distinct ids must stay separate, duplicate id merged: %+v", got)
	}
	if got[0].MBID == got[1].MBID {
		t.Fatalf("duplicate MBID leaked: %+v", got)
	}
}

func TestArtistSearchSkipsFailingOrMissingSources(t *testing.T) {
	got := searchArtistsDeterministic(context.Background(), "周杰伦", artistSearchSources{
		musicbrainz: func(context.Context, string) ([]mbArtistCandidate, error) {
			return nil, fmt.Errorf("boom")
		},
		netease: func(context.Context, string) ([]mbArtistCandidate, error) {
			return []mbArtistCandidate{{MBID: "netease-artist:9", Name: "周杰伦", Score: 95}}, nil
		},
	})
	if len(got) != 1 || got[0].MBID != "netease-artist:9" || !got[0].ExactMatch {
		t.Fatalf("got=%+v", got)
	}
}

func TestITunesArtistCreditMatchesIdentityRules(t *testing.T) {
	cases := []struct {
		query, candidate string
		want             bool
	}{
		{"HoneyWorks", "CHiCO with HoneyWorks", false},
		{"HoneyWorks", "HoneyWorks", true},
		{"HoneyWorks", " honeyworks ", true},
		{"CHiCO with HoneyWorks", "CHiCO with HoneyWorks", true},
		{"CHiCO with HoneyWorks", "HoneyWorks", false},
		{"周杰伦", "周傑倫", true},
		{"Jay Chou", "周杰伦", true},
		{"周杰伦", "周杰伦翻唱", false},
		{"The Beatles", "Beatles", false},
		{"", "HoneyWorks", false},
	}
	for _, tc := range cases {
		if got := itunesArtistCreditMatches(tc.query, tc.candidate); got != tc.want {
			t.Errorf("itunesArtistCreditMatches(%q, %q)=%v want %v", tc.query, tc.candidate, got, tc.want)
		}
	}
}

func TestFetchITunesArtistReleasesFiltersHoneyWorksAndChicoWithStubbedJSON(t *testing.T) {
	requests := 0
	getJSON := stubJSONGetter(t, func(rawURL string) (any, error) {
		requests++
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		term := parsed.Query().Get("term")
		if parsed.Query().Get("entity") != "album" {
			t.Errorf("entity=%q", parsed.Query().Get("entity"))
		}
		results := []map[string]any{
			{"wrapperType": "collection", "collectionId": 11, "artistName": "HoneyWorks", "collectionName": "HoneyWorks Best", "releaseDate": "2020-01-01T00:00:00Z"},
			{"wrapperType": "collection", "collectionId": 22, "artistName": "CHiCO with HoneyWorks", "collectionName": "CHiCO Works", "releaseDate": "2021-01-01T00:00:00Z"},
			{"wrapperType": "collection", "collectionId": 33, "artistName": "HoneyWorks Tribute Band", "collectionName": "Tribute", "releaseDate": "2019-01-01T00:00:00Z"},
		}
		if term == "CHiCO with HoneyWorks" {
			results = append(results, map[string]any{"wrapperType": "collection", "collectionId": 44, "artistName": "CHiCO with HoneyWorks", "collectionName": "CHiCO Second", "releaseDate": "2022-01-01T00:00:00Z"})
		}
		return map[string]any{"results": results}, nil
	})
	honey := fetchITunesArtistReleasesWith(context.Background(), "HoneyWorks", "", getJSON)
	if len(honey) != 1 || honey[0].Title != "HoneyWorks Best" || honey[0].ID != "itunes-11" {
		t.Fatalf("HoneyWorks releases=%+v", honey)
	}
	chico := fetchITunesArtistReleasesWith(context.Background(), "CHiCO with HoneyWorks", "", getJSON)
	if len(chico) != 2 {
		t.Fatalf("CHiCO releases=%+v", chico)
	}
	gotTitles := []string{chico[0].Title, chico[1].Title}
	if strings.Join(gotTitles, "|") != "CHiCO Works|CHiCO Second" {
		t.Fatalf("CHiCO titles absorbed other act: %v", gotTitles)
	}
	if requests != 2 {
		t.Fatalf("requests=%d", requests)
	}
}

func TestFetchITunesArtistReleasesChineseAliasIdentity(t *testing.T) {
	getJSON := stubJSONGetter(t, func(rawURL string) (any, error) {
		parsed, _ := url.Parse(rawURL)
		country := parsed.Query().Get("country")
		if country == "TW" {
			return map[string]any{"results": []map[string]any{
				{"wrapperType": "collection", "collectionId": 1, "artistName": "周傑倫", "collectionName": "范特西", "releaseDate": "2001-09-14T00:00:00Z"},
				{"wrapperType": "collection", "collectionId": 2, "artistName": "周杰倫翻唱", "collectionName": "翻唱", "releaseDate": "2002-01-01T00:00:00Z"},
				{"wrapperType": "collection", "collectionId": 3, "artistName": "周杰倫", "collectionName": "八度空間", "releaseDate": "2002-07-18T00:00:00Z"},
			}}, nil
		}
		return map[string]any{"results": []map[string]any{}}, nil
	})
	releases := fetchITunesArtistReleasesWith(context.Background(), "周杰伦", "", getJSON)
	if len(releases) != 2 || releases[0].Title != "范特西" || releases[1].Title != "八度空間" {
		t.Fatalf("releases=%+v", releases)
	}
}

func TestMBArtistOfficialReleasesConsumesAllPagesUntilEmpty(t *testing.T) {
	const pages = 7
	const perPage = mbReleasePageLimit
	var requests atomic.Int32
	offsets := map[string]bool{}
	getJSON := stubJSONGetter(t, func(rawURL string) (any, error) {
		requests.Add(1)
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(parsed.Host, "musicbrainz.org") || parsed.Path != "/ws/2/release-group" {
			t.Fatalf("unexpected url=%s", rawURL)
		}
		if parsed.Query().Get("limit") != fmt.Sprintf("%d", mbReleasePageLimit) {
			t.Fatalf("limit=%q", parsed.Query().Get("limit"))
		}
		rtype := parsed.Query().Get("type")
		offset := 0
		if raw := parsed.Query().Get("offset"); raw != "" {
			if _, err := fmt.Sscanf(raw, "%d", &offset); err != nil {
				t.Fatalf("offset=%q", raw)
			}
		}
		if rtype != "album" {
			return map[string]any{"release-groups": []any{}}, nil
		}
		offsets[fmt.Sprintf("%d", offset)] = true
		if offset >= pages*perPage {
			return map[string]any{"release-groups": []any{}}, nil
		}
		groups := make([]map[string]any, 0, perPage)
		for i := 0; i < perPage; i++ {
			index := offset + i
			groups = append(groups, map[string]any{
				"id": fmt.Sprintf("00000000-0000-0000-0000-%012d", index), "title": fmt.Sprintf("Album %04d", index),
				"primary-type": "Album", "first-release-date": fmt.Sprintf("%04d-01-01", 1990+index%30),
			})
		}
		return map[string]any{"release-groups": groups, "release-group-count": pages * perPage}, nil
	})
	releases, truncated, err := mbArtistOfficialReleasesReport(context.Background(), "11111111-1111-1111-1111-111111111111", "Prolific", getJSON)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("complete catalog should not be truncated")
	}
	if len(releases) != pages*perPage {
		t.Fatalf("releases=%d want %d", len(releases), pages*perPage)
	}
	for page := 0; page < pages; page++ {
		if !offsets[fmt.Sprintf("%d", page*perPage)] {
			t.Fatalf("page offset %d was not requested: %v", page*perPage, offsets)
		}
	}
	if !offsets[fmt.Sprintf("%d", pages*perPage)] {
		t.Fatalf("terminating empty page was not requested: %v", offsets)
	}
	// 7 页专辑 + 空页 + EP 空页 = 9 次（不再因旧的 5 页上限提前截止）
	if requests.Load() != pages+2 {
		t.Fatalf("requests=%d want %d", requests.Load(), pages+2)
	}
}

func TestMBArtistOfficialReleasesMarksTruncatedAtPageCap(t *testing.T) {
	albumRequests := 0
	getJSON := stubJSONGetter(t, func(rawURL string) (any, error) {
		parsed, _ := url.Parse(rawURL)
		if parsed.Query().Get("type") != "album" {
			return map[string]any{"release-groups": []any{}}, nil
		}
		albumRequests++
		offset := 0
		if raw := parsed.Query().Get("offset"); raw != "" {
			_, _ = fmt.Sscanf(raw, "%d", &offset)
		}
		groups := make([]map[string]any, 0, mbReleasePageLimit)
		for i := 0; i < mbReleasePageLimit; i++ {
			groups = append(groups, map[string]any{
				"id": fmt.Sprintf("00000000-0000-0000-0001-%012d", offset+i), "title": fmt.Sprintf("Album %05d", offset+i),
				"primary-type": "Album", "first-release-date": "2020-01-01",
			})
		}
		return map[string]any{"release-groups": groups}, nil
	})
	releases, truncated, err := mbArtistOfficialReleasesReport(context.Background(), "11111111-1111-1111-1111-111111111111", "Huge", getJSON)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("page-cap catalog must be marked truncated")
	}
	if albumRequests != mbMaxReleasePages || len(releases) != mbMaxReleasePages*mbReleasePageLimit {
		t.Fatalf("albumRequests=%d releases=%d", albumRequests, len(releases))
	}
}

func TestMBArtistOfficialReleasesDedupesByIdentityPreservingDistinctSameTitle(t *testing.T) {
	page := 0
	getJSON := stubJSONGetter(t, func(rawURL string) (any, error) {
		parsed, _ := url.Parse(rawURL)
		if parsed.Query().Get("type") != "album" {
			return map[string]any{"release-groups": []any{}}, nil
		}
		offset := 0
		if raw := parsed.Query().Get("offset"); raw != "" {
			_, _ = fmt.Sscanf(raw, "%d", &offset)
		}
		if offset > 0 {
			return map[string]any{"release-groups": []any{}}, nil
		}
		page++
		return map[string]any{"release-groups": []map[string]any{
			{"id": "00000000-0000-0000-0000-000000000001", "title": "Same Name", "primary-type": "Album", "first-release-date": "2020-01-01"},
			{"id": "00000000-0000-0000-0000-000000000001", "title": "Same Name", "primary-type": "Album", "first-release-date": "2020-01-01"},
			{"id": "00000000-0000-0000-0000-000000000002", "title": "Same Name", "primary-type": "Album", "first-release-date": "2021-01-01"},
			{"id": "00000000-0000-0000-0000-000000000003", "title": "Same Name", "primary-type": "EP", "first-release-date": "2020-01-01"},
		}}, nil
	})
	releases, _, err := mbArtistOfficialReleasesReport(context.Background(), "11111111-1111-1111-1111-111111111111", "Artist", getJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 3 || page != 1 {
		t.Fatalf("distinct same-title releases collapsed: %+v", releases)
	}
	if releases[0].ID != "00000000-0000-0000-0000-000000000002" {
		t.Fatalf("expected newest first, got %+v", releases[0])
	}
}

func TestMBArtistOfficialReleasesITunesFallbackDedupesByCollectionID(t *testing.T) {
	getJSON := stubJSONGetter(t, func(rawURL string) (any, error) {
		parsed, _ := url.Parse(rawURL)
		if parsed.Host == "itunes.apple.com" {
			country := parsed.Query().Get("country")
			results := []map[string]any{
				{"wrapperType": "collection", "collectionId": 501, "artistName": "周杰伦", "collectionName": "同名专辑", "releaseDate": "2000-11-01T00:00:00Z"},
				{"wrapperType": "collection", "collectionId": 502, "artistName": "周杰伦", "collectionName": "同名专辑", "releaseDate": "2000-11-01T00:00:00Z"},
			}
			if country == "HK" {
				results = append(results, map[string]any{"wrapperType": "collection", "collectionId": 501, "artistName": "周杰伦", "collectionName": "同名专辑", "releaseDate": "2000-11-01T00:00:00Z"})
			}
			return map[string]any{"results": results}, nil
		}
		return map[string]any{"release-groups": []any{}}, nil
	})
	releases, _, err := mbArtistOfficialReleasesReport(context.Background(), "11111111-1111-1111-1111-111111111111", "周杰伦", getJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 2 {
		t.Fatalf("distinct iTunes collections with same title collapsed or duplicate collection kept: %+v", releases)
	}
	if releases[0].ID != "itunes-501" || releases[1].ID != "itunes-502" {
		t.Fatalf("releases=%+v", releases)
	}
}

func TestNeteaseArtistSubscriptionPaginatesUntilEmptyWhenTotalMissing(t *testing.T) {
	const perPage = 100
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/artist/songs" {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		offset := 0
		_, _ = fmt.Sscanf(r.URL.Query().Get("offset"), "%d", &offset)
		songs := []map[string]any{}
		if offset == 0 {
			for id := 1; id <= perPage; id++ {
				songs = append(songs, map[string]any{"id": id, "name": fmt.Sprintf("Song %d", id), "ar": []map[string]any{{"id": 6452, "name": "Artist"}}, "al": map[string]any{"id": 900 + id, "name": "Album"}, "dt": 180000})
			}
		} else if offset == perPage {
			// 第二页包含一条与第一页重复的歌曲 ID，必须跳过重复但不丢弃本页其他歌曲。
			for id := perPage; id < 2*perPage; id++ {
				songs = append(songs, map[string]any{"id": id, "name": fmt.Sprintf("Song %d", id), "ar": []map[string]any{{"id": 6452, "name": "Artist"}}, "al": map[string]any{"id": 900 + id, "name": "Album"}, "dt": 180000})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		// 故意省略 more/total：满页必须继续翻页，直到空页确认到底。
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs})
	}))
	defer server.Close()
	application := &App{neteaseBases: map[string]string{"api": server.URL}}
	remote, err := application.fetchNeteaseSubscriptionArtist(context.Background(), "6452")
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.Tracks) != 2*perPage-1 || remote.Truncated {
		t.Fatalf("tracks=%d truncated=%v", len(remote.Tracks), remote.Truncated)
	}
	if remote.Tracks[0].NeteaseSongID != 1 || remote.Tracks[len(remote.Tracks)-1].NeteaseSongID != 2*perPage-1 {
		t.Fatalf("first=%d last=%d", remote.Tracks[0].NeteaseSongID, remote.Tracks[len(remote.Tracks)-1].NeteaseSongID)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests=%d want 3", requests.Load())
	}
}

func TestNeteaseArtistSubscriptionKeepsPrefixWithTruncatedOnMidPageFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offset := r.URL.Query().Get("offset")
		if offset != "0" {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		songs := make([]map[string]any, 0, 100)
		for id := 1; id <= 100; id++ {
			songs = append(songs, map[string]any{"id": id, "name": fmt.Sprintf("Song %d", id), "ar": []map[string]any{{"id": 6452, "name": "Artist"}}, "al": map[string]any{"id": 900 + id, "name": "Album"}, "dt": 180000})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs, "more": true, "total": 250})
	}))
	defer server.Close()
	application := &App{neteaseBases: map[string]string{"api": server.URL}}
	remote, err := application.fetchNeteaseSubscriptionArtist(context.Background(), "6452")
	if err != nil {
		t.Fatalf("partial prefix should be kept with truncated marker: %v", err)
	}
	if len(remote.Tracks) != 100 || !remote.Truncated {
		t.Fatalf("tracks=%d truncated=%v", len(remote.Tracks), remote.Truncated)
	}
}

func TestNeteaseArtistAlbumReleasesDedupesAlbums(t *testing.T) {
	tracks := []playlistTrack{
		{Title: "A", Album: "第一张", NeteaseAlbumID: 11},
		{Title: "B", Album: "第一张", NeteaseAlbumID: 11},
		{Title: "C", Album: "第二张", NeteaseAlbumID: 12},
		{Title: "D", Album: "第一张", NeteaseAlbumID: 13},
	}
	releases := neteaseArtistAlbumReleases(tracks)
	if len(releases) != 3 || releases[0].Title != "第一张" || releases[1].Title != "第二张" || releases[2].ID != "netease-album-13" {
		t.Fatalf("releases=%+v", releases)
	}
}

func TestArtistSearchEnrichesAtMostThreeCandidates(t *testing.T) {
	enrichedIDs := []string{}
	calls := 0
	items := []mbArtistCandidate{
		{MBID: "11111111-1111-1111-1111-111111111101", Name: "A", Score: 100},
		{MBID: "11111111-1111-1111-1111-111111111102", Name: "A", Score: 100},
		{MBID: "11111111-1111-1111-1111-111111111103", Name: "A", Score: 100},
		{MBID: "11111111-1111-1111-1111-111111111104", Name: "A", Score: 100},
		{MBID: "11111111-1111-1111-1111-111111111105", Name: "Totally Different", Score: 10},
	}
	got := searchArtistsDeterministic(context.Background(), "A", artistSearchSources{
		musicbrainz: func(context.Context, string) ([]mbArtistCandidate, error) {
			return append([]mbArtistCandidate(nil), items...), nil
		},
		enrich: func(_ context.Context, candidate *mbArtistCandidate) {
			calls++
			enrichedIDs = append(enrichedIDs, candidate.MBID)
			candidate.Genres = []string{"Pop"}
			candidate.ActiveYears = "2000-"
		},
	})
	if calls != artistSearchEnrichLimit {
		t.Fatalf("enrich calls=%d want %d", calls, artistSearchEnrichLimit)
	}
	if len(got) != len(items) {
		t.Fatalf("got=%d", len(got))
	}
	if len(enrichedIDs) != artistSearchEnrichLimit {
		t.Fatalf("enriched=%v", enrichedIDs)
	}
	if len(got[0].Genres) != 1 || got[0].Genres[0] != "Pop" || got[0].ActiveYears != "2000-" {
		t.Fatalf("enriched fields not retained: %+v", got[0])
	}
	if len(got[3].Genres) != 0 {
		t.Fatalf("4th candidate must not be enriched: %+v", got[3])
	}
}

func TestNeteaseArtistEnrichmentFillsSummaryFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/artist/6452" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"artist":{"id":6452,"name":"周杰伦","alias":["Jay Chou"],"area":"华语","albumSize":16},"hotSongs":[
			{"name":"晴天"},{"name":"七里香"},{"name":"稻香"},{"name":"夜曲"}
		]}`))
	}))
	defer server.Close()
	application := &App{neteaseBases: map[string]string{"api": server.URL}}
	candidate := mbArtistCandidate{MBID: "netease-artist:6452", NeteaseID: "6452", Name: "周杰伦", source: artistSourceNetEase}
	application.enrichNeteaseArtistCandidate(context.Background(), &candidate)
	if candidate.Country != "华语" || candidate.Region != "华语" || candidate.AlbumCount != 16 {
		t.Fatalf("candidate=%+v", candidate)
	}
	if strings.Join(candidate.TopSongs, "|") != "晴天|七里香|稻香" {
		t.Fatalf("top songs bounded/deduped wrong: %v", candidate.TopSongs)
	}
	if len(candidate.Aliases) != 1 || candidate.Aliases[0] != "Jay Chou" {
		t.Fatalf("aliases=%v", candidate.Aliases)
	}
}
