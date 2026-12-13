package musicbrainz

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfterHTTPDateUsesInjectedClock(t *testing.T) {
	fakeNow := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	header := fakeNow.Add(12 * time.Second).Format(http.TimeFormat)
	got := parseRetryAfter(header, fakeNow)
	if got != 12*time.Second {
		t.Fatalf("got %v want 12s", got)
	}
}
