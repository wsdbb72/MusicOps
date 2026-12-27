package musicservers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPlaylistSyncProtectsExistingWhenZeroMatches(t *testing.T) {
	var plexDeletes atomic.Int32
	plex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/playlists":
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Playlist ratingKey="42" title="Favorites"/></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/library/search":
			_, _ = w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlists/42/items":
			_, _ = w.Write([]byte(`<MediaContainer><Track ratingKey="101" playlistItemID="item-101"/></MediaContainer>`))
		case r.Method == http.MethodDelete:
			plexDeletes.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer plex.Close()

	tracks := []PlaylistTrack{{Artist: "Jay Chou", Title: "晴天"}}
	err := PlexSyncPlaylist(context.Background(), plex.URL, "token-1", "Favorites", tracks)
	if !errors.Is(err, ErrPlaylistMatchEmpty) {
		t.Fatalf("Plex expected ErrPlaylistMatchEmpty, got %v", err)
	}
	if plexDeletes.Load() != 0 {
		t.Fatalf("Plex deleted %d items despite zero matches", plexDeletes.Load())
	}

	var navUpdates atomic.Int32
	nav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/getPlaylists":
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlists": map[string]any{"playlist": []map[string]any{{"id": "pl-1", "name": "Favorites"}}},
			}})
		case "/rest/search3":
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "searchResult3": map[string]any{"song": []map[string]any{}},
			}})
		case "/rest/updatePlaylist":
			navUpdates.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer nav.Close()

	err = NavidromeSyncPlaylist(context.Background(), nav.URL, "alice", "pw", "Favorites", tracks)
	if !errors.Is(err, ErrPlaylistMatchEmpty) {
		t.Fatalf("Navidrome expected ErrPlaylistMatchEmpty, got %v", err)
	}
	if navUpdates.Load() != 0 {
		t.Fatalf("Navidrome called updatePlaylist %d times despite zero matches", navUpdates.Load())
	}
}

func TestNavidromeSyncPlaylistPostFormHandlesLargePlaylistAndNormalizedMatch(t *testing.T) {
	const count = 260
	var postCount atomic.Int32
	var receivedSongs int
	var rawQueryLen int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/rest/getPlaylists":
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlists": map[string]any{"playlist": []map[string]any{}},
			}})
		case "/rest/search3":
			q := r.Form.Get("query")
			var idx int
			_, _ = fmt.Sscanf(q, "周杰伦 晴天 %d", &idx)
			// 返回繁体/英文别名艺人 + 全角标点标题，验证 textnorm.Fold + artistnorm.Same 匹配。
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok",
				"searchResult3": map[string]any{"song": []map[string]any{{
					"id":     fmt.Sprintf("song-%d", idx),
					"title":  fmt.Sprintf("晴天　%d", idx),
					"artist": "Jay Chou",
					"album":  "葉惠美",
				}}},
			}})
		case "/rest/createPlaylist":
			if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				t.Errorf("expected POST form, got %s %q", r.Method, r.Header.Get("Content-Type"))
			}
			rawQueryLen = len(r.URL.RawQuery)
			postCount.Add(1)
			receivedSongs = len(r.PostForm["songId"])
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tracks := make([]PlaylistTrack, 0, count)
	for i := 1; i <= count; i++ {
		tracks = append(tracks, PlaylistTrack{
			Artist: "周杰伦",
			Title:  fmt.Sprintf("晴天 %d", i),
			Album:  "叶惠美",
		})
	}
	if err := NavidromeSyncPlaylist(context.Background(), server.URL, "alice", "secret", "Large Mix", tracks); err != nil {
		t.Fatalf("large sync failed: %v", err)
	}
	if postCount.Load() != 1 || receivedSongs != count || rawQueryLen != 0 {
		t.Fatalf("postCount=%d receivedSongs=%d rawQueryLen=%d", postCount.Load(), receivedSongs, rawQueryLen)
	}
}
