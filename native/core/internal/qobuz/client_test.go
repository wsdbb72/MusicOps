package qobuz

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func makeBundleSecretParts(secret string) (seed, info, extras string) {
	encoded := base64.StdEncoding.EncodeToString([]byte(secret)) + strings.Repeat("A", 44)
	n := len(encoded)
	return encoded[:n/3], encoded[n/3 : 2*n/3], encoded[2*n/3:]
}

func TestParseBundleJS(t *testing.T) {
	s1Seed, s1Info, s1Extras := makeBundleSecretParts("first-secret-value-1234567890")
	s2Seed, s2Info, s2Extras := makeBundleSecretParts("second-secret-value-abcdefghi")
	bundle := `...production:{api:{appId:"798273057",appSecret:"0123456789abcdef0123456789abcdef"}}...` +
		`d.initialSeed("` + s1Seed + `",window.utimezone.berlin);` +
		`d.initialSeed("` + s2Seed + `",window.utimezone.london);` +
		`name:"Europe/Berlin",info:"` + s1Info + `",extras:"` + s1Extras + `"` +
		`name:"Europe/London",info:"` + s2Info + `",extras:"` + s2Extras + `"`

	appID, secrets, err := ParseBundleJS(bundle)
	if err != nil {
		t.Fatalf("ParseBundleJS error: %v", err)
	}
	if appID != "798273057" {
		t.Fatalf("appID = %q, want 798273057", appID)
	}
	if len(secrets) != 2 {
		t.Fatalf("len(secrets) = %d, want 2", len(secrets))
	}
	// Second timezone is rotated first, matching streamrip/qobuz-dl.
	if secrets[0] != "second-secret-value-abcdefghi" || secrets[1] != "first-secret-value-1234567890" {
		t.Fatalf("unexpected secrets order: %#v", secrets)
	}
}

func TestClientSearchSignAndDownload(t *testing.T) {
	goodSecret := "good-secret-1234567890abcdef"
	badSecret := "bad-secret-0000000000000000"
	s1Seed, s1Info, s1Extras := makeBundleSecretParts(badSecret)
	s2Seed, s2Info, s2Extras := makeBundleSecretParts(goodSecret)
	bundleJS := `production:{api:{appId:"798273057",appSecret:"0123456789abcdef0123456789abcdef"}}` +
		`x.initialSeed("` + s1Seed + `",window.utimezone.berlin)` +
		`x.initialSeed("` + s2Seed + `",window.utimezone.london)` +
		`name:"Europe/Berlin",info:"` + s1Info + `",extras:"` + s1Extras + `"` +
		`name:"Europe/London",info:"` + s2Info + `",extras:"` + s2Extras + `"`

	fixedNow := time.Unix(1796400000, 0)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			_, _ = w.Write([]byte(`<script src="/resources/7.1.2-b012/bundle.js"></script>`))
		case "/resources/7.1.2-b012/bundle.js":
			_, _ = w.Write([]byte(bundleJS))
		case "/api.json/0.2/track/search":
			if r.Header.Get("X-User-Auth-Token") != "tok-ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tracks": map[string]any{
					"items": []map[string]any{{
						"id":                    123456,
						"title":                 "Sunny Day",
						"version":               "Remastered",
						"duration":              269,
						"track_number":          3,
						"maximum_bit_depth":     24,
						"maximum_sampling_rate": 96.0,
						"streamable":            true,
						"hires_streamable":      true,
						"performer":             map[string]any{"name": "Jay Chou"},
						"album": map[string]any{
							"id":     "alb-1",
							"title":  "Yeh Hui-Mei",
							"artist": map[string]any{"name": "Jay Chou"},
						},
					}},
				},
			})
		case "/api.json/0.2/track/getFileUrl":
			if r.Header.Get("X-User-Auth-Token") != "tok-ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			tid := r.URL.Query().Get("track_id")
			fmtID := r.URL.Query().Get("format_id")
			sig := r.URL.Query().Get("request_sig")
			wantSig := SignFileURL(tid, mustAtoi(fmtID), fixedNow.Unix(), goodSecret)
			if sig != wantSig {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if fmtID == "27" {
				// Simulate 24/192 returning a sample clip so client falls back to 24/96.
				_ = json.NewEncoder(w).Encode(map[string]any{"url": srv.URL + "/audio.flac", "format_id": 27, "sample": true})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url":           srv.URL + "/audio.flac",
				"format_id":     7,
				"bit_depth":     24,
				"sampling_rate": 96.0,
				"sample":        false,
			})
		case "/audio.flac":
			_, _ = w.Write(append([]byte("fLaC"), make([]byte, 64)...))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Config{
		WebBaseURL: srv.URL,
		APIBaseURL: srv.URL + "/api.json/0.2",
		HTTPClient: srv.Client(),
		Now:        func() time.Time { return fixedNow },
	})

	verify := client.Verify(context.Background(), Credentials{UserAuthToken: "tok-ok"})
	if !verify.OK || !verify.Lossless || !verify.HiRes || !verify.SecretReady {
		t.Fatalf("Verify failed: %+v", verify)
	}

	tracks, err := client.SearchTracks(context.Background(), "tok-ok", "Jay Chou Sunny Day", 5)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("SearchTracks = (%v, %v), want 1 track", tracks, err)
	}
	if tracks[0].FullTitle() != "Sunny Day (Remastered)" {
		t.Fatalf("FullTitle = %q", tracks[0].FullTitle())
	}

	fileRes, err := client.GetBestLosslessFileURL(context.Background(), "tok-ok", "123456", FormatFLAC24_192)
	if err != nil {
		t.Fatalf("GetBestLosslessFileURL error: %v", err)
	}
	if fileRes.FormatID != FormatFLAC24_96 || fileRes.BitDepth != 24 {
		t.Fatalf("unexpected fileRes: %+v", fileRes)
	}

	data, err := client.DownloadAudio(context.Background(), fileRes.URL, 1024)
	if err != nil {
		t.Fatalf("DownloadAudio error: %v", err)
	}
	if string(data[:4]) != "fLaC" {
		t.Fatalf("downloaded bytes missing fLaC magic")
	}

	badVerify := client.Verify(context.Background(), Credentials{UserAuthToken: "tok-bad"})
	if badVerify.OK || badVerify.Class != "auth" {
		t.Fatalf("expected auth failure, got %+v", badVerify)
	}

	_, err = client.DownloadAudio(context.Background(), fileRes.URL, 10)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}

func mustAtoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func TestClientAppliesRequestSpacingAnd403Cooldown(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("forbidden"))
	}))
	defer server.Close()
	client := NewClient(Config{
		WebBaseURL:         server.URL,
		APIBaseURL:         server.URL,
		MinRequestInterval: 5 * time.Millisecond,
		ForbiddenCooldown:  time.Minute,
	})
	if _, status, err := client.getText(context.Background(), server.URL+"/probe", nil); err != nil || status != http.StatusForbidden {
		t.Fatalf("first probe status=%d err=%v", status, err)
	}
	if hits != 1 {
		t.Fatalf("hits=%d", hits)
	}
	if _, _, err := client.getText(context.Background(), server.URL+"/probe", nil); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected fast rate-limit cooldown, got %v", err)
	}
	if hits != 1 {
		t.Fatalf("cooldown must not reach network: hits=%d", hits)
	}
}
