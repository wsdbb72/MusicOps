package desktop

import "testing"

func TestValidCoreLoopbackURL(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"http://127.0.0.1:8080", true},
		{"http://127.0.0.1:18080/", true},
		{"http://localhost:8080", true},
		{"http://[::1]:8080", true},
		{"https://127.0.0.1:8080", false},
		{"http://127.0.0.1@evil.example:8080", false},
		{"http://evil.example:8080", false},
		{"http://192.168.1.10:8080", false},
		{"http://127.0.0.1:8080/api", false},
		{"http://127.0.0.1:8080?x=1", false},
	}
	for _, tc := range cases {
		if got := validCoreLoopbackURL(tc.raw); got != tc.want {
			t.Errorf("validCoreLoopbackURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}
