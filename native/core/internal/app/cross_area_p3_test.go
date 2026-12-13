package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
)

func TestExtractReleaseYearASCII(t *testing.T) {
	if got := extractReleaseYear("2024-05-01T00:00:00Z"); got != "2024" {
		t.Fatalf("got %q want 2024", got)
	}
	for _, bad := range []string{"", "202", "TBD-2024", "二零二四-01-01", "20a4-01-01"} {
		if got := extractReleaseYear(bad); got != "" {
			t.Fatalf("extractReleaseYear(%q) = %q, want empty", bad, got)
		}
	}
}

func TestNeteaseRecoveryArtistAliasesOfficialRuneSafe(t *testing.T) {
	got := neteaseRecoveryArtistAliases("İArtistOfficial", "周杰伦Official")
	has := func(target string) bool {
		for _, item := range got {
			if item == target {
				return true
			}
		}
		return false
	}
	if !has("İArtist") || !has("周杰伦") {
		t.Fatalf("unexpected aliases: %#v", got)
	}
}

func TestNeteaseMediaRedirectCheck(t *testing.T) {
	a := &App{}
	allowed, _ := url.Parse("https://m8.music.126.net/track.flac")
	if err := a.neteaseMediaRedirectCheck(&http.Request{URL: allowed}, nil); err != nil {
		t.Fatalf("expected allowed redirect, got %v", err)
	}
	blocked, _ := url.Parse("https://evil.example.com/track.flac")
	if err := a.neteaseMediaRedirectCheck(&http.Request{URL: blocked}, nil); err == nil {
		t.Fatal("expected blocked redirect to evil host")
	}
}

func TestNeteaseURLForPreservesRetryableOuterError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/song/media/outer/url") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":[{"id":1,"url":"","code":200}]}`))
	}))
	defer srv.Close()

	a := &App{neteaseBases: map[string]string{"api": srv.URL}}
	_, _, err := a.neteaseURLFor(context.Background(), &neteaseSong{ID: 1})
	if err == nil {
		t.Fatal("expected error from outer 503")
	}
	if class := classifyNeteaseFailure(err); class != downloadpolicy.ClassNetwork {
		t.Fatalf("got failure class %q (err=%v), want %q", class, err, downloadpolicy.ClassNetwork)
	}
}

func TestWithDefaultFFmpegDeadline(t *testing.T) {
	ctx, cancel := withDefaultFFmpegDeadline(context.Background(), 5*time.Second)
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("expected deadline to be attached")
	}
	existing, cancelExisting := context.WithTimeout(context.Background(), time.Minute)
	defer cancelExisting()
	existingDeadline, _ := existing.Deadline()
	wrapped, cancelWrapped := withDefaultFFmpegDeadline(existing, 5*time.Second)
	defer cancelWrapped()
	gotDeadline, _ := wrapped.Deadline()
	if !gotDeadline.Equal(existingDeadline) {
		t.Fatalf("existing deadline changed: got %v want %v", gotDeadline, existingDeadline)
	}
}

func TestQBTLoginRefIncludesPort(t *testing.T) {
	ref1, host1, err := qbtLoginRef("http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	ref2, host2, err := qbtLoginRef("http://127.0.0.1:8081")
	if err != nil {
		t.Fatal(err)
	}
	if host1 != "127.0.0.1" || host2 != "127.0.0.1" {
		t.Fatalf("unexpected hosts %q %q", host1, host2)
	}
	if ref1 == ref2 {
		t.Fatalf("different ports must not share vault ref: %q", ref1)
	}
}

func TestBoundedReviewRequestID(t *testing.T) {
	short := "review-job1-accept-123"
	if got := boundedReviewRequestID(short); got != short {
		t.Fatalf("got %q want %q", got, short)
	}
	long := "review-" + strings.Repeat("a", 200)
	h1 := boundedReviewRequestID(long)
	h2 := boundedReviewRequestID(long)
	if h1 != h2 || len(h1) > 128 || !strings.HasPrefix(h1, "rev-") {
		t.Fatalf("unexpected hashed id: %q", h1)
	}
}

func TestAutoReviewAttemptsIsolatedPerApp(t *testing.T) {
	a1 := &App{}
	a2 := &App{}
	a1.bumpAutoReviewAttempt("job-1")
	if a1.autoReviewAttemptCount("job-1") != 1 {
		t.Fatalf("expected 1, got %d", a1.autoReviewAttemptCount("job-1"))
	}
	if a2.autoReviewAttemptCount("job-1") != 0 {
		t.Fatalf("expected 0 in second App instance, got %d", a2.autoReviewAttemptCount("job-1"))
	}
}

func TestBoundedTrackerQueryNonEmptyForPunctuation(t *testing.T) {
	if got := boundedTrackerQuery("!!!", "Track Name", "Artist"); got == "" {
		t.Fatal("expected fallback query, got empty")
	}
	if got := boundedTrackerQuery("...", "", ""); got != "..." {
		t.Fatalf("got %q want ...", got)
	}
}

func TestScrapeDedupeKeyCanonical(t *testing.T) {
	a := &App{}
	dir := t.TempDir()
	p1 := filepath.Join(dir, "sub", "..", "song.flac")
	p2 := filepath.Join(dir, "song.flac")
	if a.scrapeDedupeKey(p1) != a.scrapeDedupeKey(p2) {
		t.Fatalf("expected equal dedupe keys for %q and %q", p1, p2)
	}
}
