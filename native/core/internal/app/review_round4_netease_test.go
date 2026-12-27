package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestParsePlaylistLocatorSupportsSPAFragments(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		platform string
		wantID   string
	}{
		{
			name:     "netease spa playlist with creatorId",
			raw:      "https://music.163.com/#/playlist?id=18782291922&creatorId=402361336",
			platform: "netease",
			wantID:   "18782291922",
		},
		{
			name:     "netease spa mobile playlist",
			raw:      "https://music.163.com/#/m/playlist?id=18782291922&userid=402361336",
			platform: "netease",
			wantID:   "18782291922",
		},
		{
			name:     "netease spa my music playlist",
			raw:      "https://music.163.com/#/my/m/music/playlist?id=18782291922",
			platform: "netease",
			wantID:   "18782291922",
		},
		{
			name:     "netease spa path id",
			raw:      "https://music.163.com/#/playlist/18782291922",
			platform: "netease",
			wantID:   "18782291922",
		},
		{
			name:     "netease direct path id",
			raw:      "https://music.163.com/playlist/18782291922",
			platform: "netease",
			wantID:   "18782291922",
		},
		{
			name:     "netease spa discover toplist",
			raw:      "https://music.163.com/#/discover/toplist?id=19723756",
			platform: "netease",
			wantID:   "19723756",
		},
		{
			name:     "netease normal query link",
			raw:      "https://music.163.com/playlist?id=590536461",
			platform: "netease",
			wantID:   "590536461",
		},
		{
			name:     "qqmusic fragment fallback",
			raw:      "https://y.qq.com/#/playlist/7654321",
			platform: "qqmusic",
			wantID:   "7654321",
		},
		{
			name:     "kugou fragment fallback",
			raw:      "https://www.kugou.com/#/special/single/987654",
			platform: "kugou",
			wantID:   "987654",
		},
		{
			name:     "kuwo fragment fallback",
			raw:      "https://www.kuwo.cn/#/playlist_detail/334455",
			platform: "kuwo",
			wantID:   "334455",
		},
		{
			name:     "migu fragment fallback",
			raw:      "https://music.migu.cn/#/playlist/11223344",
			platform: "migu",
			wantID:   "11223344",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found, err := parsePlaylistLocator(tc.raw, "auto")
			if err != nil || len(found) != 1 {
				t.Fatalf("parsePlaylistLocator(%q) = %+v, %v", tc.raw, found, err)
			}
			if found[0].Platform != tc.platform || found[0].PlaylistID != tc.wantID {
				t.Fatalf("got platform=%q id=%q, want platform=%q id=%q", found[0].Platform, found[0].PlaylistID, tc.platform, tc.wantID)
			}
		})
	}

	if _, err := parsePlaylistLocator("https://music.163.com/#/song?id=18782291922", "auto"); err == nil {
		t.Fatal("single-song SPA link should not be accepted as a playlist")
	}
}

func TestNeteaseSongDetailsConcurrentOrderAndPartialFailure(t *testing.T) {
	if playlistSubscriptionFetchTimeout != 3*time.Minute {
		t.Fatalf("playlistSubscriptionFetchTimeout = %v, want 3m", playlistSubscriptionFetchTimeout)
	}
	if playlistSongDetailBatch != 200 {
		t.Fatalf("playlistSongDetailBatch = %d, want 200", playlistSongDetailBatch)
	}

	const total = 450
	ids := make([]int, total)
	for i := range ids {
		ids[i] = i + 1
	}

	t.Run("concurrent batches preserve exact order", func(t *testing.T) {
		var calls atomic.Int32
		var inflight atomic.Int32
		var maxInflight atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cur := inflight.Add(1)
			for {
				prev := maxInflight.Load()
				if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inflight.Add(-1)
			calls.Add(1)

			var query []struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal([]byte(r.FormValue("c")), &query); err != nil {
				http.Error(w, "bad c", http.StatusBadRequest)
				return
			}
			// 让第一批故意比后两批慢，验证合并结果严格按批次索引保序而非按完成先后乱序。
			if len(query) > 0 && query[0].ID == 1 {
				time.Sleep(40 * time.Millisecond)
			} else {
				time.Sleep(5 * time.Millisecond)
			}
			songs := make([]map[string]any, 0, len(query))
			for _, item := range query {
				songs = append(songs, map[string]any{
					"id": item.ID, "name": fmt.Sprintf("Track-%d", item.ID),
					"ar": []map[string]any{{"name": "Artist"}}, "al": map[string]any{"name": "Album"}, "dt": 180000,
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs})
		}))
		defer server.Close()

		application := newApp(t)
		tracks, truncated, err := application.neteaseSongDetails(context.Background(), remotePlatforms["netease"], server.URL, ids, "", "")
		if err != nil {
			t.Fatalf("neteaseSongDetails err=%v", err)
		}
		if truncated {
			t.Fatalf("expected truncated=false")
		}
		if len(tracks) != total {
			t.Fatalf("got %d tracks, want %d", len(tracks), total)
		}
		if calls.Load() != 3 {
			t.Fatalf("calls=%d, want 3 (200+200+50)", calls.Load())
		}
		if maxInflight.Load() < 2 {
			t.Fatalf("expected concurrent worker execution, maxInflight=%d", maxInflight.Load())
		}
		for i, track := range tracks {
			wantID := int64(i + 1)
			wantTitle := fmt.Sprintf("Track-%d", i+1)
			if track.NeteaseSongID != wantID || track.Title != wantTitle {
				t.Fatalf("track[%d] = (%d, %q), want (%d, %q)", i, track.NeteaseSongID, track.Title, wantID, wantTitle)
			}
		}
	})

	t.Run("single batch failure preserves succeeded batches and marks truncated", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var query []struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal([]byte(r.FormValue("c")), &query); err != nil {
				http.Error(w, "bad c", http.StatusBadRequest)
				return
			}
			if len(query) > 0 && query[0].ID == 201 {
				// 使用 400 触发非重试失败，快速验证部分失败保留语义。
				http.Error(w, "batch error", http.StatusBadRequest)
				return
			}
			songs := make([]map[string]any, 0, len(query))
			for _, item := range query {
				songs = append(songs, map[string]any{
					"id": item.ID, "name": fmt.Sprintf("Track-%d", item.ID),
					"ar": []map[string]any{{"name": "Artist"}}, "al": map[string]any{"name": "Album"}, "dt": 180000,
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs})
		}))
		defer server.Close()

		application := newApp(t)
		tracks, truncated, err := application.neteaseSongDetails(context.Background(), remotePlatforms["netease"], server.URL, ids, "", "")
		if err == nil {
			t.Fatal("expected error from failed middle batch")
		}
		if !truncated {
			t.Fatal("expected truncated=true when a batch fails")
		}
		if len(tracks) != 250 {
			t.Fatalf("got %d preserved tracks, want 250 (batch 0: 200 + batch 2: 50)", len(tracks))
		}
		if tracks[0].NeteaseSongID != 1 || tracks[199].NeteaseSongID != 200 || tracks[200].NeteaseSongID != 401 || tracks[249].NeteaseSongID != 450 {
			t.Fatalf("preserved order mismatch: first=%d [199]=%d [200]=%d last=%d",
				tracks[0].NeteaseSongID, tracks[199].NeteaseSongID, tracks[200].NeteaseSongID, tracks[249].NeteaseSongID)
		}
	})
}

func TestNeteaseQRLoginFlowPersistsVaultAndPlaylistSource(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	application.neteaseStatusRetryWait = time.Millisecond
	testWeapiSecret := []byte("0123456789abcdef")
	application.neteaseWeapiTestSecret = testWeapiSecret

	var pollStage atomic.Int32
	var startNMTID string
	var sawStart, sawPoll bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/weapi/login/qrcode/unikey":
			if r.Method != http.MethodPost {
				http.Error(w, "bad method", http.StatusBadRequest)
				return
			}
			payload := decodeNeteaseWeapiForm(t, r, testWeapiSecret)
			if payload["type"] != float64(1) || payload["csrf_token"] != "" {
				t.Errorf("unexpected qr start payload: %+v", payload)
				return
			}
			if r.Header.Get("Origin") != "https://music.163.com" || r.Header.Get("Referer") != "https://music.163.com/" ||
				!strings.Contains(r.Header.Get("User-Agent"), "Chrome/131") {
				t.Errorf("unexpected qr start headers: %+v", r.Header)
				return
			}
			cookie := r.Header.Get("Cookie")
			if !strings.Contains(cookie, "os=pc") || !strings.Contains(cookie, "appver="+neteaseQRDesktopAppver) || !strings.Contains(cookie, "channel=netease") || !strings.Contains(cookie, "NMTID=") {
				t.Errorf("unexpected qr start cookie: %q", cookie)
				return
			}
			for _, part := range strings.Split(cookie, ";") {
				name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
				if name == "NMTID" {
					startNMTID = value
				}
			}
			sawStart = true
			http.SetCookie(w, &http.Cookie{Name: "NMTID", Value: "qr-start-nmtid", Domain: ".music.163.com", Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "unikey": "qr-key-abc-123"})
		case "/weapi/login/qrcode/client/login":
			payload := decodeNeteaseWeapiForm(t, r, testWeapiSecret)
			if payload["key"] != "qr-key-abc-123" || payload["type"] != float64(1) || payload["noCheckToken"] != true {
				t.Errorf("unexpected qr poll payload: %+v", payload)
				return
			}
			cookie := r.Header.Get("Cookie")
			if !strings.Contains(cookie, "NMTID=qr-start-nmtid") || !strings.Contains(cookie, "appver="+neteaseQRDesktopAppver) {
				t.Errorf("qr poll did not pass through qr/start NMTID cookie: %q", cookie)
				return
			}
			sawPoll = true
			switch pollStage.Load() {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 801, "message": "等待扫码"})
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 802, "message": "待确认", "nickname": "扫码用户"})
			case 3:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 800, "message": "二维码已过期"})
			case 4:
				http.SetCookie(w, &http.Cookie{Name: "MUSIC_U", Value: "qr-music-u-token", Domain: ".music.163.com", Path: "/", HttpOnly: true})
				http.SetCookie(w, &http.Cookie{Name: "__csrf", Value: "qr-csrf-token", Domain: ".music.163.com", Path: "/"})
				http.SetCookie(w, &http.Cookie{Name: "NMTID", Value: "qr-nmtid-token", Domain: ".music.163.com", Path: "/"})
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 803, "message": "授权登录成功"})
			}
		case "/api/w/nuser/account/get":
			cookie := r.Header.Get("Cookie")
			if !strings.Contains(cookie, "MUSIC_U=qr-music-u-token") || !strings.Contains(cookie, "os=pc") || !strings.Contains(cookie, "appver="+neteaseQRDesktopAppver) {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "profile": nil})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"profile": map[string]any{
					"userId": 88888, "nickname": "扫码用户", "vipType": 11,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application.neteaseBases = map[string]string{"api": server.URL}

	// 1. Start QR login
	started := post(t, application, "/v1/settings/streaming/netease/qr/start", map[string]any{})
	if started["ok"] != true || started["key"] != "qr-key-abc-123" || started["qr_url"] != "https://music.163.com/login?codekey=qr-key-abc-123" {
		t.Fatalf("unexpected qr start response: %+v", started)
	}
	if !sawStart || len(startNMTID) != 32 {
		t.Fatalf("qr start did not generate a 32-hex NMTID: saw=%v nmtid=%q", sawStart, startNMTID)
	}

	// 2. Invalid key rejected with 400
	badRec := postCode(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": ""})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("empty key code=%d body=%s", badRec.Code, badRec.Body.String())
	}

	// 3. 801 waiting
	pollStage.Store(1)
	res := post(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": "qr-key-abc-123"})
	if res["status"] != "waiting" {
		t.Fatalf("801 res=%+v", res)
	}

	// 4. 802 scanned
	pollStage.Store(2)
	res = post(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": "qr-key-abc-123"})
	if res["status"] != "scanned" || res["nickname"] != "扫码用户" {
		t.Fatalf("802 res=%+v", res)
	}

	// 5. 800 expired
	pollStage.Store(3)
	res = post(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": "qr-key-abc-123"})
	if res["status"] != "expired" {
		t.Fatalf("800 res=%+v", res)
	}

	// 6. 803 authorized -> saved to Vault + playlist-sources + status logged_in=true
	// 800 已清除旧会话，重新申请二维码后再轮询授权成功。
	pollStage.Store(0)
	restarted := post(t, application, "/v1/settings/streaming/netease/qr/start", map[string]any{})
	if restarted["key"] != "qr-key-abc-123" {
		t.Fatalf("restart qr=%+v", restarted)
	}
	pollStage.Store(4)
	res = post(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": "qr-key-abc-123"})
	if res["status"] != "authorized" || res["saved"] != true || res["logged_in"] != true || res["nickname"] != "扫码用户" || res["vip_type"] != float64(11) {
		t.Fatalf("803 res=%+v", res)
	}

	sources, found, err := application.loadPlaylistSources()
	if err != nil || !found || sources["netease"].CredentialRef != neteaseStreamingRef {
		t.Fatalf("playlist-sources not bound: found=%v sources=%+v err=%v", found, sources, err)
	}

	rawVault, ok, err := application.vault.Get(neteaseStreamingRef, neteaseHost)
	if err != nil || !ok {
		t.Fatalf("vault cookie missing: ok=%v err=%v", ok, err)
	}
	stored, err := cookies.Unmarshal(rawVault)
	if err != nil {
		t.Fatal(err)
	}
	storedMap := map[string]string{}
	for _, c := range stored {
		storedMap[c.Name] = c.Value
	}
	if storedMap["MUSIC_U"] != "qr-music-u-token" || storedMap["__csrf"] != "qr-csrf-token" || storedMap["NMTID"] != "qr-nmtid-token" || storedMap["os"] != "pc" || storedMap["appver"] != neteaseQRDesktopAppver {
		t.Fatalf("stored cookies=%+v", storedMap)
	}
	if _, ok := application.neteaseQRGetSession("qr-key-abc-123"); ok {
		t.Fatal("qr session cache should be cleared after 803 authorization")
	}
	if !sawPoll {
		t.Fatal("qr poll weapi request was not observed")
	}

	status, err := application.neteaseCookieStatus(context.Background())
	if err != nil || status["logged_in"] != true || status["nickname"] != "扫码用户" {
		t.Fatalf("subsequent status=%+v err=%v", status, err)
	}
}

func TestNeteaseSetCookieAutoRefreshAndStatusDebounce(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	application.neteaseStatusRetryWait = time.Millisecond
	saveNeteaseTestCookie(t, application)

	if got := application.neteaseCookie(); !strings.Contains(got, "os=pc") || !strings.Contains(got, "appver=8.10.35") {
		t.Fatalf("neteaseCookie missing desktop hints: %q", got)
	}

	var primaryCalls atomic.Int32
	var secondaryCalls atomic.Int32
	secondaryLoggedIn := true

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/keepalive":
			http.SetCookie(w, &http.Cookie{Name: "MUSIC_U", Value: "rotated-music-u-999", Domain: ".music.163.com", Path: "/", MaxAge: 86400})
			http.SetCookie(w, &http.Cookie{Name: "__csrf", Value: "deleted-csrf", Domain: ".music.163.com", Path: "/", MaxAge: -1})
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200})
		case "/api/w/nuser/account/get":
			primaryCalls.Add(1)
			// 模拟首次偶发返回 code==200, profile==nil
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "profile": nil, "account": nil})
		case "/api/nuser/account/get":
			secondaryCalls.Add(1)
			if secondaryLoggedIn {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    200,
					"profile": map[string]any{"userId": 20002, "nickname": "复核通过", "vipType": 11},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "profile": nil, "account": nil})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application.neteaseBases = map[string]string{"api": server.URL}

	// 1. neteaseGet 自动捕获并回写更新的 MUSIC_U 到 Vault，忽略 MaxAge < 0 的删除 Cookie
	if _, err := application.neteaseGet(context.Background(), server.URL+"/api/keepalive", application.neteaseCookie()); err != nil {
		t.Fatalf("neteaseGet err=%v", err)
	}
	updatedHeader := application.neteaseCookie()
	if !strings.Contains(updatedHeader, "MUSIC_U=rotated-music-u-999") {
		t.Fatalf("rotated MUSIC_U was not persisted to Vault: %q", updatedHeader)
	}
	if strings.Contains(updatedHeader, "deleted-csrf") {
		t.Fatalf("deleted cookie with MaxAge<0 should not be persisted: %q", updatedHeader)
	}

	// 2. 首次空 profile 但二次复核 /api/nuser/account/get 成功时不误报失效
	status, err := application.neteaseCookieStatus(context.Background())
	if err != nil {
		t.Fatalf("neteaseCookieStatus err=%v", err)
	}
	if status["logged_in"] != true || status["nickname"] != "复核通过" || status["expired"] != nil {
		t.Fatalf("secondary verification did not prevent false expiry: %+v", status)
	}
	if primaryCalls.Load() != 1 || secondaryCalls.Load() != 1 {
		t.Fatalf("calls primary=%d secondary=%d, want 1/1", primaryCalls.Load(), secondaryCalls.Load())
	}

	// 3. 两次均未登录才返回 logged_in=false, expired=true
	secondaryLoggedIn = false
	status, err = application.neteaseCookieStatus(context.Background())
	if err != nil {
		t.Fatalf("neteaseCookieStatus err=%v", err)
	}
	if status["logged_in"] != false || status["expired"] != true {
		t.Fatalf("expected expired when both checks fail: %+v", status)
	}
}

func makeValidTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSidecarSymlinkRejectedAndSizeBounded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	outside := t.TempDir()
	secretLRC := filepath.Join(outside, "secret.lrc")
	if err := os.WriteFile(secretLRC, []byte("[00:01.00]secret line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretJPG := filepath.Join(outside, "secret.jpg")
	if err := os.WriteFile(secretJPG, makeValidTestJPEG(t), 0o600); err != nil {
		t.Fatal(err)
	}

	albumDir := t.TempDir()
	audio := filepath.Join(albumDir, "01 Song.flac")
	if err := os.WriteFile(audio, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}
	lrcLink := lyricsSidecarPath(audio)
	if err := os.Symlink(secretLRC, lrcLink); err != nil {
		t.Fatal(err)
	}
	coverLink := filepath.Join(albumDir, "cover.jpg")
	if err := os.Symlink(secretJPG, coverLink); err != nil {
		t.Fatal(err)
	}

	if _, err := readSafeSidecarFile(lrcLink, maxLyricsSidecarReadBytes); !errors.Is(err, errSidecarSymlink) {
		t.Fatalf("expected errSidecarSymlink for .lrc symlink, got %v", err)
	}
	if lyricsSidecarUsable(audio) || hasLyricsSidecar(audio) || sidecarHasExactInstrumentalLyrics(audio) || lyricsSidecarExists(audio) {
		t.Fatal("symlink .lrc must be rejected by all sidecar checks")
	}
	if validCoverSidecar(coverLink) || folderHasValidCover(albumDir) {
		t.Fatal("symlink cover.jpg must be rejected by validCoverSidecar and folderHasValidCover")
	}

	// 验证大小上限：.lrc > 2 MiB 与封面 > 10 MiB 均被拒绝读取。
	bigLRC := filepath.Join(albumDir, "big.lrc")
	if err := os.WriteFile(bigLRC, bytes.Repeat([]byte("a"), maxLyricsSidecarReadBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSafeSidecarFile(bigLRC, maxLyricsSidecarReadBytes); !errors.Is(err, errSidecarTooLarge) {
		t.Fatalf("expected errSidecarTooLarge for >2MiB .lrc, got %v", err)
	}
	bigCover := filepath.Join(albumDir, "front.jpg")
	f, err := os.Create(bigCover)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxCoverSidecarReadBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if validCoverSidecar(bigCover) {
		t.Fatal("oversized >10MiB cover must be rejected")
	}
}

func TestAITranslateRetriesGateway503OnceAndStopsOn429OrAuth(t *testing.T) {
	oldDelay := aiTranslateGatewayRetryDelay
	aiTranslateGatewayRetryDelay = time.Millisecond
	t.Cleanup(func() { aiTranslateGatewayRetryDelay = oldDelay })

	t.Run("503 retried once and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			writeAIResponsesOutput(w, "重试成功译文")
		}))
		decoded := post(t, application, "/v1/ai/translate", map[string]any{
			"text": "gateway-503-retry-unique-text-20261226",
		})
		translations, _ := decoded["translations"].([]any)
		if len(translations) != 1 || translations[0] != "重试成功译文" {
			t.Fatalf("translations=%v", translations)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("calls=%d, want 2 (1 initial + 1 retry)", got)
		}
	})

	t.Run("persistent 502 retries at most once", func(t *testing.T) {
		var calls atomic.Int32
		application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}))
		rec := postCode(t, application, "/v1/ai/translate", map[string]any{
			"text": "gateway-502-fail-unique-text-20261226",
		})
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("calls=%d, want 2 (1 initial + 1 retry)", got)
		}
	})

	t.Run("401 auth failure stops immediately without retry", func(t *testing.T) {
		var calls atomic.Int32
		application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}))
		rec := postCode(t, application, "/v1/ai/translate", map[string]any{
			"text": "auth-401-unique-text-20261226",
		})
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "AI_AUTH_FAILED") {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("401 should not retry, calls=%d", got)
		}
	})
}

func TestScrapeBatchIsolatesCorruptFileAndReservesFatalErrorSlots(t *testing.T) {
	application := newApp(t)
	fake := newFakeMusicBrainz(t, catalogCompletionSearch, scrapeDetailJSON, http.StatusOK)

	// 1. 构造 25 个会被跳过的缺失路径，排在前面（超过 scrapeSummaryMaxErrors=20）。
	paths := make([]string, 0, 27)
	for i := 0; i < 25; i++ {
		paths = append(paths, fmt.Sprintf("incoming/missing-%02d.flac", i))
	}
	// 2. 写入 1 个损坏的 FLAC 文件（无法读取标签）。
	dir := filepath.Join(application.Dir, "incoming")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	corruptFull := filepath.Join(dir, "corrupt.flac")
	if err := os.WriteFile(corruptFull, []byte("not-a-valid-flac-stream"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths = append(paths, "incoming/corrupt.flac")

	// 3. 写入 1 个正常的 FLAC 文件，验证坏文件不会中断整批刮削。
	goodPath, goodFull := writeScrapeFLAC(t, application, "opening.flac", 240.25, flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
	})
	paths = append(paths, goodPath)

	code, decoded := scrapePost(t, application, map[string]any{
		"paths": paths, "catalog_base_url": fake.server.URL,
	})
	if code != http.StatusOK || decoded["ok"] != true {
		t.Fatalf("code=%d decoded=%+v", code, decoded)
	}
	if decoded["written"] != float64(1) {
		t.Fatalf("valid track was not written despite corrupt sibling: %+v", decoded)
	}
	if tags := readTags(t, goodFull); tags.Genre != "Ambient" {
		t.Fatalf("valid track tags not updated: %+v", tags)
	}
	if decoded["fatal_count"] != float64(1) {
		t.Fatalf("fatal_count=%v, want 1", decoded["fatal_count"])
	}
	summaryRaw, _ := decoded["failure_summary"].([]any)
	if len(summaryRaw) != scrapeSummaryMaxErrors {
		t.Fatalf("failure_summary len=%d, want %d", len(summaryRaw), scrapeSummaryMaxErrors)
	}
	foundCorrupt := false
	for _, item := range summaryRaw {
		entry, _ := item.(map[string]any)
		if entry["path"] == "incoming/corrupt.flac" && entry["code"] == "TAG_READ_FAILED" {
			foundCorrupt = true
			break
		}
	}
	if !foundCorrupt {
		t.Fatalf("corrupt file fatal error was drowned out by skipped items: %+v", summaryRaw)
	}
}

func TestNeteaseSongDetailsPostFormPreservesOrderOver500(t *testing.T) {
	const total = 550
	ids := make([]int, total)
	for i := range ids {
		ids[i] = i + 1
	}
	var postCalls, getCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/song/detail" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			getCalls.Add(1)
			http.Error(w, "GET should not be used", http.StatusMethodNotAllowed)
			return
		}
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			http.Error(w, "bad method/header", http.StatusBadRequest)
			return
		}
		postCalls.Add(1)
		var query []struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(r.FormValue("c")), &query); err != nil || len(query) == 0 {
			http.Error(w, "bad c", http.StatusBadRequest)
			return
		}
		songs := make([]map[string]any, 0, len(query))
		for _, item := range query {
			songs = append(songs, map[string]any{
				"id": item.ID, "name": fmt.Sprintf("Post-%d", item.ID),
				"ar": []map[string]any{{"name": "Artist"}}, "al": map[string]any{"name": "Album"}, "dt": 180000,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs})
	}))
	defer server.Close()

	application := newApp(t)
	tracks, truncated, err := application.neteaseSongDetails(context.Background(), remotePlatforms["netease"], server.URL, ids, "", "")
	if err != nil || truncated {
		t.Fatalf("err=%v truncated=%v", err, truncated)
	}
	if len(tracks) != total {
		t.Fatalf("got %d tracks, want %d", len(tracks), total)
	}
	if postCalls.Load() != 3 || getCalls.Load() != 0 {
		t.Fatalf("post=%d get=%d, want 3/0 (200+200+150)", postCalls.Load(), getCalls.Load())
	}
	for i, track := range tracks {
		if track.NeteaseSongID != int64(i+1) || track.Title != fmt.Sprintf("Post-%d", i+1) {
			t.Fatalf("track[%d] = (%d, %q)", i, track.NeteaseSongID, track.Title)
		}
	}
}

func TestNeteaseSongDetailsPost405FallsBackToGetChunksOf100(t *testing.T) {
	const total = 550
	ids := make([]int, total)
	for i := range ids {
		ids[i] = i + 1
	}
	var postCalls, getCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/song/detail" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodPost:
			postCalls.Add(1)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		case http.MethodGet:
			getCalls.Add(1)
			if r.URL.RawQuery == "" || len(r.URL.RawQuery) > 4096 {
				http.Error(w, "bad query", http.StatusRequestURITooLong)
				return
			}
			var query []struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal([]byte(r.FormValue("c")), &query); err != nil || len(query) == 0 || len(query) > 100 {
				http.Error(w, "bad c", http.StatusBadRequest)
				return
			}
			songs := make([]map[string]any, 0, len(query))
			for _, item := range query {
				songs = append(songs, map[string]any{
					"id": item.ID, "name": fmt.Sprintf("Fallback-%d", item.ID),
					"ar": []map[string]any{{"name": "Artist"}}, "al": map[string]any{"name": "Album"}, "dt": 180000,
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs})
		default:
			http.Error(w, "bad method", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	application := newApp(t)
	tracks, truncated, err := application.neteaseSongDetails(context.Background(), remotePlatforms["netease"], server.URL, ids, "", "")
	if err != nil || truncated {
		t.Fatalf("err=%v truncated=%v", err, truncated)
	}
	if len(tracks) != total {
		t.Fatalf("got %d tracks, want %d", len(tracks), total)
	}
	if postCalls.Load() != 3 || getCalls.Load() != 6 {
		t.Fatalf("post=%d get=%d, want 3/6 (100-chunk GET fallback)", postCalls.Load(), getCalls.Load())
	}
	for i, track := range tracks {
		if track.NeteaseSongID != int64(i+1) || track.Title != fmt.Sprintf("Fallback-%d", i+1) {
			t.Fatalf("track[%d] = (%d, %q)", i, track.NeteaseSongID, track.Title)
		}
	}
}
