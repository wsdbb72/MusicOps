package sitefree

import (
	"strings"
	"testing"
	"time"
)

// Issue #19 P2: strings.ToLower rewrites invalid UTF-8 bytes (and some runes)
// to a different length, and its indexes were used to slice the original
// string. An invalid byte before the row either panicked or read the wrong
// text.
func TestRowStatusSurvivesLengthChangingLowercase(t *testing.T) {
	row := `<tr id="torrent7"><td><strong class="torrent_label tl_free" title="Freeleech">Freeleech</strong></td></tr>`
	// Three stray 0xff bytes become U+FFFD (three bytes each) under
	// strings.ToLower, so every index found in the lowercased copy overshoots
	// the original by six bytes: enough to slice past the end of the page.
	page := "\xff\xff\xff" + row
	if len(strings.ToLower(page)) <= len(page) {
		t.Fatal("fixture does not exercise a length-changing lowercase")
	}
	if got := rowStatus(page, "7"); got == "" {
		t.Fatalf("row status lost after a length-changing lowercase: %q", got)
	}
	if cost, ok := tokenButton(page, "7"); ok || cost != 0 {
		t.Fatal("unexpected token button", cost, ok)
	}
	decision, err := Read("dicmusic", "7", [][]byte{[]byte(page)}, time.Unix(10, 0))
	if err != nil || decision.RowFree == "" {
		t.Fatalf("read lost the freeleech row: %+v err=%v", decision, err)
	}
}

func TestAttrMatchesASCIIAttributesOnly(t *testing.T) {
	if tag := attr("<A HREF='x'>", "href"); tag != "x" {
		t.Fatalf("attr = %q", tag)
	}
	if tag := attr(`<a data-x="1" href="y">`, "href"); tag != "y" {
		t.Fatalf("attr = %q", tag)
	}
}
