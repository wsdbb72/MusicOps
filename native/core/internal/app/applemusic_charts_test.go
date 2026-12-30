package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func chartTestRequest(t *testing.T, handler http.HandlerFunc, method, target string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	var decoded map[string]any
	if recorder.Body.Len() > 0 {
		_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	}
	return recorder, decoded
}

func chartTestUseServer(t *testing.T, server *httptest.Server) {
	t.Helper()
	previous := appleMusicChartBaseURL
	appleMusicChartBaseURL = server.URL
	t.Cleanup(func() { appleMusicChartBaseURL = previous })
}

func TestAppleMusicChartFetchParsesUSAndJPPayloads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/us/music/most-played/5/albums.json":
			_, _ = io.WriteString(w, `{"feed":{"results":[
				{"id":"111","name":"US Album One","artistName":"Artist One","url":"https://music.apple.com/us/album/us-album-one/111?uo=4"},
				{"id":"https://music.apple.com/us/album/us-album-two/222","name":"US Album Two","artistName":"Artist Two"},
				{"name":"Missing ID","artistName":"Ghost"},
				{"id":"333","artistName":"Missing Name"},
				{"id":"111","name":"Duplicate Album","artistName":"Duplicate Artist"}
			]}}`)
		case "/api/v2/jp/music/most-played/7/albums.json":
			_, _ = io.WriteString(w, `{"feed":{"results":[
				{"id":"https://music.apple.com/jp/album/jp-slug/444?uo=4","name":"JP アルバム","artistName":"JP アーティスト"},
				{"id":"555","name":"JP Album Two","artistName":"JP Artist Two"}
			]}}`)
		case "/api/v2/us/music/most-played/200/albums.json":
			_, _ = io.WriteString(w, `{"feed":{"results":[{"id":"999","name":"Clamped","artistName":"Clamp Artist"}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	chartTestUseServer(t, server)

	us, err := fetchAppleMusicTopAlbums(context.Background(), "US", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 2 {
		t.Fatalf("us albums=%+v", us)
	}
	if us[0].ID != "111" || us[0].Name != "US Album One" || us[0].Artist != "Artist One" {
		t.Fatalf("us[0]=%+v", us[0])
	}
	if us[1].ID != "222" || us[1].Name != "US Album Two" || us[1].Artist != "Artist Two" {
		t.Fatalf("us[1]=%+v", us[1])
	}

	jp, err := fetchAppleMusicTopAlbums(context.Background(), "jp", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(jp) != 2 || jp[0].ID != "444" || jp[0].Name != "JP アルバム" || jp[0].Artist != "JP アーティスト" || jp[1].ID != "555" {
		t.Fatalf("jp=%+v", jp)
	}

	clamped, err := fetchAppleMusicTopAlbums(context.Background(), "us", 500)
	if err != nil || len(clamped) != 1 || clamped[0].ID != "999" {
		t.Fatalf("clamped=%+v err=%v", clamped, err)
	}
}

func TestAppleMusicChartFetchToleratesMalformedPayloads(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr bool
		wantLen int
	}{
		{name: "not json", body: `<html>error</html>`, wantErr: true},
		{name: "missing feed", body: `{"ok":true}`, wantErr: true},
		{name: "empty results", body: `{"feed":{"results":[]}}`, wantErr: true},
		{name: "unparseable entries", body: `{"feed":{"results":[{"id":"1"},{"name":"No ID"}]}}`, wantErr: true},
		{name: "http failure", status: http.StatusBadGateway, body: `{}`, wantErr: true},
		{name: "mixed valid and invalid", body: `{"feed":{"results":[{"id":{"label":"https://music.apple.com/us/album/x/777?uo=4"},"im:name":{"label":"Legacy Album"},"im:artist":{"label":"Legacy Artist"}},{"id":"778"}]}}`, wantLen: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			previous := appleMusicChartBaseURL
			appleMusicChartBaseURL = server.URL
			defer func() { appleMusicChartBaseURL = previous }()
			albums, err := fetchAppleMusicTopAlbums(context.Background(), "us", 10)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", albums)
				}
				return
			}
			if err != nil || len(albums) != tc.wantLen {
				t.Fatalf("albums=%+v err=%v", albums, err)
			}
			if albums[0].ID != "777" || albums[0].Name != "Legacy Album" || albums[0].Artist != "Legacy Artist" {
				t.Fatalf("legacy entry not parsed: %+v", albums[0])
			}
		})
	}
}

func TestAppleMusicChartValidationAndSchedule(t *testing.T) {
	if got, err := normalizeAppleMusicChartStorefront(" US "); err != nil || got != "us" {
		t.Fatalf("storefront=%q err=%v", got, err)
	}
	for _, invalid := range []string{"", "usa", "u1", "中"} {
		if _, err := normalizeAppleMusicChartStorefront(invalid); err == nil {
			t.Fatalf("storefront %q should be rejected", invalid)
		}
	}
	if got, err := normalizeAppleMusicChartPeriod("Weekly"); err != nil || got != "weekly" {
		t.Fatalf("period=%q err=%v", got, err)
	}
	if got, err := normalizeAppleMusicChartPeriod("monthly"); err != nil || got != "monthly" {
		t.Fatalf("period=%q err=%v", got, err)
	}
	if got, err := normalizeAppleMusicChartPeriod("Daily"); err != nil || got != "daily" {
		t.Fatalf("period=%q err=%v", got, err)
	}
	for _, invalid := range []string{"", "yearly"} {
		if _, err := normalizeAppleMusicChartPeriod(invalid); err == nil {
			t.Fatalf("period %q should be rejected", invalid)
		}
	}

	now := time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)
	if got := appleMusicChartNextCheck(now, appleMusicChartPeriodDaily); !got.Equal(time.Date(2026, 12, 22, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("daily next=%s", got)
	}
	if got := appleMusicChartNextCheck(now, appleMusicChartPeriodWeekly); !got.Equal(time.Date(2026, 12, 28, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("weekly next=%s", got)
	}
	if got := appleMusicChartNextCheck(now, appleMusicChartPeriodMonthly); !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("monthly next=%s", got)
	}
	if appleMusicChartIntervalHours(appleMusicChartPeriodDaily) != 24 || appleMusicChartIntervalHours(appleMusicChartPeriodWeekly) != 168 || appleMusicChartIntervalHours(appleMusicChartPeriodMonthly) != 720 {
		t.Fatal("interval hours mismatch")
	}
}

func TestAppleMusicChartSubscriptionSaveDedupesAndLists(t *testing.T) {
	application := newApp(t)

	if rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "usa", "period": "weekly", "enabled": true,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid storefront status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "yearly", "enabled": true,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid period status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec, saved := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "US", "period": "Weekly", "enabled": true,
	})
	if rec.Code != http.StatusOK || saved["ok"] != true || saved["playlist_id"] != "applemusic-charts-us-weekly" || saved["period"] != "weekly" || saved["enabled"] != true {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 同一地区与周期重复保存必须更新原行而不是新增重复行。
	rec, _ = chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "weekly", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat save status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec, _ = chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "jp", "period": "weekly", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("jp save status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec, _ = chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "monthly", "enabled": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("monthly save status=%d body=%s", rec.Code, rec.Body.String())
	}

	rows, err := application.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows=%+v", rows)
	}
	byID := map[string]playlistSubscription{}
	for _, row := range rows {
		byID[row.PlaylistID] = row
	}
	weeklyUS, ok := byID["applemusic-charts-us-weekly"]
	if !ok || weeklyUS.Platform != appleMusicChartsPlatform || weeklyUS.Storefront != "us" || weeklyUS.ChartPeriod != "weekly" || !subscriptionEnabled(weeklyUS) {
		t.Fatalf("weekly us row=%+v", weeklyUS)
	}
	monthlyUS, ok := byID["applemusic-charts-us-monthly"]
	if !ok || subscriptionEnabled(monthlyUS) || monthlyUS.Paused != true || monthlyUS.IntervalHours != 720 {
		t.Fatalf("monthly us row=%+v", monthlyUS)
	}

	// 暂停/恢复接口与排行榜的 Enabled 标记保持同步。
	if rec, _ := chartTestRequest(t, application.pauseSubscription, http.MethodPost, "/v1/subscriptions/pause", map[string]any{
		"playlist_id": "applemusic-charts-us-weekly", "paused": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("pause status=%d body=%s", rec.Code, rec.Body.String())
	}
	rows, err = application.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.PlaylistID == "applemusic-charts-us-weekly" && (subscriptionEnabled(row) || row.Enabled == nil || *row.Enabled) {
			t.Fatalf("pause did not sync enabled: %+v", row)
		}
	}
	if rec, _ := chartTestRequest(t, application.pauseSubscription, http.MethodPost, "/v1/subscriptions/pause", map[string]any{
		"playlist_id": "applemusic-charts-us-weekly", "paused": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("resume status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 手动运行已暂停的订阅会被拒绝，但仍可通过保存重新启用。
	if rec, _ := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"storefront": "us", "period": "monthly",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("disabled run status=%d body=%s", rec.Code, rec.Body.String())
	}

	listRec, listed := chartTestRequest(t, application.listAppleMusicChartsSubscriptions, http.MethodGet, "/v1/subscriptions/applemusic-charts", nil)
	if listRec.Code != http.StatusOK || listed["ok"] != true || listed["count"] != float64(3) {
		t.Fatalf("list status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	subs, _ := listed["subscriptions"].([]any)
	if len(subs) != 3 {
		t.Fatalf("listed=%+v", listed)
	}
}

func TestAppleMusicChartRunNowQueuesOnceAndSkipsPresentAndSeen(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/us/music/most-played/100/albums.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"feed":{"results":[
			{"id":"101","name":"Fresh Album","artistName":"Fresh Artist"},
			{"id":"102","name":"Present Album","artistName":"Present Artist"},
			{"id":"103","name":"Second Fresh","artistName":"Second Artist"}
		]}}`)
	}))
	defer server.Close()
	chartTestUseServer(t, server)

	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	library := t.TempDir()
	indexPlaylistTestFile(t, application, library,
		"Present Artist/Present Album/01 Track.flac", "Present Artist", "Present Album", "Track")
	application.invalidatePlaylistLibraryCache()
	libraryIndex := application.playlistLibrary()
	if !libraryIndex.hasAlbum("Present Artist", "Present Album") {
		t.Fatal("test library index did not report the present album")
	}

	rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "weekly", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec, first := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"storefront": "us", "period": "weekly",
	})
	if rec.Code != http.StatusOK || first["ok"] != true || first["queued"] != float64(2) || first["album_count"] != float64(3) || first["present"] != float64(1) || first["downloaded"] != false {
		t.Fatalf("first run status=%d body=%s", rec.Code, rec.Body.String())
	}
	jobIDs, _ := first["job_ids"].([]any)
	if len(jobIDs) != 2 {
		t.Fatalf("job_ids=%+v", first["job_ids"])
	}
	for _, raw := range jobIDs {
		jobID, _ := raw.(string)
		job, err := application.flows.Job(jobID)
		if err != nil || job == nil {
			t.Fatalf("queued job %q not found: job=%+v err=%v", jobID, job, err)
		}
		if _, err := os.Stat(filepath.Join(application.workPath("incoming"), playlistFileName(jobID))); err != nil {
			t.Fatalf("incoming playlist for %q missing: %v", jobID, err)
		}
	}

	rows, err := application.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%+v", rows)
	}
	row := rows[0]
	if strings.Join(row.Seen, ",") != "101,103" {
		t.Fatalf("seen=%v", row.Seen)
	}
	if row.LastChecked == "" {
		t.Fatal("last_checked not recorded")
	}
	next, err := time.Parse(time.RFC3339, row.NextCheck)
	if err != nil || !next.After(time.Now().Add(6*24*time.Hour)) {
		t.Fatalf("weekly next_check=%q err=%v", row.NextCheck, err)
	}

	// 第二次立即运行：已见/已入库/已排队专辑都应跳过，不再创建任务。
	rec, second := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"playlist_id": "applemusic-charts-us-weekly",
	})
	if rec.Code != http.StatusOK || second["ok"] != true || second["queued"] != float64(0) || second["present"] != float64(1) || second["downloaded"] != false {
		t.Fatalf("second run status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ids, _ := second["job_ids"].([]any); len(ids) != 0 {
		t.Fatalf("second run created jobs: %+v", ids)
	}
	rows, err = application.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rows[0].Seen, ",") != "101,103" {
		t.Fatalf("seen after second run=%v", rows[0].Seen)
	}
}

func TestAppleMusicChartDueRowRecoversAfterRestart(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/jp/music/most-played/100/albums.json" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_, _ = io.WriteString(w, `{"feed":{"results":[{"id":"901","name":"Restart Album","artistName":"Restart Artist"}]}}`)
	}))
	defer server.Close()
	chartTestUseServer(t, server)

	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	backupDir := filepath.Join(root, "backups")
	open := func() *App {
		application, err := Open(stateDir, backupDir, "test-password-16b")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(application.Backup, 0o700); err != nil {
			t.Fatal(err)
		}
		application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
		return application
	}

	first := open()
	rec, _ := chartTestRequest(t, first.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "jp", "period": "monthly", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}
	id := "applemusic-charts-jp-monthly"
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if _, err := first.updateSubscription(id, func(row *playlistSubscription) {
		row.NextCheck = past
		row.LastResult = "等待重启后到期检查"
	}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// 重新打开同一状态目录，验证到期判断和已见 ID 都只依赖磁盘持久化状态。
	second := open()
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("close reopened app: %v", err)
		}
	}()
	rows, err := second.loadSubscriptions()
	if err != nil || len(rows) != 1 || rows[0].Storefront != "jp" || rows[0].ChartPeriod != "monthly" || rows[0].NextCheck != past || !subscriptionEnabled(rows[0]) {
		t.Fatalf("persisted rows=%+v err=%v", rows, err)
	}
	second.runDueSubscriptions()
	if calls.Load() != 1 {
		t.Fatalf("chart fetch calls=%d want=1", calls.Load())
	}
	rows, err = second.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%+v", rows)
	}
	row := rows[0]
	if strings.Join(row.Seen, ",") != "901" || row.LastChecked == "" || !strings.Contains(row.LastResult, "已排队 1 张") {
		t.Fatalf("row after due run=%+v", row)
	}
	next, err := time.Parse(time.RFC3339, row.NextCheck)
	if err != nil {
		t.Fatal(err)
	}
	if next.Day() != 1 || next.Hour() != 0 || next.Minute() != 0 || next.Second() != 0 || !next.After(time.Now().UTC()) {
		t.Fatalf("monthly next_check=%s", next)
	}
	if row.LastResult != fmt.Sprintf(
		"Apple Music 排行榜（JP/monthly）共 1 张：已排队 1 张，已入库 0 张，跳过 0 张；尚未下载",
	) {
		t.Fatalf("last_result=%q", row.LastResult)
	}

	// 现在 NextCheck 已推进到未来，再次调度不会重复抓取或重复入队。
	second.runDueSubscriptions()
	if calls.Load() != 1 {
		t.Fatalf("second due scan fetched chart again: calls=%d", calls.Load())
	}
}

func TestAppleMusicChartUsesNewDomainAndAllowsOfficialRedirect(t *testing.T) {
	if appleMusicChartAlbumsDefaultBase != "https://rss.marketingtools.apple.com" {
		t.Fatalf("albums default base=%q", appleMusicChartAlbumsDefaultBase)
	}
	if appleMusicChartSongsDefaultBase != "https://rss.marketingtools.apple.com" {
		t.Fatalf("songs default base=%q", appleMusicChartSongsDefaultBase)
	}
	request, err := http.NewRequest(http.MethodGet, "https://rss.marketingtools.apple.com/api/v2/us/music/most-played/100/albums.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := url.Parse("https://rss.applemarketingtools.com/api/v2/us/music/most-played/100/albums.json")
	if err != nil {
		t.Fatal(err)
	}
	via := []*http.Request{{URL: origin}}
	if err := appleMusicChartRedirectCheck(request, via); err != nil {
		t.Fatalf("official redirect rejected: %v", err)
	}
	for _, target := range []string{
		"http://rss.marketingtools.apple.com/api/v2/us/music/most-played/100/albums.json",
		"https://evil.example.com/api/v2/us/music/most-played/100/albums.json",
		"https://rss.applemarketingtools.com/api/v2/us/music/most-played/100/albums.json",
	} {
		next, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := appleMusicChartRedirectCheck(next, via); err == nil {
			t.Fatalf("unexpected redirect allowed: %s", target)
		}
	}
}

func TestAppleMusicChartTopSongsRejectsUntrustedRedirect(t *testing.T) {
	var evilHit atomic.Int32
	evilServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHit.Add(1)
		_, _ = io.WriteString(w, `{"feed":{"results":[{"id":"1","name":"Evil","artistName":"Evil"}]}}`)
	}))
	defer evilServer.Close()

	redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilServer.URL+"/steal", http.StatusFound)
	}))
	defer redirectServer.Close()

	prev := appleMusicChartsBase
	appleMusicChartsBase = redirectServer.URL
	defer func() { appleMusicChartsBase = prev }()

	if _, err := fetchAppleMusicTopSongs(context.Background(), "us", 10); err == nil {
		t.Fatal("expected fetchAppleMusicTopSongs to reject untrusted redirect")
	}
	if evilHit.Load() != 0 {
		t.Fatalf("untrusted redirect target was followed %d times", evilHit.Load())
	}
}

func TestAppleMusicChartRunAcceptsLimitAndQueuesPriorityTwo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/us/music/most-played/7/albums.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"feed":{"results":[{"id":"701","name":"Limits Album","artistName":"Limits Artist"}]}}`)
	}))
	defer server.Close()
	chartTestUseServer(t, server)

	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "daily", "enabled": true, "limit": 100,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec, _ := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"storefront": "us", "period": "daily", "chart_kind": "albums", "limit": -1,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative limit status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec, run := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"storefront": "us", "period": "daily", "chart_kind": "albums", "limit": 7,
	})
	if rec.Code != http.StatusOK || run["ok"] != true || run["limit"] != float64(7) || run["queued"] != float64(1) || run["playlist_id"] != "applemusic-charts-us-daily" {
		t.Fatalf("run status=%d body=%s", rec.Code, rec.Body.String())
	}
	ids, _ := run["job_ids"].([]any)
	if len(ids) != 1 {
		t.Fatalf("job_ids=%+v", run["job_ids"])
	}
	jobID, _ := ids[0].(string)
	job, err := application.flows.Job(jobID)
	if err != nil || job == nil {
		t.Fatalf("job %q: %+v err=%v", jobID, job, err)
	}
	if job.Priority != workflowPriorityChart {
		t.Fatalf("chart job priority=%d want %d", job.Priority, workflowPriorityChart)
	}
}
