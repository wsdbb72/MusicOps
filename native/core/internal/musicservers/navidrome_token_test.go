package musicservers

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Issue #17 P2: a failed Navidrome request used to surface the full URL, which
// carries the password-derived Subsonic token, to the caller and settings page.
func TestNavidromeNetworkErrorDoesNotLeakToken(t *testing.T) {
	// A closed loopback port fails the dial; the URL (and its t=/s= query) must
	// not appear in the returned error.
	err := NavidromePing(context.Background(), "http://127.0.0.1:9", "user", "secret-password")
	if err == nil {
		t.Fatal("expected a network failure")
	}
	if !errors.Is(err, ErrNetwork) {
		t.Fatalf("error did not wrap ErrNetwork: %v", err)
	}
	message := err.Error()
	for _, leak := range []string{"t=", "&s=", "secret-password", "/rest/ping?"} {
		if strings.Contains(message, leak) {
			t.Fatalf("error leaked %q: %s", leak, message)
		}
	}

}
