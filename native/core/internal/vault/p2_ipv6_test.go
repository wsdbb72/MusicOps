package vault

import "testing"

func TestSplitHostsAcceptsIPv6Literals(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"::1", true},
		{"2001:db8::1", true},
		{"fe80::1", true},
		{"127.0.0.1", true},
		{"api.discogs.com", true},
		{"[::1]", false},
		{"[::1]:8080", false},
		{"fe80::1%eth0", false},
		{"http://::1", false},
	}
	for _, tc := range cases {
		_, err := splitHosts(tc.input)
		if (err == nil) != tc.want {
			t.Errorf("splitHosts(%q) err=%v, want ok=%v", tc.input, err, tc.want)
		}
	}
}
