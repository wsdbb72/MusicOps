package qbittorrent

import "testing"

// An empty integer (i e) used to index an empty string and panic.
func TestParseMetainfoRejectsEmptyCanonicalInt(t *testing.T) {
	if validCanonicalInt("") {
		t.Fatal("empty integer accepted as canonical")
	}
	if validCanonicalInt("-") {
		t.Fatal("bare minus accepted as canonical")
	}
	for _, ok := range []string{"0", "1", "-1", "123456"} {
		if !validCanonicalInt(ok) {
			t.Fatalf("%q rejected as canonical", ok)
		}
	}
	data := []byte("d4:infdi1e3:fooi ee")
	if _, err := ParseMetainfo(data); err == nil {
		t.Fatal("metainfo with an empty integer was accepted")
	}
}
