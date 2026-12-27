package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/searchdecision"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestAppleMusicChartJPAlbumQueuesPerTrackAndRoutesQobuzAppleStreaming(t *testing.T) {
	var mu sync.Mutex
	var trackLookups []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/jp/music/most-played/100/albums.json":
			_, _ = io.WriteString(w, `{"feed":{"results":[
				{"id":"8001","name":"Attitude","artistName":"Mrs. GREEN APPLE"}
			]}}`)
		case "/lookup":
			if r.URL.Query().Get("entity") != "song" {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			trackLookups = append(trackLookups, r.URL.Query().Get("country")+":"+r.URL.Query().Get("id"))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"resultCount":3,"results":[
				{"wrapperType":"collection","collectionType":"album","collectionId":8001,"collectionName":"Attitude","artistName":"Mrs. GREEN APPLE"},
				{"wrapperType":"track","trackId":11,"trackName":"青と夏","artistName":"Mrs. GREEN APPLE","collectionId":8001,"collectionName":"Attitude","trackTimeMillis":245000},
				{"wrapperType":"track","trackId":12,"trackName":"ケセラセラ","artistName":"Mrs. GREEN APPLE","collectionId":8001,"collectionName":"Attitude","trackTimeMillis":261000}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	previousAlbums := appleMusicChartBaseURL
	previousSongs := appleMusicChartsBase
	previousLookup := appleMusicChartsLookupBase
	appleMusicChartBaseURL = server.URL
	appleMusicChartsBase = server.URL
	appleMusicChartsLookupBase = ""
	t.Cleanup(func() {
		appleMusicChartBaseURL = previousAlbums
		appleMusicChartsBase = previousSongs
		appleMusicChartsLookupBase = previousLookup
	})

	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "jp", "period": "daily", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save chart sub: %d %s", rec.Code, rec.Body.String())
	}
	rec, run := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"playlist_id": "applemusic-charts-jp-daily",
	})
	if rec.Code != http.StatusOK || run["queued"] != float64(1) || run["album_count"] != float64(1) {
		t.Fatalf("run chart sub: %d %+v", rec.Code, run)
	}
	mu.Lock()
	lookups := append([]string(nil), trackLookups...)
	mu.Unlock()
	if len(lookups) != 1 || lookups[0] != "jp:8001" {
		t.Fatalf("track lookups=%v", lookups)
	}
	rawIDs, _ := run["job_ids"].([]any)
	if len(rawIDs) != 2 {
		t.Fatalf("expected one job per album track, job_ids=%+v", rawIDs)
	}
	gotTracks := map[string]bool{}
	for _, raw := range rawIDs {
		plan := subscriptionJobPlan(t, application, raw.(string))
		if plan.PlaylistTrack == "" || plan.PlaylistTrack == plan.ExpectedTitle {
			t.Fatalf("chart track plan must carry track title, got %+v", plan)
		}
		if plan.ExpectedTitle != "Attitude" || plan.ExpectedArtist != "Mrs. GREEN APPLE" {
			t.Fatalf("unexpected album/artist in plan: %+v", plan)
		}
		if !plan.TrackOnly || !plan.Identity.IdentityConfirmed || !plan.Identity.TracklistVerified || plan.Identity.Source != appleMusicChartsPlatform {
			t.Fatalf("chart track plan missing confirmed identity: %+v", plan)
		}
		if !strings.HasPrefix(plan.Identity.SubjectID, "applemusic:track:8001:") || !workflow.ValidID(plan.Identity.SubjectID) {
			t.Fatalf("unexpected or invalid track subject: %q", plan.Identity.SubjectID)
		}
		if err := workflow.ValidateEvidenceInput(plan.evidence()); err != nil {
			t.Fatalf("chart track identity evidence rejected by workflow: %v", err)
		}
		if !strings.Contains(plan.Query, plan.PlaylistTrack) {
			t.Fatalf("query %q must search track title %q", plan.Query, plan.PlaylistTrack)
		}
		gotTracks[plan.PlaylistTrack] = true
		candidate := streamSong{Name: plan.PlaylistTrack, Artist: plan.ExpectedArtist, Album: plan.ExpectedTitle, Duration: plan.ExpectedDuration}
		if _, ok := streamCandidateScore(plan, candidate); !ok {
			t.Fatalf("track plan rejected matching Qobuz/AM/streaming candidate: %+v", plan)
		}
		if !shouldPublishPlaylistStream(plan, "/tmp/incoming/track.flac") {
			t.Fatal("track plan must be publishable after streaming fallback")
		}
		// AM 账号地区无版权/失败时四个站点均禁用，仍必须进入流媒体回退。
		sites := make([]searchdecision.SiteReport, 0, len(searchdecision.TrackerSites))
		for _, site := range searchdecision.TrackerSites {
			sites = append(sites, searchdecision.SiteReport{Site: site, Status: "DISABLED", ExpectedTitle: plan.ExpectedTitle})
		}
		decision, err := searchdecision.Decide(searchdecision.Report{
			Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true,
			QobuzPriorityHit: false, GamdlPriorityHit: false, Query: plan.Query, Sites: sites,
		})
		if err != nil || decision.Action != searchdecision.ActionFallback {
			t.Fatalf("AM failure did not fall back to streaming: %+v err=%v", decision, err)
		}
	}
	if !gotTracks["青と夏"] || !gotTracks["ケセラセラ"] {
		t.Fatalf("queued tracks=%v", gotTracks)
	}
}

func TestAppleMusicChartTrackLookupIsolatesAlbumsWithoutTruncation(t *testing.T) {
	var mu sync.Mutex
	lookupIDs := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/lookup" || r.URL.Query().Get("entity") != "song" {
			http.NotFound(w, r)
			return
		}
		id := r.URL.Query().Get("id")
		mu.Lock()
		lookupIDs = append(lookupIDs, id)
		mu.Unlock()
		if strings.Contains(id, ",") {
			t.Errorf("track lookup must query one album at a time, got id=%q", id)
			http.Error(w, "too many ids", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"resultCount":3,"results":[
			{"wrapperType":"collection","collectionType":"album","collectionId":`+id+`,"collectionName":"Album `+id+`","artistName":"Artist"},
			{"wrapperType":"track","trackId":1,"trackName":"曲A","artistName":"Artist","collectionId":`+id+`,"collectionName":"Album `+id+`","trackTimeMillis":200000},
			{"wrapperType":"track","trackId":2,"trackName":"曲B","artistName":"Artist","collectionId":`+id+`,"collectionName":"Album `+id+`","trackTimeMillis":210000}
		]}`)
	}))
	defer server.Close()
	previousLookup := appleMusicChartsLookupBase
	appleMusicChartsLookupBase = server.URL
	t.Cleanup(func() { appleMusicChartsLookupBase = previousLookup })

	albums := attachAppleMusicChartAlbumTracks(context.Background(), "jp", []appleMusicChartAlbum{
		{ID: "8001", Name: "Album 8001", Artist: "Artist"},
		{ID: "8002", Name: "Album 8002", Artist: "Artist"},
	})
	if len(albums) != 2 || len(albums[0].Tracks) != 2 || len(albums[1].Tracks) != 2 {
		t.Fatalf("tracks were truncated across albums: %+v", albums)
	}
	if albums[0].Tracks[0].Name != "曲A" || albums[1].Tracks[1].Name != "曲B" {
		t.Fatalf("unexpected tracks: %+v", albums)
	}
	mu.Lock()
	ids := append([]string(nil), lookupIDs...)
	mu.Unlock()
	sort.Strings(ids)
	if strings.Join(ids, ",") != "8001,8002" {
		t.Fatalf("track lookups=%v", ids)
	}
}

func TestQobuzAndStreamingSearchQueriesNormalizeJapanese(t *testing.T) {
	plan := SearchPlan{
		Query:          "Ｍｒｓ． ＧＲＥＥＮ ＡＰＰＬＥ ｹｾﾗｾﾗ",
		ExpectedTitle:  "Attitude",
		ExpectedArtist: "Ｍｒｓ． ＧＲＥＥＮ ＡＰＰＬＥ",
		PlaylistTrack:  "ｹｾﾗｾﾗ",
	}
	for name, queries := range map[string][]string{
		"qobuz":     qobuzSearchQueries(plan),
		"streaming": streamingSearchQueries(plan),
	} {
		if !slices.Contains(queries, "ケセラセラ") {
			t.Fatalf("%s queries must include normalized standalone Japanese title, got %v", name, queries)
		}
		if !slices.Contains(queries, "Mrs. GREEN APPLE ケセラセラ") {
			t.Fatalf("%s queries must include normalized artist+title, got %v", name, queries)
		}
	}
}

func TestCanonicalSourceOrderQobuzThenAppleMusicThenStreaming(t *testing.T) {
	order := downloadpolicy.CanonicalOrder()
	if len(order) < 3 || order[0] != "qobuz" || order[1] != "applemusic" {
		t.Fatalf("canonical order must prefer Qobuz then Apple Music, got %v", order)
	}
	sources := downloadpolicy.DefaultSources()
	for i := range sources {
		if sources[i].Name == "qobuz" {
			sources[i].Enabled = true
		}
	}
	steps, err := downloadpolicy.PlanOrdered(sources, order, downloadpolicy.Track{SourceKnown: true})
	if err != nil || len(steps) < 3 || steps[0].Name != "qobuz" || steps[1].Name != "applemusic" || steps[2].Name == "qobuz" || steps[2].Name == "applemusic" {
		t.Fatalf("enabled fallback steps=%+v err=%v", steps, err)
	}
}
