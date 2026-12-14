package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIssue24_A14_SideEffectGETsRequireSameOrigin(t *testing.T) {
	paths := []string{
		"/v1/library/duplicates",
		"/v1/library/tools/scan",
		"/v1/library/artist-folders",
		"/v1/library/gaps",
		"/v1/library/compilations",
		"/v1/library/files",
		"/v1/settings/cookies/check",
		"/v1/qobuz/search",
		"/v1/qobuz/direct-download",
	}
	for _, p := range paths {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+p, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		if sameOriginMutationAllowed(req) {
			t.Fatalf("expected cross-site GET %s to be rejected", p)
		}
	}
}

func TestIssue24_23_4_ForwardedAndOriginalHostAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "https://music.example.com")
	req.Header.Set("Forwarded", `for=192.0.2.1;host="music.example.com";proto=https`)
	if !sameOriginMutationAllowed(req) {
		t.Fatal("expected RFC 7239 Forwarded host to be allowed")
	}

	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	req2.Host = "127.0.0.1:8080"
	req2.Header.Set("Origin", "https://music.example.com")
	req2.Header.Set("X-Original-Host", "music.example.com")
	if !sameOriginMutationAllowed(req2) {
		t.Fatal("expected X-Original-Host to be allowed")
	}

	evil := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	evil.Host = "127.0.0.1:8080"
	evil.Header.Set("Origin", "https://evil.example.com")
	if sameOriginMutationAllowed(evil) {
		t.Fatal("expected cross-origin POST without proxy match to be rejected")
	}
}

func TestIssue24_A33_ValidStreamAudioRejectsMissingOrCorruptFrames(t *testing.T) {
	// 1. 仅有合法 STREAMINFO 但音频帧同步码损坏时必须拒绝。
	badSync := append([]byte(nil), syntheticFLAC(t, false)...)
	for len(badSync) < 1200 {
		badSync = append(badSync, 0)
	}
	// 找到 0xFF 0xF8 并破坏它
	for i := 4; i+1 < len(badSync); i++ {
		if badSync[i] == 0xFF && (badSync[i+1]&0xFE) == 0xF8 {
			badSync[i] = 0x00
			badSync[i+1] = 0x00
			break
		}
	}
	if err := validStreamAudio(badSync, "", "", 0); err == nil {
		t.Fatal("expected validStreamAudio to reject FLAC with invalid frame sync")
	}

	// 2. 注入解码器模拟帧截断错误时必须拒绝。
	good := append([]byte(nil), syntheticFLAC(t, false)...)
	for len(good) < 1200 {
		good = append(good, 0)
	}
	prev := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return errors.New("truncated frame") }
	defer func() { streamAudioDecoder = prev }()
	if err := validStreamAudio(good, "", "", 0); err == nil || !strings.Contains(err.Error(), "truncated frame") {
		t.Fatalf("expected decoder failure to reject FLAC, got %v", err)
	}
}

func TestIssue24_12R09_LocalWorkflowIdentityFallback(t *testing.T) {
	// 无根回退：深层路径含 " - " 的专辑名不得误拆。
	artist, album, title, ok := localWorkflowIdentityFromPath("/data/Artist Name/Album - Deluxe Edition/01 Song.flac")
	if !ok || artist != "Artist Name" || album != "Album - Deluxe Edition" || title != "Song" {
		t.Fatalf("got (%q,%q,%q,%v)", artist, album, title, ok)
	}
	// 无根回退：库根目录 music 下单层非 "Artist - Album" 目录不得把 music 当艺人。
	if a, al, ti, ok := localWorkflowIdentityFromPath("/srv/music/SoloAlbum/01 Song.flac"); ok {
		t.Fatalf("expected library root name not to be treated as artist, got (%q,%q,%q)", a, al, ti)
	}
}

func TestIssue24_13R12_MissingNeteaseTrackIDsDoesNotTruncateWithoutIDs(t *testing.T) {
	ids := []int{101, 102, 103}
	rawTracks := []any{map[string]any{"name": "no-id-row"}}
	missing := missingNeteaseTrackIDs(ids, rawTracks, nil)
	if len(missing) != 3 {
		t.Fatalf("expected all 3 IDs returned when rawTracks carry no ids, got %v", missing)
	}
}

func TestIssue24_13R21_SubscriptionTrackGroupDistinguishesEditionsAndYears(t *testing.T) {
	k1, _ := subscriptionTrackGroup(playlistTrack{Artist: "Artist", Album: "Self Titled", Year: "1999"})
	k2, _ := subscriptionTrackGroup(playlistTrack{Artist: "Artist", Album: "Self Titled", Year: "2020"})
	if k1 == k2 {
		t.Fatalf("same album different years collapsed to same key: %q", k1)
	}
	k3, _ := subscriptionTrackGroup(playlistTrack{Artist: "Artist", Album: "Album"})
	k4, _ := subscriptionTrackGroup(playlistTrack{Artist: "Artist", Album: "Album (Deluxe)"})
	if k3 == k4 {
		t.Fatalf("standard and deluxe editions collapsed to same key: %q", k3)
	}
	k5, _ := subscriptionTrackGroup(playlistTrack{Artist: "Artist", Album: "Album", AlbumID: "apple:1"})
	k6, _ := subscriptionTrackGroup(playlistTrack{Artist: "Artist", Album: "Album", AlbumID: "apple:2"})
	if k5 == k6 {
		t.Fatalf("different AlbumIDs collapsed to same key: %q", k5)
	}
}

func TestIssue24_14R12_BoundedReviewRequestID(t *testing.T) {
	longID := strings.Repeat("a", 150)
	got := boundedReviewRequestID("batch-retry-" + longID + "-123456")
	if len(got) > 128 {
		t.Fatalf("expected bounded requestID <= 128, got len=%d", len(got))
	}
}

func TestIssue24_19R25_WriteLyricsSidecarNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	audio := filepath.Join(dir, "01 Track.flac")
	if err := os.WriteFile(audio, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeLyricsSidecarNoOverwrite(audio, "[00:01.00]first"); err != nil {
		t.Fatalf("initial write failed: %v", err)
	}
	// 相同内容幂等成功
	if err := writeLyricsSidecarNoOverwrite(audio, "[00:01.00]first"); err != nil {
		t.Fatalf("identical content should succeed: %v", err)
	}
	// 不同内容必须拒绝覆盖
	if err := writeLyricsSidecarNoOverwrite(audio, "[00:01.00]different"); err == nil {
		t.Fatal("expected different content to be refused by writeLyricsSidecarNoOverwrite")
	}
}
