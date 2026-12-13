package reviewai

import (
	"context"
	"fmt"
	"testing"
)

type stubCompleter struct {
	calls int
}

func (s *stubCompleter) Complete(_ context.Context, _ []byte) ([]byte, error) {
	s.calls++
	return []byte(`{"decision":"review","candidate_id":"","reason":"uncertain"}`), nil
}

func TestCacheEvictsOldestBeyondLimit(t *testing.T) {
	cache := NewCache(1)
	cache.maxEntries = 2
	model := &stubCompleter{}

	req := func(i int) Request {
		return Request{
			ExpectedTitle: fmt.Sprintf("Album %d", i),
			Candidates:    []Candidate{{ID: fmt.Sprintf("c-%d", i), Title: fmt.Sprintf("Album %d", i)}},
		}
	}

	_ = cache.Advise(context.Background(), model, req(1))
	_ = cache.Advise(context.Background(), model, req(2))
	_ = cache.Advise(context.Background(), model, req(3))

	if len(cache.saved) != 2 {
		t.Fatalf("expected cache size 2, got %d", len(cache.saved))
	}
	// req(1) should have been evicted, so calling it again invokes the model.
	res := cache.Advise(context.Background(), model, req(1))
	if res.CacheHit {
		t.Fatal("expected oldest entry to be evicted")
	}
}
