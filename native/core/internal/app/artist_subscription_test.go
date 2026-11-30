package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNeteaseArtistSubscriptionQueuesOnlyNewSongs(t *testing.T) {
	application := newApp(t)
	initial := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/artist/songs" || r.URL.Query().Get("id") != "6452" || r.URL.Query().Get("order") != "time" {
			http.NotFound(w, r)
			return
		}
		extra := ""
		if !initial {
			extra = `,{"id":102,"name":"New","artists":[{"id":6452,"name":"Artist"}],"album":{"id":202,"name":"New Album"},"duration":180000}`
		}
		fmt.Fprint(w, `{"code":200,"songs":[{"id":101,"name":"Old","artists":[{"id":6452,"name":"Artist"}],"album":{"id":201,"name":"Old Album"},"duration":180000},{"id":103,"name":"Other","artists":[{"id":99,"name":"Other"}]}`+extra+`]}`)
	}))
	t.Cleanup(server.Close)
	application.neteaseBases = map[string]string{"api": server.URL}
	post(t, application, "/v1/subscriptions", map[string]any{"artist": "https://music.163.com/#/artist?id=6452", "interval_hours": 6})
	result, err := application.runSubscriptionCheck("netease-artist-6452", true)
	if err != nil || result["queued"] != 0 || result["local_track_count"] != 1 {
		t.Fatalf("baseline=%+v err=%v", result, err)
	}
	initial = false
	result, err = application.runSubscriptionCheck("netease-artist-6452", true)
	if err != nil || result["queued"] != 1 {
		t.Fatalf("check=%+v err=%v", result, err)
	}
	result, err = application.runSubscriptionCheck("netease-artist-6452", true)
	if err != nil || result["queued"] != 0 {
		t.Fatalf("duplicate check=%+v err=%v", result, err)
	}
}
