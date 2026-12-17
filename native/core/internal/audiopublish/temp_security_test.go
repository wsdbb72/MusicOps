package audiopublish

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestConcurrentPublishSameRequestIDUsesOwnTempFiles(t *testing.T) {
	wav := minimalWAV()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wav)
	}))
	defer srv.Close()
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	lib := filepath.Join(t.TempDir(), "library")
	request := Request{
		RequestID: "req-race", Artist: "Artist", Album: "Album", Title: "Song", Track: 1,
		Library: lib, SourceURL: srv.URL, Now: time.Now(),
	}
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = Publish(context.Background(), engine, request)
		}()
	}
	close(start)
	wg.Wait()
	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
			continue
		}
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("concurrent publish with own temp files failed unexpectedly: %v", err)
		}
	}
	if successes == 0 {
		t.Fatalf("no concurrent publish succeeded: %v", errs)
	}
	entries, err := os.ReadDir(filepath.Join(lib, "Artist", "Album"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".musicops-") {
			t.Fatalf("temporary publish file left behind: %s", entry.Name())
		}
	}
}
