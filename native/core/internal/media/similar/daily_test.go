package similar

import (
	"fmt"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

func addDailyFixture(t *testing.T, idx *Index, count int, withState bool) []DailyTrack {
	t.Helper()
	states := make([]DailyTrack, 0, count)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("track-%03d", i)
		artist := fmt.Sprintf("artist-%d", i%10)
		album := fmt.Sprintf("album-%d", i/5)
		title := fmt.Sprintf("title-%d", i)
		var embedding sonic.Embedding
		embedding[i%10] = 1
		embedding[10+((i/10)%10)] = 0.5
		var tags sonic.Tags
		tags[i%2] = 1
		idx.Add(id, album, artist, title, &embedding, &tags)
		if withState && i%2 == 0 {
			weight := 1.0 + float64(i%5)
			days := 30.0 + float64(i%60)
			states = append(states, DailyTrack{
				ID: id, Weight: weight, Plays: i % 5, DaysSincePlay: &days,
			})
		}
	}
	return states
}

func TestDailyMixDeterministicAndDiverse(t *testing.T) {
	idx := NewIndex()
	states := addDailyFixture(t, idx, 60, true)
	rec := NewRecommendationIndex(idx)

	ids, fresh, ok := rec.DailyMix(states, "user", "2026-12-18", 1)
	if !ok || len(ids) < 10 || len(ids) > MixSize {
		t.Fatalf("unexpected mix: ok=%v len=%d fresh=%d", ok, len(ids), len(fresh))
	}
	again, freshAgain, okAgain := rec.DailyMix(states, "user", "2026-12-18", 1)
	if !okAgain || len(ids) != len(again) || fmt.Sprint(fresh) != fmt.Sprint(freshAgain) {
		t.Fatalf("daily mix must be deterministic")
	}
	for i := range ids {
		if ids[i] != again[i] {
			t.Fatalf("order changed at %d: %s != %s", i, ids[i], again[i])
		}
	}

	seen := map[string]bool{}
	artistCount := map[string]int{}
	albumCount := map[string]int{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate track %s", id)
		}
		seen[id] = true
	}
	for _, id := range fresh {
		if !seen[id] {
			t.Fatalf("fresh track %s missing from mix", id)
		}
	}
	// 验证同艺人/同专辑不超过 2 首（从索引直接读取身份）。
	rec.EachTrack(func(identity TrackIdentity, _ SoundTrack) {
		if seen[identity.ID] {
			artistCount[identity.Artist]++
			albumCount[identity.Album]++
		}
	})
	for artist, n := range artistCount {
		if n > 2 {
			t.Fatalf("artist %s repeated %d times", artist, n)
		}
	}
	for album, n := range albumCount {
		if n > 2 {
			t.Fatalf("album %s repeated %d times", album, n)
		}
	}

	other, _, okOther := rec.DailyMix(states, "user", "2026-12-18", 2)
	if !okOther || fmt.Sprint(ids) == fmt.Sprint(other) {
		t.Fatalf("different generation should change ordering")
	}
}

func TestDailyMixColdStartUsesGenres(t *testing.T) {
	idx := NewIndex()
	addDailyFixture(t, idx, 40, false)
	rec := NewRecommendationIndex(idx)
	ids, fresh, ok := rec.DailyMix(nil, "user", "2026-12-18", 1)
	if !ok || len(ids) == 0 || len(ids) != len(fresh) {
		t.Fatalf("cold start mix unexpected: ok=%v len=%d fresh=%d", ok, len(ids), len(fresh))
	}
}

func TestDailyMixInsufficientTracks(t *testing.T) {
	idx := NewIndex()
	addDailyFixture(t, idx, 5, true)
	rec := NewRecommendationIndex(idx)
	if ids, fresh, ok := rec.DailyMix(nil, "user", "2026-12-18", 1); ok || ids != nil || fresh != nil {
		t.Fatalf("expected no mix when fewer than 10 tracks, got ok=%v ids=%v", ok, ids)
	}
}
