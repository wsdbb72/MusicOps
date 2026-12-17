package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

const savedFixture = `{"id":"` + fixtureMBID + `","title":"合成版本","label-info":[{"catalog-number":"E-1","label":{"name":"合成厂牌"}}],"media":[{"position":1,"track-count":1,"format":"CD","tracks":[{"position":1,"title":"样本曲"}]}]}`

func TestLookupReleaseCacheCoversFields(t *testing.T) {
	var hits atomic.Int32
	opts := localOptions(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 && r.URL.Query().Get("inc") != "labels media recordings" {
			t.Errorf("未按稳定顺序请求字段：%s", r.URL)
		}
		fmt.Fprint(w, savedFixture)
	})
	opts.DataDirectory = t.TempDir()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	now := start
	opts.Now = func() time.Time { return now }
	get := func(fields ...string) (Entity, *time.Time) {
		t.Helper()
		// 重新构造客户端，验证命中不依赖进程内状态。
		entity, at, err := New(opts).LookupRelease(t.Context(), fixtureMBID, fields, nil)
		if err != nil {
			t.Fatal(err)
		}
		return entity, at
	}
	if _, at := get("media", "recordings", "labels"); at != nil {
		t.Fatalf("首次联网被标为缓存：%v", at)
	}
	now = start.Add(24 * time.Hour)
	for _, fields := range [][]string{{"labels"}, {"recordings"}, {"media", "labels"}, {"labels", "recordings", "media"}} {
		got, at := get(fields...)
		if at == nil || !at.Equal(start) || got.ID != fixtureMBID || hits.Load() != 1 {
			t.Fatalf("字段 %v 未复用资料：日期 %v，出站 %d", fields, at, hits.Load())
		}
		switch strings.Join(fields, ",") {
		case "labels":
			if len(got.LabelInfo) != 1 || got.Media != nil {
				t.Fatal("只读厂牌时输出应省略曲表")
			}
		case "recordings":
			if len(got.Media[0].Tracks) != 1 || got.LabelInfo != nil {
				t.Fatal("只读曲表时输出应省略厂牌")
			}
		case "media,labels":
			if got.Media[0].Tracks != nil || got.Media[0].TrackCount != 1 || len(got.LabelInfo) != 1 {
				t.Fatal("介质摘要应保留曲数并省略逐曲资料")
			}
		}
	}
	now = start.Add(30 * 24 * time.Hour)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		New(opts).StartCacheCleanup(ctx)
		synctest.Wait()
		files, err := filepath.Glob(filepath.Join(opts.DataDirectory, "sources", "cache", "musicbrainz", "*", "*", "*.json"))
		if err != nil || len(files) != 0 {
			t.Fatalf("已过期的版次响应没有清理：%v %v", files, err)
		}
	})
	if _, at := get("labels"); at != nil || hits.Load() != 2 {
		t.Fatalf("过期资料没有回源：%v / %d", at, hits.Load())
	}
}

func TestLookupReleaseIncompleteAndWrongEntity(t *testing.T) {
	var hits atomic.Int32
	opts := localOptions(t, func(w http.ResponseWriter, _ *http.Request) {
		switch hits.Add(1) {
		case 1:
			fmt.Fprint(w, `{"id":"other"}`)
		case 2:
			fmt.Fprintf(w, `{"id":%q,"media":[{"track-count":5,"tracks":[]}]}`, fixtureMBID)
		default:
			fmt.Fprint(w, savedFixture)
		}
	})
	opts.DataDirectory = t.TempDir()
	c := New(opts)
	get := func() (Entity, *time.Time, error) {
		return c.LookupRelease(t.Context(), fixtureMBID, []string{"labels", "recordings"}, nil)
	}
	if _, _, err := get(); !errors.Is(err, sources.ErrUnavailable) {
		t.Fatalf("来源错发版本应报错：%v", err)
	}
	if _, _, err := get(); !errors.Is(err, sources.ErrIncompleteList) || hits.Load() != 2 {
		t.Fatalf("联网取得的残缺曲表应明确报错：%v / %d", err, hits.Load())
	}
	got, at, err := get()
	if err != nil || at != nil || len(got.LabelInfo) != 1 || hits.Load() != 3 {
		t.Fatalf("残缺曲表进入缓存：%v / %v / %d", at, err, hits.Load())
	}
	files, err := filepath.Glob(filepath.Join(opts.DataDirectory, "sources", "cache", "musicbrainz", "*", "*", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("字段缓存文件 %v %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var cached map[string]any
	if err := json.Unmarshal(data, &cached); err != nil {
		t.Fatal(err)
	}
	cached["body"] = fmt.Sprintf(`{"id":%q,"media":[{"track-count":5,"tracks":[]}]}`, fixtureMBID)
	data, err = json.Marshal(cached)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], data, 0600); err != nil {
		t.Fatal(err)
	}
	got, at, err = get()
	if err != nil || at != nil || len(got.LabelInfo) != 1 || hits.Load() != 4 {
		t.Fatalf("同字段残缺旧响应应回源：%v / %v / %d", at, err, hits.Load())
	}
}

func TestLookupReleaseLegacyAndNegativeCache(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			opts := localOptions(t, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
				fmt.Fprint(w, savedFixture)
			})
			opts.DataDirectory = t.TempDir()
			original := time.Now().UTC().Truncate(time.Second)
			opts.Now = func() time.Time { return original }
			c := New(opts)
			fields := []string{"recordings", "labels"}
			_, err := c.Lookup(t.Context(), "release", fixtureMBID, fields)
			wantErr := error(nil)
			if status == 404 {
				wantErr = sources.ErrNotFound
			}
			if !errors.Is(err, wantErr) {
				t.Fatal(err)
			}
			_, at, err := c.LookupRelease(t.Context(), fixtureMBID, fields, nil)
			if !errors.Is(err, wantErr) || hits.Load() != 1 || status == 200 && (at == nil || !at.Equal(original)) {
				t.Fatalf("未沿用旧请求的缓存：%v %v %d", at, err, hits.Load())
			}
		})
	}
}

func TestLookupReleaseUsesLatestUsableResponse(t *testing.T) {
	var calls atomic.Int32
	opts := localOptions(t, func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 4 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body := strings.Replace(savedFixture, "合成版本", fmt.Sprintf("合成版本 %d", n), 1)
		fmt.Fprint(w, body)
	})
	opts.DataDirectory = t.TempDir()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	now := start
	opts.Now = func() time.Time { return now }
	c := New(opts)
	ctx := t.Context()
	fields := []string{"labels"}
	check := func(snapshots ReleaseSnapshotReader, wantTitle string, wantTime time.Time, wantCalls int32) {
		t.Helper()
		got, at, err := c.LookupRelease(ctx, fixtureMBID, fields, snapshots)
		if err != nil || got.Title != wantTitle || at == nil || !at.Equal(wantTime) || calls.Load() != wantCalls {
			t.Fatalf("期望 %q %v，实际 %q %v %v，出站次数 %d", wantTitle, wantTime, got.Title, at, err, calls.Load())
		}
	}
	// 相同的版号分别按两组字段查得资料，较旧的文件名恰好排在前面。
	for _, include := range [][]string{{"labels", "media"}, {"recordings", "labels"}} {
		if _, at, err := c.LookupRelease(ctx, fixtureMBID, include, nil); err != nil || at != nil {
			t.Fatal(at, err)
		}
		now = now.Add(time.Hour)
	}
	check(nil, "合成版本 2", start.Add(time.Hour), 2)

	// 升级前的普通 URL 缓存也按原始日期与新缓存比较。
	if _, err := c.Lookup(ctx, "release", fixtureMBID, fields); err != nil {
		t.Fatal(err)
	}
	check(nil, "合成版本 3", now, 3)
	now = now.Add(time.Hour)
	snapshotAt := now
	snapshot := func(_ context.Context, id string, since time.Time, use func(string, []byte, time.Time) bool) error {
		if snapshotAt.After(since) {
			use("/ws/2/release/"+id+"?inc=labels", []byte(savedFixture), snapshotAt)
		}
		return nil
	}
	check(snapshot, "合成版本", snapshotAt, 3)

	// 新返回的 404 适用于整个版号，过期后仍可使用日期较早但有效的完整资料。
	now = now.Add(time.Hour)
	if _, _, err := c.LookupRelease(ctx, fixtureMBID, []string{"discids"}, nil); !errors.Is(err, sources.ErrNotFound) {
		t.Fatal(err)
	}
	if _, _, err := c.LookupRelease(ctx, fixtureMBID, fields, snapshot); !errors.Is(err, sources.ErrNotFound) || calls.Load() != 4 {
		t.Fatalf("期望使用最近取得的 404，实际 %v，出站次数 %d", err, calls.Load())
	}
	now = now.Add(time.Hour)
	snapshotAt = now
	check(snapshot, "合成版本", snapshotAt, 4)
	now = now.Add(23 * time.Hour)
	check(nil, "合成版本 3", start.Add(2*time.Hour), 4)
}

func TestLookupReleaseSavedSnapshotCoverage(t *testing.T) {
	var hits atomic.Int32
	opts := localOptions(t, func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, savedFixture) })
	now := time.Now().UTC()
	opts.Now = func() time.Time { return now }
	snapshot := func(_ context.Context, id string, since time.Time, use func(string, []byte, time.Time) bool) error {
		t.Helper()
		if id != fixtureMBID || !since.Equal(now.Add(-30*24*time.Hour)) {
			t.Fatalf("数据库查询未限定版本和日期 %s %v", id, since)
		}
		address := fmt.Sprintf("/ws/2/release/%s?inc=%s", id, url.QueryEscape(ReleaseIncludes))
		if use(address, []byte(savedFixture), since) || use(address, []byte(strings.Replace(savedFixture, id, "other", 1)), now) ||
			use(address, []byte(fmt.Sprintf(`{"id":%q}`, id)), now) || use("/ws/2/release/"+id+"?inc=recordings", []byte(savedFixture), now) {
			t.Fatal("错误地采用了过期、错版或缺少厂牌的快照")
		}
		if !use(address, []byte(savedFixture), now.Add(-time.Hour)) {
			return os.ErrNotExist
		}
		return nil
	}
	got, at, err := New(opts).LookupRelease(t.Context(), fixtureMBID, []string{"labels"}, snapshot)
	if err != nil || at == nil || !at.Equal(now.Add(-time.Hour)) || len(got.LabelInfo) != 1 || got.Media != nil || hits.Load() != 0 {
		t.Fatalf("复用快照错误：%v %v %d", at, err, hits.Load())
	}
}
