package trackersearch

import "testing"

func TestNexusMaxPageDetectsNextPages(t *testing.T) {
	html := `<a href="torrents.php?search=test&amp;page=0">1</a><a href="torrents.php?search=test&page=2">3</a>`
	if got := nexusMaxPage(html, 1); got != 3 {
		t.Fatalf("nexusMaxPage = %d, want 3", got)
	}
	if got := nexusMaxPage(`<div>no pager</div>`, 1); got != 1 {
		t.Fatalf("nexusMaxPage without links = %d, want 1", got)
	}
}
