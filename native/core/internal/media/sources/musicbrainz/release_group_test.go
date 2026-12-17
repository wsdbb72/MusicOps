package musicbrainz

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

func TestReleaseGroupSearch341(t *testing.T) {
	for _, tc := range []struct {
		name, expression, id, offset string
		query                        ReleaseGroupSearch
		wantErr                      error
	}{
		{"标题_艺人_署名", `releasegroup:"潮线" AND artist:"纸屿"`, fixtureMBID, "0",
			ReleaseGroupSearch{Title: "潮线", Artist: "纸屿"}, nil},
		{"转义_偏移_艺人编号优先", `releasegroup:"潮线\:\/\+\"\\" AND arid:` + fixtureMBID, fixtureMBID, "100",
			ReleaseGroupSearch{Title: `潮线:/+"\`, Artist: "忽略的名字", ArtistID: fixtureMBID, Offset: 100}, nil},
		{"艺人特殊字符", `releasegroup:"潮线" AND artist:"纸屿\(甲\)\?"`, fixtureMBID, "0",
			ReleaseGroupSearch{Title: "潮线", Artist: "纸屿(甲)?"}, nil},
		{"无效发行组编号", `releasegroup:"潮线" AND artist:"纸屿"`, "invalid-group", "0",
			ReleaseGroupSearch{Title: "潮线", Artist: "纸屿"}, sources.ErrIncompleteList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offset, _ := strconv.Atoi(tc.offset)
			params := url.Values{"query": {tc.expression}, "limit": {"100"}}
			if offset != 0 {
				params.Set("offset", tc.offset)
			}
			body := fmt.Sprintf(`{"count":%d,"offset":%d,"release-groups":[{"id":%q,"title":"潮线","artist-credit":%s},{"id":"30000000-0000-4000-8000-000000000001","title":"潮线二","artist-credit":%s}]}`,
				offset+2, offset, tc.id, creditJSON, creditJSON)
			page, err := queryClient(t, "release-group", params, http.StatusOK, body).SearchReleaseGroupPage(t.Context(), tc.query)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("发行组页错误 = %v，期望 %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			wantCredits := []sources.Credit{{ArtistID: "art", Name: "署名", JoinPhrase: " & "}}
			if page.Offset == nil || *page.Offset != offset || page.Count == nil || *page.Count != offset+2 || len(page.Items) != 2 ||
				page.Items[0].ID != tc.id || page.Items[0].Title != "潮线" || !slices.Equal(page.Items[0].Artists, wantCredits) ||
				page.Items[1].ID != "30000000-0000-4000-8000-000000000001" || page.Items[1].Title != "潮线二" || !slices.Equal(page.Items[1].Artists, wantCredits) {
				t.Fatalf("设计 3.4.1 的发行组页及署名 = %+v", page)
			}
		})
	}
}

func TestReleaseGroupBrowse341(t *testing.T) {
	for _, defect := range []string{"完整", "缺总数", "缺偏移", "偏移错位", "总数变化", "页内重复", "跨页重复"} {
		t.Run(defect, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			record := func(request string) {
				mu.Lock()
				requests = append(requests, request)
				mu.Unlock()
			}
			edition := func(n int) map[string]any {
				return map[string]any{
					"id":    fmt.Sprintf("30000000-0000-4000-8000-%012d", n),
					"media": []map[string]int{{"position": 1, "track-count": 12}},
				}
			}
			opts := localOptions(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path == "/ws/2/release-group/"+fixtureMBID {
					record("lookup")
					rows := make([]map[string]any, 26)
					for i := range rows {
						rows[i] = edition(i + 1)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": fixtureMBID, "releases": rows})
					return
				}
				offset, err := strconv.Atoi(q.Get("offset"))
				if err != nil || r.URL.Path != "/ws/2/release" || q.Get("release-group") != fixtureMBID ||
					q.Get("limit") != "100" || q.Get("inc") != "media" || q.Get("fmt") != "json" {
					t.Errorf("设计 3.4.1 按组浏览请求 = %s", r.URL)
				}
				record(q.Get("offset"))
				rows := make([]map[string]any, min(100, 101-offset))
				for i := range rows {
					rows[i] = edition(offset + i + 1)
				}
				page := map[string]any{"release-count": 101, "release-offset": offset, "releases": rows}
				switch {
				case defect == "缺总数":
					delete(page, "release-count")
				case defect == "缺偏移":
					delete(page, "release-offset")
				case defect == "偏移错位":
					page["release-offset"] = offset + 1
				case defect == "总数变化" && offset == 100:
					page["release-count"] = 102
				case defect == "页内重复" && offset == 0:
					rows[1] = rows[0]
				case defect == "跨页重复" && offset == 100:
					rows[0] = edition(1)
				}
				_ = json.NewEncoder(w).Encode(page)
			})
			group, err := New(opts).ReleaseGroupDetails(t.Context(), fixtureMBID, true)
			mu.Lock()
			got := slices.Clone(requests)
			mu.Unlock()
			want := []string{"lookup", "0", "100"}
			switch defect {
			case "缺总数", "缺偏移", "偏移错位":
				want = want[:2]
			}
			if !slices.Equal(got, want) {
				t.Errorf("26 条关联版本应改走按组浏览，请求 = %v，期望 %v", got, want)
			}
			if defect != "完整" {
				if !errors.Is(err, sources.ErrIncompleteList) {
					t.Fatalf("不完整的版本清单返回 %v，期望 ErrIncompleteList", err)
				}
				return
			}
			if err != nil || len(group.Releases) != 101 || group.Releases[100].ID != edition(101)["id"] ||
				len(group.Releases[100].Media) != 1 || group.Releases[100].Media[0].TrackCount != 12 {
				t.Fatalf("两页应完整保留 101 个版本及曲数，得到 %d 条，错误 %v", len(group.Releases), err)
			}
		})
	}
}
