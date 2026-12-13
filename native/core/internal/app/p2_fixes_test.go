package app

import (
	"strings"
	"testing"
)

func TestRoonHostAllowed(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"127.0.0.1", true},
		{"localhost", true},
		{"roon.local", true},
		{"192.168.1.20", true},
		{"10.0.0.5", true},
		{"172.16.0.9", true},
		{"::1", true},
		{"8.8.8.8", false},
		{"evil.example.com", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := roonHostAllowed(tc.host); got != tc.want {
			t.Errorf("roonHostAllowed(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestWebRetryCooldownUsesNanoseconds(t *testing.T) {
	if strings.Contains(appJS, "retryAt(job) > Date.now();") ||
		strings.Contains(appJS, "Number(retryAfterNS || 0) > Date.now())") ||
		strings.Contains(appJS, "Number(body.retry_after_ns || 0) > Date.now())") {
		t.Fatalf("web.go still compares nanosecond retry_after_ns directly against millisecond Date.now()")
	}
}
