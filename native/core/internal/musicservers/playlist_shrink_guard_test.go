package musicservers

// 截断保护回归测试：当按名匹配大幅退化（远端扫库中、检索抖动等）时，
// 同步绝不能把一份显著缩水的列表整体重写到远端，截断已有完整歌单。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestPlexSyncPlaylistSkipsDegradedShrink(t *testing.T) {
	const token = "secret-token"
	var mu sync.Mutex
	items := []string{"201", "202", "203", "204", "205", "206", "207", "208", "209", "210"}
	deleteCalls, putCalls := 0, 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != token {
			t.Errorf("missing token on %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/xml")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_, _ = w.Write([]byte(`<MediaContainer machineIdentifier="machine-1"/>`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlists":
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Playlist ratingKey="42" title="Mix"/></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/library/search":
			// 远端扫库中：绝大多数曲目检索不到。
			if strings.Contains(r.URL.Query().Get("query"), "Song One") {
				_, _ = w.Write([]byte(`<MediaContainer size="1"><Track ratingKey="201" title="Song One" grandparentTitle="Artist One"/></MediaContainer>`))
				return
			}
			_, _ = w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlists/42/items":
			var xmlItems strings.Builder
			for _, key := range items {
				xmlItems.WriteString(`<Track ratingKey="` + key + `" playlistItemID="item-` + key + `"/>`)
			}
			_, _ = w.Write([]byte(`<MediaContainer>` + xmlItems.String() + `</MediaContainer>`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/playlists/42/items/"):
			deleteCalls++
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/playlists/42/items":
			putCalls++
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected Plex request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tracks := make([]PlaylistTrack, 0, 10)
	tracks = append(tracks, PlaylistTrack{Artist: "Artist One", Title: "Song One", Album: "Album"})
	for i := 2; i <= 10; i++ {
		tracks = append(tracks, PlaylistTrack{Artist: "Artist One", Title: "Song Missing", Album: "Album"})
	}
	err := PlexSyncPlaylist(context.Background(), server.URL, token, "Mix", tracks)
	if !errors.Is(err, ErrPlaylistShrink) {
		t.Fatalf("expected ErrPlaylistShrink, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if deleteCalls != 0 || putCalls != 0 {
		t.Fatalf("degraded sync mutated remote: delete=%d put=%d", deleteCalls, putCalls)
	}
	if len(items) != 10 {
		t.Fatalf("remote playlist truncated to %d items", len(items))
	}
}

func TestNavidromeSyncPlaylistSkipsDegradedShrink(t *testing.T) {
	const password = "hunter2"
	var mu sync.Mutex
	entries := []map[string]any{}
	for i := 1; i <= 10; i++ {
		entries = append(entries, map[string]any{
			"id": "s" + string(rune('0'+i%10)), "title": "Song Ten", "artist": "Artist One", "album": "Album",
		})
	}
	// 保持 10 个可区分的 id；首条与传入曲目完全一致，其余标题不同
	entries = nil
	entries = append(entries, map[string]any{"id": "s1", "title": "Song One", "artist": "Artist One", "album": "Album"})
	for i := 1; i < 10; i++ {
		entries = append(entries, map[string]any{
			"id": "s" + strings.Repeat("x", i+1), "title": "Song Ten", "artist": "Artist One", "album": "Album",
		})
	}
	updateCalls := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertSubsonicAuth(t, r, password)
		w.Header().Set("Content-Type", "application/json")
		q := r.Form
		switch r.URL.Path {
		case "/rest/getPlaylists":
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlists": map[string]any{"playlist": []map[string]any{{"id": "pl-1", "name": "Mix"}}},
			}})
		case "/rest/search3":
			// 远端扫库中：仅极少数曲目能被检索到。
			list := []map[string]any{}
			if strings.Contains(q.Get("query"), "Song One") {
				list = append(list, entries[0])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "searchResult3": map[string]any{"song": list},
			}})
		case "/rest/getPlaylist":
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlist": map[string]any{"id": q.Get("id"), "entry": entries},
			}})
		case "/rest/updatePlaylist":
			mu.Lock()
			updateCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tracks := make([]PlaylistTrack, 0, 10)
	tracks = append(tracks, PlaylistTrack{Artist: "Artist One", Title: "Song One", Album: "Album"})
	for i := 2; i <= 10; i++ {
		tracks = append(tracks, PlaylistTrack{Artist: "Artist One", Title: "Song Missing", Album: "Album"})
	}
	err := NavidromeSyncPlaylist(context.Background(), server.URL, "alice", password, "Mix", tracks)
	if !errors.Is(err, ErrPlaylistShrink) {
		t.Fatalf("expected ErrPlaylistShrink, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if updateCalls != 0 {
		t.Fatalf("degraded sync mutated remote: update=%d", updateCalls)
	}
}
