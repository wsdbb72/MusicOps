package releaseidentity

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestCatalogueCacheHitStillRejectsConflictingRelease(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	query := Query{Title: "Song A", Artists: []string{"Artist A"}, Album: "Album A", Duration: 200, HasDuration: true}
	obsA := &Observation{
		Source:            "fixture",
		Kind:              "catalog",
		ReleaseID:         "rel-a",
		Album:             "Album A",
		Artists:           []string{"Artist A"},
		TracklistComplete: true,
		Tracks:            []Track{{Title: "Song A", Artists: []string{"Artist A"}, Duration: 200, HasDuration: true}},
	}
	cat := New(engine, 10, time.Hour)
	first, _, err := cat.Resolve(now, []Item{{Query: query, Observation: obsA}})
	if err != nil || len(first) != 1 || first[0].Status != "confirmed" || first[0].ReleaseID != "rel-a" {
		t.Fatalf("first resolve=%+v err=%v", first, err)
	}

	// 同组键再次识别但给出了不同的发行 ID，不得复用旧 ReleaseID 误确认。
	obsB := &Observation{
		Source:            "fixture",
		Kind:              "catalog",
		ReleaseID:         "rel-b",
		Album:             "Album A",
		Artists:           []string{"Artist A"},
		TracklistComplete: true,
		Tracks:            []Track{{Title: "Song A", Artists: []string{"Artist A"}, Duration: 200, HasDuration: true}},
	}
	second, _, err := cat.Resolve(now.Add(time.Minute), []Item{{Query: query, Observation: obsB}})
	if err != nil || len(second) != 1 {
		t.Fatalf("second resolve=%+v err=%v", second, err)
	}
	if second[0].Status != "conflict" || second[0].IdentityConfirmed {
		t.Fatalf("expected conflict on mismatched release id, got %+v", second[0])
	}
}

func TestCatalogueConcurrentCacheWriteDoesNotError(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	query := Query{Title: "Song C", Artists: []string{"Artist C"}, Album: "Album C", Duration: 200, HasDuration: true}
	obs := &Observation{
		Source:            "fixture",
		Kind:              "catalog",
		ReleaseID:         "rel-c",
		Album:             "Album C",
		Artists:           []string{"Artist C"},
		TracklistComplete: true,
		Tracks:            []Track{{Title: "Song C", Artists: []string{"Artist C"}, Duration: 200, HasDuration: true}},
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cat := New(engine, 10, time.Hour)
			results, _, resolveErr := cat.Resolve(now, []Item{{Query: query, Observation: obs}})
			if resolveErr != nil {
				errs <- resolveErr
				return
			}
			if len(results) != 1 || results[0].Status != "confirmed" {
				errs <- dataengine.ErrInvalidRequest
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent resolve failed: %v", err)
	}
}
