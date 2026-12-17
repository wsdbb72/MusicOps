package app

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

func mediaSimilarTestVector(components ...float32) []float32 {
	vector := make([]float32, sonic.EmbeddingDim)
	copy(vector, components)
	return vector
}

func TestMediaSimilarIndexSelectAndTags(t *testing.T) {
	application := newApp(t)
	tags := make([]float32, sonic.TagCount)
	tags[0] = 0.9
	tags[5] = 0.2
	body := post(t, application, "/v1/media/similar/index", map[string]any{
		"replace": true,
		"tracks": []map[string]any{
			{"id": "a", "album": "al1", "artist": "ar1", "title": "A", "embedding": mediaSimilarTestVector(1, 0, 0), "tags": tags},
			{"id": "b", "album": "al1", "artist": "ar1", "title": "B", "embedding": mediaSimilarTestVector(1, 0.2, 0)},
			{"id": "c", "album": "al2", "artist": "ar2", "title": "C", "embedding": mediaSimilarTestVector(0, 1, 0)},
		},
	})
	if body["ok"] != true || body["count"] != float64(3) {
		t.Fatalf("unexpected index response: %v", body)
	}
	stats := getAuth(t, application, "/v1/media/similar/stats")
	if stats.Code != http.StatusOK {
		t.Fatal(stats.Code, stats.Body.String())
	}
	// index file persisted under state dir
	if _, err := os.Stat(application.mediaSimilarPath()); err != nil {
		t.Fatalf("index file missing: %v", err)
	}

	selected := post(t, application, "/v1/media/similar/select", map[string]any{
		"kind": "track", "id": "a", "omit_start": true, "count": 5, "seed": 42,
	})
	if selected["ok"] != true || selected["found"] != true {
		t.Fatalf("unexpected select response: %v", selected)
	}
	ids, _ := selected["ids"].([]any)
	if len(ids) == 0 || ids[0] != "b" {
		t.Fatalf("expected b first, got %v", ids)
	}

	seeded := post(t, application, "/v1/media/similar/seeded", map[string]any{
		"seeds": []map[string]any{{"type": "track", "id": "a"}}, "count": 5,
	})
	if seeded["ok"] != true || seeded["found"] != true {
		t.Fatalf("unexpected seeded response: %v", seeded)
	}

	tagBody := post(t, application, "/v1/media/similar/tags", map[string]any{
		"mode":       "matches",
		"conditions": []map[string]any{{"key": sonic.TagKeys()[0], "min": 0.5}},
	})
	matches, _ := tagBody["matches"].([]any)
	if len(matches) != 1 {
		t.Fatalf("unexpected tag matches: %v", tagBody)
	}
	if row, _ := matches[0].(map[string]any); row["track_id"] != "a" {
		t.Fatalf("unexpected tag match row: %v", row)
	}

	countsBody := post(t, application, "/v1/media/similar/tags", map[string]any{"mode": "counts", "threshold": 0.5})
	counts, _ := countsBody["counts"].(map[string]any)
	if counts[sonic.TagKeys()[0]] != float64(1) {
		t.Fatalf("unexpected tag counts: %v", countsBody)
	}
}

func TestMediaSimilarDaily(t *testing.T) {
	application := newApp(t)
	tracks := make([]map[string]any, 0, 20)
	for i := 0; i < 20; i++ {
		tracks = append(tracks, map[string]any{
			"id": fmt.Sprintf("t%02d", i), "artist": fmt.Sprintf("a%d", i%10), "album": fmt.Sprintf("al%d", i),
			"title": fmt.Sprintf("T%d", i), "embedding": mediaSimilarTestVector(float32(i%4+1), float32(i%3), 0),
		})
	}
	body := post(t, application, "/v1/media/similar/index", map[string]any{"replace": true, "tracks": tracks})
	if body["ok"] != true {
		t.Fatalf("index failed: %v", body)
	}
	states := []map[string]any{{"id": "t00", "weight": 3, "plays": 5, "days_since_play": 30}}
	daily := post(t, application, "/v1/media/similar/daily", map[string]any{
		"user": "u1", "date": "2026-12-18", "generation": 1, "states": states,
	})
	if daily["ok"] != true || daily["available"] != true {
		t.Fatalf("unexpected daily response: %v", daily)
	}
	ids, _ := daily["ids"].([]any)
	if len(ids) < 10 || len(ids) > 50 {
		t.Fatalf("unexpected daily ids: %v", daily)
	}
	again := post(t, application, "/v1/media/similar/daily", map[string]any{
		"user": "u1", "date": "2026-12-18", "generation": 1, "states": states,
	})
	if fmt.Sprint(again["ids"]) != fmt.Sprint(daily["ids"]) {
		t.Fatalf("daily mix must be deterministic")
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/similar/daily", strings.NewReader(`{"date":"20261218"}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("expected invalid date rejection: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMediaSimilarIncrementalUpsertAndRemove(t *testing.T) {
	application := newApp(t)
	tags := make([]float32, sonic.TagCount)
	tags[0] = 0.9
	body := post(t, application, "/v1/media/similar/index", map[string]any{
		"replace": true,
		"tracks": []map[string]any{
			{"id": "a", "album": "al", "artist": "ar", "title": "A", "embedding": mediaSimilarTestVector(1, 0, 0), "tags": tags},
			{"id": "b", "album": "al", "artist": "ar", "title": "B", "embedding": mediaSimilarTestVector(0, 1, 0)},
		},
	})
	if body["ok"] != true || body["count"] != float64(2) {
		t.Fatalf("unexpected initial index response: %v", body)
	}
	// 仅更新一首，验证原地替换且不重复计数，并清空省略的 tags。
	body = post(t, application, "/v1/media/similar/index", map[string]any{
		"tracks": []map[string]any{
			{"id": "a", "album": "al2", "artist": "ar2", "title": "A2", "embedding": mediaSimilarTestVector(0, 0, 1)},
		},
	})
	if body["ok"] != true || body["count"] != float64(2) || body["upserted"] != float64(1) || body["removed"] != float64(0) {
		t.Fatalf("unexpected incremental response: %v", body)
	}
	if counts := post(t, application, "/v1/media/similar/tags", map[string]any{"mode": "counts", "threshold": 0.5}); counts["ok"] != true {
		t.Fatalf("unexpected counts response: %v", counts)
	} else if m, _ := counts["counts"].(map[string]any); m[sonic.TagKeys()[0]] != float64(0) {
		t.Fatalf("tags should be cleared after upsert without tags: %v", m[sonic.TagKeys()[0]])
	}
	// 删除一首，验证选择接口立即找不到它。
	body = post(t, application, "/v1/media/similar/index", map[string]any{"remove": []string{"b"}})
	if body["ok"] != true || body["count"] != float64(1) || body["removed"] != float64(1) {
		t.Fatalf("unexpected remove response: %v", body)
	}
	selected := post(t, application, "/v1/media/similar/select", map[string]any{"kind": "track", "id": "b", "count": 3})
	if selected["found"] != false {
		t.Fatalf("removed track must not be selectable: %v", selected)
	}
	selected = post(t, application, "/v1/media/similar/select", map[string]any{"kind": "track", "id": "a", "count": 3})
	if selected["found"] != true {
		t.Fatalf("updated track should remain selectable: %v", selected)
	}
}

func TestMediaReplayGainView(t *testing.T) {
	lufs := -10.5
	peak := -1.0
	view := mediaReplayGainView(analysisResultForTest(lufs, peak))
	if view == nil {
		t.Fatal("expected replaygain view")
	}
	gain, _ := view["track_gain_db"].(float64)
	if math.Abs(gain-(-7.5)) > 0.001 {
		t.Fatalf("track_gain_db = %v, want -7.5", gain)
	}
	tp, _ := view["track_peak"].(float64)
	if tp <= 0 || tp >= 1 {
		t.Fatalf("track_peak = %v", tp)
	}
}
