package app

import (
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Issue #12 P2: two guard saves read the whole document and wrote it back
// blindly, so a concurrent save for another album was dropped. Both saved
// albums must survive.
func TestConcurrentGuardSavesKeepBothAlbums(t *testing.T) {
	application := newApp(t)
	library := filepath.Join(realPath(t, application.Dir), "library-audio")
	first := filepath.Join(library, "Artist A", "Album A")
	second := filepath.Join(library, "Artist B", "Album B")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})

	const rounds = 8
	for round := 0; round < rounds; round++ {
		var wait sync.WaitGroup
		codes := make([]int, 2)
		for i, dir := range []string{first, second} {
			wait.Add(1)
			go func(i int, dir string) {
				defer wait.Done()
				recorder := postCode(t, application, "/v1/library/guards", map[string]any{"dir": dir, "fields": []string{"date"}})
				codes[i] = recorder.Code
			}(i, dir)
		}
		wait.Wait()
		if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
			t.Fatalf("round %d: guard save codes = %v", round, codes)
		}
		doc, err := application.loadGuards()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := doc.Albums[guardKey(first)]; !ok {
			t.Fatalf("round %d: first album guard was lost (%d entries)", round, len(doc.Albums))
		}
		if _, ok := doc.Albums[guardKey(second)]; !ok {
			t.Fatalf("round %d: second album guard was lost (%d entries)", round, len(doc.Albums))
		}
		// Clear both so the next round starts from an empty document.
		for _, dir := range []string{first, second} {
			if recorder := postCode(t, application, "/v1/library/guards", map[string]any{"dir": dir, "fields": []string{}}); recorder.Code != http.StatusOK {
				t.Fatalf("round %d: clear code = %d", round, recorder.Code)
			}
		}
	}
}
