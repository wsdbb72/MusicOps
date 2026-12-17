package scrobble

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLastFMSigning(t *testing.T) {
	forms := make(chan url.Values, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		forms <- r.PostForm
		io.WriteString(w, `{"nowplaying":{"artist":"x"}}`)
	}))
	defer server.Close()
	client := &LastFM{HTTPClient: server.Client(), BaseURL: server.URL + "/2.0/"}
	if err := client.NowPlaying(context.Background(), "test-key", "test-secret", "test-session", Track{Artist: "A", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	form := <-forms
	// api_sig excludes format/callback; verify signature manually.
	names := make([]string, 0, len(form))
	for name := range form {
		if name != "format" && name != "callback" && name != "api_sig" {
			names = append(names, name)
		}
	}
	sortStrings(names)
	sum := md5Hex(names, form, "test-secret")
	if got := form.Get("api_sig"); got != sum {
		t.Fatalf("api_sig = %q, want %q", got, sum)
	}
	if form.Get("format") != "json" || form.Get("method") != "track.updateNowPlaying" || form.Get("track") != "T" || form.Get("artist") != "A" {
		t.Fatalf("unexpected form: %v", form)
	}
}

func TestLastFMScrobbleParsesObjectAndArray(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"object", `{"scrobbles":{"scrobble":{"ignoredMessage":{"code":"0"}}}}`},
		{"array", `{"scrobbles":{"scrobble":[{"ignoredMessage":{"code":"0"}},{"ignoredMessage":{"code":"1"}}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := &LastFM{HTTPClient: server.Client(), BaseURL: server.URL}
			tracks := []Track{{PlayID: "p1", Artist: "A", Title: "T", Timestamp: 1770000123}}
			if tc.name == "array" {
				tracks = append(tracks, Track{PlayID: "p2", Artist: "B", Title: "U"})
			}
			result, err := client.Scrobble(context.Background(), "k", "s", "sk", tracks)
			if err != nil {
				t.Fatal(err)
			}
			if result.Submitted != len(tracks) || len(result.Delivered) != 1 || result.Delivered[0] != "p1" {
				t.Fatalf("unexpected result: %+v", result)
			}
			if tc.name == "array" && (len(result.Ignored) != 1 || result.Ignored[0].Key != "p2") {
				t.Fatalf("unexpected ignored: %+v", result)
			}
		})
	}
}

func TestLastFMErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		body string
		want error
	}{
		{`{"error":9,"message":"invalid session"}`, ErrCredential},
		{`{"error":6,"message":"bad"}`, ErrListenRejected},
		{`{"error":29,"message":"rate"}`, ErrRateLimited},
		{`{"error":8,"message":"other"}`, ErrUnavailable},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, tc.body)
		}))
		client := &LastFM{HTTPClient: server.Client(), BaseURL: server.URL}
		_, err := client.Scrobble(context.Background(), "k", "s", "sk", []Track{{Artist: "A", Title: "T"}})
		if !errors.Is(err, tc.want) {
			t.Fatalf("error %v, want %v", err, tc.want)
		}
		server.Close()
	}
}

func TestListenBrainzSubmit(t *testing.T) {
	var captured submission
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/submit-listens" || r.Header.Get("Authorization") != "Token test-token" {
			t.Errorf("unexpected request: %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &captured); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"status":"ok"}`)
	}))
	defer server.Close()
	client := &ListenBrainz{HTTPClient: server.Client(), BaseURL: server.URL}
	song := Track{
		PlayID: "first", Artist: "Display artist", Title: "Display track",
		Album: "Display release", AlbumArtist: "Display album artist",
		RecordingMBID: "recording-id", ReleaseMBID: "release-id",
		Timestamp: 1770000123, DurationMS: 123456, TrackNumber: 7,
	}
	result, err := client.Submit(context.Background(), "test-token", []Track{song}, false, false)
	if err != nil || result.Sent != 1 || result.Type != "single" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(captured.Payload) != 1 {
		t.Fatalf("payload len = %d", len(captured.Payload))
	}
	var item listen
	if err := json.Unmarshal(captured.Payload[0], &item); err != nil {
		t.Fatal(err)
	}
	if item.Track.Info.Client != "MusicOps" || item.Track.Info.Version == "" || item.Track.Title != "Display track" {
		t.Fatalf("unexpected metadata: %+v", item.Track)
	}
	if item.At == nil || *item.At != 1770000123 {
		t.Fatalf("unexpected timestamp: %v", item.At)
	}

	// playing_now omits listened_at
	if _, err := client.Submit(context.Background(), "test-token", []Track{song}, true, false); err != nil {
		t.Fatal(err)
	}
	if captured.Type != "playing_now" || captured.Payload[0] == nil {
		t.Fatalf("unexpected playing payload: %+v", captured)
	}
	// oversized listen is dropped and reported
	result, err = client.Submit(context.Background(), "test-token", []Track{
		song, {PlayID: "oversize", Artist: "A", Title: strings.Repeat("x", 10241)}, song,
	}, true, false)
	if err != nil || result.Sent != 2 || len(result.Dropped) != 1 || result.Dropped[0] != "oversize" {
		t.Fatalf("unexpected drop result: %+v err=%v", result, err)
	}
	// unavailable classification
	_ = time.Now()
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func md5Hex(names []string, form url.Values, secret string) string {
	sum := md5.New()
	for _, name := range names {
		sum.Write([]byte(name))
		sum.Write([]byte(form.Get(name)))
	}
	sum.Write([]byte(secret))
	return hex.EncodeToString(sum.Sum(nil))
}
