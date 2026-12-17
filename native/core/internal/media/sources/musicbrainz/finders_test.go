package musicbrainz

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/egress"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

const (
	fixtureMBID = "abcde012-3456-3789-8abc-def012345678"
	creditJSON  = `[{"name":"署名","joinphrase":" & ","artist":{"id":"art","name":"标准名"}}]`
	releaseJSON = `{"id":"rel","title":"发行","date":"2001","country":"JP","status":"Official","barcode":"0123456789012","artist-credit":` + creditJSON + `,
 "label-info":[{"catalog-number":"CAT-1","label":{"name":"厂牌"}}],"release-group":{"id":"grp","title":"专辑","primary-type":"Album","first-release-date":"2000"},
 "media":[{"position":1,"format":"CD","title":"第一碟","track-count":1,"discs":[{"id":"disc-id"},{"id":"disc-alt"}],
 "tracks":[{"position":1,"number":"A1","id":"trk","title":"曲名","length":1010,"artist-credit":` + creditJSON + `,"recording":{"id":"rec","title":"录音","length":2030,"isrcs":["USABC2300001"]}}]},
 {"position":2,"format":"Digital Media","title":"第二碟","track-count":0,"tracks":[]}]}`
	recordingJSON = `{"id":"rec","title":"录音","length":2030,"isrcs":["USABC2300001"],"artist-credit":` + creditJSON + `,"releases":[{"id":"rel","title":"发行"}]}`
	artistJSON    = `{"id":"art","name":"标准名","sort-name":"排序","type":"Person","country":"JP","disambiguation":"区别","aliases":[{"name":"别名","primary":true,"locale":"zh"}]}`
)

// 本地服务与适配器走完整 HTTP 链路，每个用例有独立的限速器。
func localOptions(t *testing.T, handler http.HandlerFunc) Options {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return Options{BaseURL: server.URL + "/ws/2", NewClient: func(egress.Options) (*http.Client, error) { return server.Client(), nil }, Limiter: sources.NewLimiter(0, nil, nil)}
}

func queryClient(t *testing.T, path string, params url.Values, status int, body string) *Client {
	t.Helper()
	var hits atomic.Int32
	params.Set("fmt", "json")
	opts := localOptions(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "GET" || r.URL.Path != "/ws/2/"+path || !reflect.DeepEqual(r.URL.Query(), params) {
			t.Errorf("请求 %s %s，期望 GET /ws/2/%s?%s", r.Method, r.URL, path, params.Encode())
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	t.Cleanup(func() {
		if n := hits.Load(); n != 1 {
			t.Errorf("出站 %d 次，期望 1", n)
		}
	})
	return New(opts)
}

func TestLookupProjections(t *testing.T) {
	ctx := t.Context()
	id := strings.ToUpper(fixtureMBID)
	credits := []sources.Credit{{ArtistID: "art", Name: "署名", JoinPhrase: " & "}}
	t.Run("release", func(t *testing.T) {
		c := queryClient(t, "release/"+fixtureMBID, url.Values{"inc": {"recordings isrcs artist-credits labels release-groups media discids genres tags recording-level-rels work-rels work-level-rels artist-rels recording-rels"}}, 200, releaseJSON)
		got, err := c.ReleaseByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		length := int64(1010)
		want := sources.Release{ID: "rel", Title: "发行", Date: "2001", Country: "JP", Status: "Official", Barcode: "0123456789012", Artists: credits, Complete: true,
			Labels: []sources.Label{{Name: "厂牌", CatalogNumber: "CAT-1"}}, Group: sources.Group{ID: "grp", Title: "专辑", PrimaryType: "Album", FirstReleaseDate: "2000"},
			Media: []sources.Medium{
				{Position: 1, Title: "第一碟", Format: "CD", TrackCount: 1, DiscIDs: []string{"disc-id", "disc-alt"},
					Tracks: []sources.Track{{ID: "trk", Position: 1, Number: "A1", Title: "曲名", LengthMS: &length, Artists: credits, RecordingID: "rec", RecordingTitle: "录音", ISRCs: []string{"USABC2300001"}}}},
				{Position: 2, Title: "第二碟", Format: "Digital Media"},
			}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("发行投影=%+v，期望 %+v", got, want)
		}
	})
	t.Run("recording", func(t *testing.T) {
		body := strings.Replace(recordingJSON, `"id":"rel","title":"发行"`,
			`"id":"rel","title":"发行","track-count":8,"media":[{"position":1,"track-count":2}]`, 1)
		c := queryClient(t, "recording/"+fixtureMBID, url.Values{"inc": {"artist-credits isrcs releases"}}, 200, body)
		got, err := c.RecordingByID(ctx, id)
		if err != nil || got.ID != "rec" || got.Title != "录音" || got.LengthMS == nil || *got.LengthMS != 2030 || !slices.Equal(got.Artists, credits) || !slices.Equal(got.ISRCs, []string{"USABC2300001"}) || len(got.Releases) != 1 || got.Releases[0].ID != "rel" || got.Releases[0].Complete {
			t.Fatalf("录音投影=%+v %v", got, err)
		}
		release := got.Releases[0]
		if release.TotalTracks != 8 || len(release.Media) != 1 || release.Media[0].TrackCount != 2 {
			t.Fatalf("录音下的发行摘要应保留发行总曲数与所列碟的曲数，实际 %+v", release)
		}
	})
	t.Run("artist", func(t *testing.T) {
		c := queryClient(t, "artist/"+fixtureMBID, url.Values{"inc": {"aliases url-rels"}}, 200, artistJSON)
		got, err := c.ArtistByID(ctx, id)
		want := sources.Artist{ID: "art", Name: "标准名", SortName: "排序", Type: "Person", Country: "JP", Disambiguation: "区别", Aliases: []sources.Alias{{Name: "别名", Locale: "zh", Primary: true}}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("艺人投影=%+v %v", got, err)
		}
	})
}

func TestSearchQueries(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, query, limit string
		call               func(*Client) ([]sources.Release, error)
	}{
		{"barcode12", "barcode:123456789012 OR barcode:0123456789012", "25", func(c *Client) ([]sources.Release, error) { return c.ReleasesByBarcode(ctx, "123456789012") }},
		{"barcode13", "barcode:123456789012 OR barcode:0123456789012", "25", func(c *Client) ([]sources.Release, error) { return c.ReleasesByBarcode(ctx, "0123456789012") }},
		{"catalog", `catno:"C\-1" AND label:"A\/B \"C\""`, "25", func(c *Client) ([]sources.Release, error) { return c.ReleasesByCatalog(ctx, "C-1", `A/B "C"`) }},
		{"catalogWithoutLabel", `catno:"C1"`, "25", func(c *Client) ([]sources.Release, error) { return c.ReleasesByCatalog(ctx, "C1", "") }},
		{"release", `release:"a\+b" AND artist:"c\&\&d" AND tracks:12`, "10", func(c *Client) ([]sources.Release, error) {
			return c.SearchReleases(ctx, sources.ReleaseQuery{Title: "a+b", Artist: "c&&d", TrackCount: 12})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queryClient(t, "release", url.Values{"query": {tc.query}, "limit": {tc.limit}}, 200, `{"releases":[`+releaseJSON+`]}`)
			got, err := tc.call(c)
			if err != nil || len(got) != 1 || got[0].ID != "rel" || got[0].Complete {
				t.Fatalf("搜索投影=%+v %v", got, err)
			}
			want := []sources.Medium{
				{Position: 1, Title: "第一碟", Format: "CD", TrackCount: 1, DiscIDs: []string{"disc-id", "disc-alt"}},
				{Position: 2, Title: "第二碟", Format: "Digital Media"},
			}
			if !reflect.DeepEqual(got[0].Media, want) {
				t.Fatalf("搜索碟片=%+v，期望 %+v", got[0].Media, want)
			}
		})
	}
	t.Run("recording", func(t *testing.T) {
		length := int64(120000)
		c := queryClient(t, "recording", url.Values{"limit": {"10"}, "query": {`recording:"A\?" AND artist:"B" AND dur:[115000 TO 125000]`}}, 200, `{"recordings":[`+recordingJSON+`]}`)
		got, err := c.SearchRecordings(ctx, sources.RecordingQuery{Title: "A?", Artist: "B", LengthMS: &length})
		if err != nil || len(got) != 1 || got[0].ID != "rec" {
			t.Fatalf("录音=%+v %v", got, err)
		}
	})
	t.Run("artist", func(t *testing.T) {
		c := queryClient(t, "artist", url.Values{"query": {`"\\\+\-\&\&\|\|\!\(\)\{\}\[\]\^\"\~\*\?\:\/"`}, "limit": {"10"}}, 200, `{"artists":[`+artistJSON+`]}`)
		got, err := c.SearchArtists(ctx, `\+-&&||!(){}[]^"~*?:/`)
		if err != nil || len(got) != 1 || got[0].ID != "art" {
			t.Fatalf("艺人=%+v %v", got, err)
		}
	})
	for _, tc := range []struct {
		name          string
		status, count int
	}{{"isrc", 200, 2}, {"isrcMissing", 404, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			c := queryClient(t, "isrc/USABC2300001", url.Values{"inc": {"artist-credits releases"}}, tc.status, `{"isrc":"USABC2300001","recordings":[{"id":"r1"},{"id":"r2"}]}`)
			got, err := c.RecordingsByISRC(ctx, " us-Abc-23-00001 ")
			if err != nil || len(got) != tc.count || (len(got) == 2 && (got[0].ID != "r1" || got[1].ID != "r2")) {
				t.Fatalf("ISRC=%+v %v", got, err)
			}
		})
	}
}

func TestReleaseSearchPageWithYearAndOffset(t *testing.T) {
	const expression = `release:"合成专辑" AND artist:"合成艺人" AND tracks:3 AND date:1998`
	c := queryClient(t, "release", url.Values{
		"query": {expression}, "limit": {"100"}, "offset": {"100"},
	}, 200, `{"count":162,"offset":100,"releases":[{"id":"`+fixtureMBID+`","track-count":3,"media":[{"position":1,"track-count":3}]}]}`)
	page, err := c.SearchReleasePage(t.Context(), ReleaseSearch{Title: "合成专辑", Artist: "合成艺人", TrackCount: 3, Year: 1998, Offset: 100})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != fixtureMBID {
		t.Fatalf("发行页 %+v，错误 %v", page, err)
	}
	if page.Count == nil || *page.Count != 162 || page.Offset == nil || *page.Offset != 100 ||
		page.Limit != 100 || page.Returned != 1 || page.Complete {
		t.Fatalf("应保留分页依据，实际 %+v", page.PageInfo)
	}
	counts := page.Counts[fixtureMBID]
	if counts.Total == nil || *counts.Total != 3 || len(counts.Media) != 1 || counts.Media[0] == nil || *counts.Media[0] != 3 {
		t.Fatalf("应保留总曲数及每碟曲数，实际 %+v", counts)
	}
}

func TestRecordingNameSearchDurationRange(t *testing.T) {
	for _, tc := range []struct {
		name, duration string
		length         int64
	}{
		{"短曲绝对容差", "dur:[115000 TO 125000]", 120000},
		{"长曲反推百分比并向外取整", "dur:[392156 TO 408164]", 400000},
		{"下界为零", "dur:[0 TO 7000]", 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expression := `recording:"合成曲目" AND artist:"合成艺人" AND ` + tc.duration
			c := queryClient(t, "recording", url.Values{"query": {expression}, "limit": {"100"}}, 200,
				`{"count":0,"offset":0,"recordings":[]}`)
			page, err := c.SearchRecordingPage(t.Context(), RecordingSearch{Title: "合成曲目", Artist: "合成艺人", LengthMS: &tc.length})
			if err != nil || !page.Complete || len(page.Items) != 0 {
				t.Fatalf("录音页 %+v，错误 %v", page, err)
			}
		})
	}
}

func TestInvalidIdentifiers(t *testing.T) {
	c := New(localOptions(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("非法输入产生出站 %s", r.URL) }))
	ctx := t.Context()
	for _, id := range []string{"", "abcde012-3456-3789-8abc-def01234567Z", strings.Repeat("1", 36)} {
		_, r := c.ReleaseByID(ctx, id)
		_, a := c.ArtistByID(ctx, id)
		_, rec := c.RecordingByID(ctx, id)
		for _, err := range []error{r, a, rec} {
			if !errors.Is(err, sources.ErrInvalidQuery) {
				t.Fatalf("MBID %q：%v", id, err)
			}
		}
	}
	for _, id := range []string{"", "1SABC2300001", "USABC230000X", "USABC23000012"} {
		if _, err := c.RecordingsByISRC(ctx, id); !errors.Is(err, sources.ErrInvalidQuery) {
			t.Fatalf("ISRC %q：%v", id, err)
		}
	}
}

func TestDiscTOC(t *testing.T) {
	const id = "bDCCdX8vZbnGiGD4tcN8aGNdkZc-"
	toc := sources.DiscTOC{Leadout: 267125, Offsets: []int{150, 22717, 41837, 58273, 72053, 91327, 104601, 115341, 132131, 143885, 159823, 174551}}
	if got, err := DiscID(toc); err != nil || got != id {
		t.Fatalf("disc ID=%q %v，期望 %s", got, err, id)
	}
	for _, invalid := range []sources.DiscTOC{{}, {Offsets: make([]int, 100), Leadout: 200}, {Offsets: []int{-1}, Leadout: 200}, {Offsets: []int{150, 150}, Leadout: 200}, {Offsets: []int{151, 150}, Leadout: 200}, {Offsets: []int{150}, Leadout: 150}} {
		if _, err := DiscID(invalid); !errors.Is(err, sources.ErrInvalidQuery) {
			t.Fatalf("非法 TOC %+v：%v", invalid, err)
		}
	}
	for _, tc := range []struct {
		name, body    string
		status, count int
		exact         bool
	}{
		{"exact", `{"id":"` + id + `","sectors":267125,"offset-count":12,"releases":[` + releaseJSON + `]}`, 200, 1, true},
		{"fuzzy", `{"release-count":1,"release-offset":0,"releases":[{"id":"rel"}]}`, 200, 1, false},
		{"missing", `{"error":"not found"}`, 404, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queryClient(t, "discid/"+id, url.Values{"inc": {"recordings artist-credits labels release-groups"}, "cdstubs": {"no"}, "toc": {"1 12 267125 150 22717 41837 58273 72053 91327 104601 115341 132131 143885 159823 174551"}}, tc.status, tc.body)
			got, err := c.ReleasesByDisc(t.Context(), toc)
			if err != nil || got.Exact != tc.exact || len(got.Releases) != tc.count || (tc.count == 1 && (got.Releases[0].ID != "rel" || got.Releases[0].Complete != tc.exact)) {
				t.Fatalf("光盘结果=%+v %v", got, err)
			}
		})
	}
}

func Test整理搜索保留完整性和原始曲数(t *testing.T) {
	for _, tc := range []struct {
		name, meta, items string
		complete          bool
		returned          int
	}{
		{"完整第一页", `"count":1,"offset":0`, `{"id":"` + fixtureMBID + `","track-count":5,"media":[{"track-count":3},{"track-count":2}]}`, true, 1},
		{"总数大于返回条数", `"count":101,"offset":0`, `{"id":"` + fixtureMBID + `"}`, false, 1},
		{"缺失总数", `"offset":0`, `{"id":"` + fixtureMBID + `"}`, false, 1},
		{"并非第一页", `"count":1,"offset":1`, `{"id":"` + fixtureMBID + `"}`, false, 1},
		{"重复编号不能凑齐总数", `"count":2,"offset":0`, `{"id":"` + fixtureMBID + `"},{"id":"` + fixtureMBID + `"}`, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expr := `(barcode:123456789012 OR barcode:0123456789012) OR (catno:"CAT\-7" AND label:"合成厂牌") OR (release:"合成专辑" AND arid:` + fixtureMBID + ` AND tracks:5)`
			c := queryClient(t, "release", url.Values{"query": {expr}, "limit": {"100"}}, 200, `{`+tc.meta+`,"releases":[`+tc.items+`]}`)
			page, err := c.SearchReleasePage(t.Context(), ReleaseSearch{Title: "合成专辑", ArtistID: fixtureMBID, TrackCount: 5, Barcodes: []string{"123456789012"}, CatalogNumber: "CAT-7", Label: "合成厂牌"})
			if err != nil || page.Complete != tc.complete || page.Returned != tc.returned || page.Limit != 100 {
				t.Fatalf("整理发行搜索页 %+v，错误 %v", page, err)
			}
			if tc.complete {
				counts := page.Counts[fixtureMBID]
				if page.Count == nil || *page.Count != 1 || page.Offset == nil || *page.Offset != 0 ||
					counts.Total == nil || *counts.Total != 5 || len(counts.Media) != 2 || *counts.Media[0] != 3 || *counts.Media[1] != 2 ||
					page.Items[0].Media[0].Position != 1 || page.Items[0].Media[1].Position != 2 {
					t.Fatalf("发行分页与曲数投影 %+v", page)
				}
			}
		})
	}
}

func Test整理ISRC合并搜索(t *testing.T) {
	c := queryClient(t, "recording", url.Values{"query": {"isrc:USABC2300001 OR isrc:USABC2300002"}, "limit": {"100"}}, 200,
		`{"count":1,"offset":0,"recordings":[`+strings.Replace(recordingJSON, `"id":"rec"`, `"id":"`+fixtureMBID+`"`, 1)+`]}`)
	page, err := c.SearchRecordingPage(t.Context(), RecordingSearch{ISRCs: []string{" us-abc-23-00002 ", "USABC2300001", "USABC2300002"}})
	if err != nil || !page.Complete || page.Returned != 1 || page.ReleaseCounts[fixtureMBID] != 1 ||
		len(page.Items) != 1 || !slices.Equal(page.Items[0].ISRCs, []string{"USABC2300001"}) {
		t.Fatalf("合并 ISRC 的录音页 %+v，错误 %v", page, err)
	}
}
