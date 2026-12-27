package musicservers

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func assertSubsonicAuth(t *testing.T, r *http.Request, password string) {
	t.Helper()
	if err := r.ParseForm(); err != nil {
		t.Errorf("%s: parse form: %v", r.URL.Path, err)
		return
	}
	q := r.Form
	if q.Get("u") != "alice" || q.Get("v") != "1.16.1" || q.Get("c") != "MusicOps" || q.Get("f") != "json" {
		t.Errorf("%s: unexpected subsonic params: %v", r.URL.Path, q)
	}
	salt := q.Get("s")
	if len(salt) != 32 {
		t.Errorf("%s: salt = %q (len %d), want 32", r.URL.Path, salt, len(salt))
		return
	}
	sum := md5.Sum([]byte(password + salt))
	if want := hex.EncodeToString(sum[:]); q.Get("t") != want {
		t.Errorf("%s: token = %q, want %q", r.URL.Path, q.Get("t"), want)
	}
}

func TestNavidromeSyncPlaylistCreatesAndUpdates(t *testing.T) {
	const password = "hunter2"
	var mu sync.Mutex
	created := false
	currentName := ""
	var entries []map[string]any
	createCalls, updateCalls, getPlaylistCalls := 0, 0, 0
	var createdSongIDs, updateAdded []string
	var updateRemoved []string
	var updatePlaylistID string

	songs := map[string]map[string]any{
		"Song One": {"id": "s1", "title": "Song One", "artist": "Artist One", "album": "Album"},
		"Song Two": {"id": "s2", "title": "Song Two", "artist": "Artist Two", "album": "Album"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertSubsonicAuth(t, r, password)
		w.Header().Set("Content-Type", "application/json")
		q := r.Form
		switch r.URL.Path {
		case "/rest/getPlaylists":
			mu.Lock()
			defer mu.Unlock()
			playlists := []map[string]any{}
			if created {
				playlists = append(playlists, map[string]any{"id": "pl-1", "name": currentName})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlists": map[string]any{"playlist": playlists},
			}})
		case "/rest/search3":
			query := q.Get("query")
			list := []map[string]any{}
			for title, song := range songs {
				if strings.Contains(query, title) {
					list = append(list, song)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "searchResult3": map[string]any{"song": list},
			}})
		case "/rest/createPlaylist":
			if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				t.Errorf("createPlaylist must use POST form, got method=%s content-type=%q", r.Method, r.Header.Get("Content-Type"))
			}
			mu.Lock()
			createCalls++
			created = true
			currentName = q.Get("name")
			createdSongIDs = append([]string(nil), q["songId"]...)
			entries = nil
			for _, id := range q["songId"] {
				for _, song := range songs {
					if song["id"] == id {
						entries = append(entries, song)
					}
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		case "/rest/getPlaylist":
			mu.Lock()
			getPlaylistCalls++
			mu.Unlock()
			payloadEntries := []map[string]any{}
			mu.Lock()
			payloadEntries = append(payloadEntries, entries...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlist": map[string]any{"id": q.Get("id"), "entry": payloadEntries},
			}})
		case "/rest/updatePlaylist":
			if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				t.Errorf("updatePlaylist must use POST form, got method=%s content-type=%q", r.Method, r.Header.Get("Content-Type"))
			}
			mu.Lock()
			updateCalls++
			updatePlaylistID = q.Get("playlistId")
			updateRemoved = append([]string(nil), q["songIndexToRemove"]...)
			updateAdded = append([]string(nil), q["songIdToAdd"]...)
			entries = nil
			for _, id := range q["songIdToAdd"] {
				for _, song := range songs {
					if song["id"] == id {
						entries = append(entries, song)
					}
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tracks := []PlaylistTrack{
		{Artist: "Artist One", Title: "Song One", Album: "Album"},
		{Artist: "Artist Two", Title: "Song Two", Album: "Album"},
	}
	if err := NavidromeSyncPlaylist(context.Background(), server.URL, "alice", password, "Mix", tracks); err != nil {
		t.Fatalf("create sync: %v", err)
	}
	if createCalls != 1 || currentName != "Mix" || strings.Join(createdSongIDs, ",") != "s1,s2" {
		t.Fatalf("createCalls=%d name=%q songs=%v", createCalls, currentName, createdSongIDs)
	}
	// 相同顺序再次同步应是 no-op。
	if err := NavidromeSyncPlaylist(context.Background(), server.URL, "alice", password, "Mix", tracks); err != nil {
		t.Fatalf("idempotent sync: %v", err)
	}
	if updateCalls != 0 {
		t.Fatalf("identical playlist triggered update %d times", updateCalls)
	}
	// 顺序变化时调用 updatePlaylist 清空旧索引并按新顺序加入。
	if err := NavidromeSyncPlaylist(context.Background(), server.URL, "alice", password, "Mix", []PlaylistTrack{tracks[1], tracks[0]}); err != nil {
		t.Fatalf("reorder sync: %v", err)
	}
	if updateCalls != 1 || updatePlaylistID != "pl-1" || strings.Join(updateRemoved, ",") != "0,1" || strings.Join(updateAdded, ",") != "s2,s1" {
		t.Fatalf("updateCalls=%d id=%q removed=%v added=%v", updateCalls, updatePlaylistID, updateRemoved, updateAdded)
	}
	if getPlaylistCalls < 2 {
		t.Fatalf("getPlaylistCalls=%d", getPlaylistCalls)
	}
}

func TestNavidromeSyncPlaylistRequiresCredentials(t *testing.T) {
	if err := NavidromeSyncPlaylist(context.Background(), "http://127.0.0.1:9", "alice", "", "Mix", nil); err == nil {
		t.Fatal("missing password should fail before any request")
	}
	if err := NavidromeSyncPlaylist(context.Background(), "http://127.0.0.1:9", "", "pw", "Mix", nil); err == nil {
		t.Fatal("missing username should fail before any request")
	}
}

func TestPlexSyncPlaylistCreatesUpdatesAndIsIdempotent(t *testing.T) {
	const token = "secret-token"
	var mu sync.Mutex
	created := false
	items := []string{}
	createCalls, putCalls, deleteCalls := 0, 0, 0
	putURIs := []string{}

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
			if !created {
				_, _ = w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
				return
			}
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Playlist ratingKey="42" title="Mix"/></MediaContainer>`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlists":
			createCalls++
			if r.URL.Query().Get("type") != "audio" || r.URL.Query().Get("title") != "Mix" {
				t.Errorf("create query = %s", r.URL.RawQuery)
			}
			created = true
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Playlist ratingKey="42" title="Mix"/></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/library/search":
			query := r.URL.Query().Get("query")
			key, title, artist := "", "", ""
			switch {
			case strings.Contains(query, "Song One"):
				key, title, artist = "101", "Song One", "Artist One"
			case strings.Contains(query, "Song Two"):
				key, title, artist = "102", "Song Two", "Artist Two"
			}
			if key == "" {
				_, _ = w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
				return
			}
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Track ratingKey="` + key + `" title="` + title + `" grandparentTitle="` + artist + `"/></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlists/42/items":
			var xmlItems strings.Builder
			for _, key := range items {
				xmlItems.WriteString(`<Track ratingKey="` + key + `" playlistItemID="item-` + key + `"/>`)
			}
			_, _ = w.Write([]byte(`<MediaContainer>` + xmlItems.String() + `</MediaContainer>`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/playlists/42/items/"):
			deleteCalls++
			itemID := strings.TrimPrefix(r.URL.Path, "/playlists/42/items/item-")
			kept := items[:0]
			for _, key := range items {
				if key != itemID {
					kept = append(kept, key)
				}
			}
			items = kept
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/playlists/42/items":
			putCalls++
			uri := r.URL.Query().Get("uri")
			putURIs = append(putURIs, uri)
			parts := strings.Split(uri, "/")
			items = append(items, parts[len(parts)-1])
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected Plex request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tracks := []PlaylistTrack{
		{Artist: "Artist One", Title: "Song One", Album: "Album"},
		{Artist: "Artist Two", Title: "Song Two", Album: "Album"},
	}
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "Mix", tracks); err != nil {
		t.Fatalf("create sync: %v", err)
	}
	if createCalls != 1 || putCalls != 2 || deleteCalls != 0 {
		t.Fatalf("create=%d put=%d delete=%d", createCalls, putCalls, deleteCalls)
	}
	if len(putURIs) != 2 || !strings.Contains(putURIs[0], "machine-1") || !strings.HasSuffix(putURIs[0], "/101") || !strings.HasSuffix(putURIs[1], "/102") {
		t.Fatalf("uris=%v", putURIs)
	}
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "Mix", tracks); err != nil {
		t.Fatalf("idempotent sync: %v", err)
	}
	if putCalls != 2 || deleteCalls != 0 {
		t.Fatalf("identical playlist triggered writes: put=%d delete=%d", putCalls, deleteCalls)
	}
	putURIs = nil
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "Mix", []PlaylistTrack{tracks[1], tracks[0]}); err != nil {
		t.Fatalf("reorder sync: %v", err)
	}
	if deleteCalls != 2 || putCalls != 4 || len(putURIs) != 2 || !strings.HasSuffix(putURIs[0], "/102") || !strings.HasSuffix(putURIs[1], "/101") {
		t.Fatalf("reorder delete=%d put=%d uris=%v", deleteCalls, putCalls, putURIs)
	}
}

func TestPlexSyncPlaylistRequiresToken(t *testing.T) {
	if err := PlexSyncPlaylist(context.Background(), "http://127.0.0.1:9", "", "Mix", nil); err == nil {
		t.Fatal("missing token should fail before any request")
	}
}
