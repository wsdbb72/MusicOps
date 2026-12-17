package metadata

import "testing"

func TestMediaFamily(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"2CD", "cd"},
		{" 3 x Compact Disc ", "cd"},
		{"2×LP", "vinyl"},
		{"2* Hybrid SACD", "sacd"},
		{"SACD Hybrid", "sacd"},
		{"Hybrid SACD", "sacd"},
		{"SACD/CD Hybrid", "sacd"},
		{"SHM-SACD", "sacd"},
		{"SHM-CD", "cd"},
		{"Blu-spec CD2", "cd"},
		{"UHQCD", "cd"},
		{"HQCD", "cd"},
		{"HDCD", "cd"},
		{"K2HD", "cd"},
		{"XRCD", "cd"},
		{"MQA-CD", "cd"},
		{"CD-R", "cd"},
		{"Compact Disc", "cd"},
		{`12" Vinyl`, "vinyl"},
		{"LP", "vinyl"},
		{"Cassette", "cassette"},
		{"ＤＶＤ", "dvd"},
		{"DVD-Audio", "dvd"},
		{"Blu-ray", "bluray"},
		{"BD", "bluray"},
		{"WEB-DL", "web"},
		{"webdl", "web"},
		{"download", "web"},
		{"Digital Media", "web"},
		{"CD+DVD", ""},
		{"水晶盘", ""},
		{"2", ""},
	} {
		if got := MediaFamily(tc.value); got != tc.want {
			t.Errorf("MediaFamily(%q) = %q，期望 %q", tc.value, got, tc.want)
		}
	}
}
