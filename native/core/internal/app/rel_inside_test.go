package app

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestRelInsideComparesPathElements(t *testing.T) {
	sep := string(filepath.Separator)
	cases := []struct {
		rel  string
		err  error
		want bool
	}{
		{"Album" + sep + "01.flac", nil, true},
		{"..notes.flac", nil, true},
		{"..", nil, false},
		{".." + sep + "elsewhere.flac", nil, false},
		{"Album", errors.New("boom"), false},
	}
	for _, tc := range cases {
		if got := relInside(tc.err, tc.rel); got != tc.want {
			t.Fatalf("relInside(%v, %q) = %v, want %v", tc.err, tc.rel, got, tc.want)
		}
	}
}
