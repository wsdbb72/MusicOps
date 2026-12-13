package reviewmatch

import "testing"

func TestInvalidUTF8TitlesNeverMatch(t *testing.T) {
	badA := string([]byte{0xff, 0xfe, 'a'})
	badB := string([]byte{0xff, 0xfe, 'b'})

	res := CompareSource("orpheus", badA, "Artist", Hit{
		Title:   badB,
		Artists: []string{"Artist"},
	})
	if res.Pass {
		t.Fatalf("CompareSource matched two different invalid UTF-8 titles: %+v", res)
	}
	if Same(Hit{Title: badA, Artists: []string{"Artist"}}, Hit{Title: badB, Artists: []string{"Artist"}}) {
		t.Fatal("Same matched two different invalid UTF-8 titles")
	}
}
