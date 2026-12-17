package audiopublish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestConcurrentPublishSameRequestIDLoserReplays(t *testing.T) {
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
	const workers = 4
	request := Request{
		RequestID: "req-same-replay", Artist: "Artist", Album: "Album", Title: "Song", Track: 1,
		Library: lib, SourceURL: srv.URL, Now: time.Now(),
	}
	start := make(chan struct{})
	results := make([]Result, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = Publish(context.Background(), engine, request)
		}()
	}
	close(start)
	wg.Wait()
	created, replayed := 0, 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed, want replay instead of conflict: %v", i, err)
		}
		if results[i].SHA256 == "" {
			t.Fatalf("worker %d returned empty digest: %+v", i, results[i])
		}
		if results[i].Replayed {
			replayed++
		} else {
			created++
		}
	}
	if created != 1 || replayed != workers-1 {
		t.Fatalf("created=%d replayed=%d, want 1/%d", created, replayed, workers-1)
	}
}

func TestRollbackUnrecordedSerializesWithTargetPathLock(t *testing.T) {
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
		RequestID: "req-rollback-lock", Artist: "Artist", Album: "Album", Title: "Song", Track: 1,
		Library: lib, SourceURL: srv.URL, Now: time.Now(),
	}
	result, err := Publish(context.Background(), engine, request)
	if err != nil {
		t.Fatal(err)
	}
	unlock := lockPublishPath(result.Path)
	done := make(chan error, 1)
	go func() {
		done <- RollbackUnrecorded(engine, request.RequestID, result.Path, result.SHA256)
	}()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("RollbackUnrecorded did not wait for the target path lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RollbackUnrecorded: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RollbackUnrecorded did not resume after unlocking target path")
	}
	if _, err := os.Stat(result.Path); !os.IsNotExist(err) {
		t.Fatalf("rolled back file still exists: %v", err)
	}
}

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

func TestConcurrentPublishSameTargetDifferentRequestsOnlyOneWins(t *testing.T) {
	wav := minimalWAV()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx, _ := strconv.Atoi(r.URL.Query().Get("i"))
		body := append([]byte(nil), wav...)
		body[len(body)-1] = byte(idx + 1)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	lib := filepath.Join(t.TempDir(), "library")
	const workers = 8
	start := make(chan struct{})
	results := make([]Result, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = Publish(context.Background(), engine, Request{
				RequestID: fmt.Sprintf("req-diff-%d", i),
				Artist:    "Artist", Album: "Album", Title: "Song", Track: 1,
				Library: lib, SourceURL: fmt.Sprintf("%s/?i=%d", srv.URL, i), Now: time.Now(),
			})
		}()
	}
	close(start)
	wg.Wait()
	winners := 0
	winner := -1
	for i, err := range errs {
		if err == nil {
			winners++
			winner = i
			continue
		}
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("worker %d failed unexpectedly: %v", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners=%d errs=%v, want exactly one", winners, errs)
	}
	dest := filepath.Join(lib, "Artist", "Album", "01 Song.wav")
	body, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if got := hex.EncodeToString(sum[:]); got != results[winner].SHA256 {
		t.Fatalf("destination bytes=%s do not match winner %s", got, results[winner].SHA256)
	}
	entries, err := os.ReadDir(filepath.Dir(dest))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".musicops-") {
			t.Fatalf("temporary publish file left behind: %s", entry.Name())
		}
	}
}
