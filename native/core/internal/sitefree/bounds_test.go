package sitefree

import "testing"

func TestMalformedClosingTagBeforeOpenTagEndDoesNotPanic(t *testing.T) {
	if got := labelStatus(`<strong class="tl_free"</strong>>`); got != "" {
		t.Fatalf("malformed strong label returned %q", got)
	}
	if cost, ok := tokenButton(`<a href="torrents.php?action=download&amp;id=7"</a>>`, "7"); ok || cost != 0 {
		t.Fatalf("malformed anchor returned cost=%d ok=%v", cost, ok)
	}
}
