package musicservers

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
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
			q := r.URL.Query()
			if q.Get("type") != "audio" || q.Get("title") != "Mix" || q.Get("smart") != "0" {
				t.Errorf("create query = %s", r.URL.RawQuery)
			}
			uri := q.Get("uri")
			if uri == "" {
				// 模拟真实 Plex：POST /playlists 缺少 uri 时返回 400 Bad Request。
				http.Error(w, "Bad Request", http.StatusBadRequest)
				return
			}
			if !strings.HasPrefix(uri, "server://machine-1/com.plexapp.plugins.library/library/metadata/") {
				t.Errorf("create uri = %q", uri)
			}
			parts := strings.Split(uri, "/")
			items = append(items, strings.Split(parts[len(parts)-1], ",")...)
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
	if createCalls != 1 || putCalls != 1 || deleteCalls != 0 {
		t.Fatalf("create=%d put=%d delete=%d (want create=1 put=1 delete=0)", createCalls, putCalls, deleteCalls)
	}
	if len(putURIs) != 1 || !strings.Contains(putURIs[0], "machine-1") || !strings.HasSuffix(putURIs[0], "/102") {
		t.Fatalf("uris=%v", putURIs)
	}
	if len(items) != 2 || items[0] != "101" || items[1] != "102" {
		t.Fatalf("items after create=%v, want [101 102]", items)
	}
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "Mix", tracks); err != nil {
		t.Fatalf("idempotent sync: %v", err)
	}
	if putCalls != 1 || deleteCalls != 0 {
		t.Fatalf("identical playlist triggered writes: put=%d delete=%d", putCalls, deleteCalls)
	}
	putURIs = nil
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "Mix", []PlaylistTrack{tracks[1], tracks[0]}); err != nil {
		t.Fatalf("reorder sync: %v", err)
	}
	if deleteCalls != 2 || putCalls != 3 || len(putURIs) != 2 || !strings.HasSuffix(putURIs[0], "/102") || !strings.HasSuffix(putURIs[1], "/101") {
		t.Fatalf("reorder delete=%d put=%d uris=%v", deleteCalls, putCalls, putURIs)
	}
}

func TestPlexSyncPlaylistCreateContractAndEdgeCases(t *testing.T) {
	const token = "secret-token"
	var mu sync.Mutex
	var createRawQuery string
	var createdItems []string
	createCalls := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			// 模拟根路径不可用，验证回退到 /identity。
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/identity":
			_, _ = w.Write([]byte(`<MediaContainer machineIdentifier="id-fallback-99"/>`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlists":
			_, _ = w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/library/search":
			q := r.URL.Query().Get("query")
			if strings.Contains(q, "Missing") {
				_, _ = w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
				return
			}
			// 从 "Artist Track N" 提取编号 N 作为 ratingKey。
			fields := strings.Fields(q)
			num := fields[len(fields)-1]
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Track ratingKey="` + num + `" title="Track ` + num + `" grandparentTitle="Artist"/></MediaContainer>`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlists":
			createCalls++
			createRawQuery = r.URL.RawQuery
			uri := r.URL.Query().Get("uri")
			if uri == "" {
				http.Error(w, "missing uri", http.StatusBadRequest)
				return
			}
			parts := strings.Split(uri, "/")
			createdItems = append(createdItems, strings.Split(parts[len(parts)-1], ",")...)
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Playlist ratingKey="77" title="我的 歌单"/></MediaContainer>`))
		case r.Method == http.MethodPut && r.URL.Path == "/playlists/77/items":
			uri := r.URL.Query().Get("uri")
			parts := strings.Split(uri, "/")
			createdItems = append(createdItems, parts[len(parts)-1])
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected Plex request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// 1. 不存在歌单且传入空曲目：不发起 POST /playlists（避免空 uri 触发 400）。
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "Empty List", nil); err != nil {
		t.Fatalf("empty playlist sync failed: %v", err)
	}
	if createCalls != 0 {
		t.Fatalf("empty tracks should not call POST /playlists, got %d", createCalls)
	}

	// 2. 不存在歌单且 0 首匹配：返回 ErrPlaylistMatchEmpty 且不发起 POST /playlists。
	err := PlexSyncPlaylist(context.Background(), server.URL, token, "Missing List", []PlaylistTrack{
		{Artist: "Artist", Title: "Missing Track"},
	})
	if !errors.Is(err, ErrPlaylistMatchEmpty) {
		t.Fatalf("expected ErrPlaylistMatchEmpty, got %v", err)
	}
	if createCalls != 0 {
		t.Fatalf("zero-match tracks should not call POST /playlists, got %d", createCalls)
	}

	// 3. 大歌单（25 首）建单：POST /playlists 仅携带首曲 uri 保持 query 短小，剩余 24 首按序 PUT。
	tracks := make([]PlaylistTrack, 0, 25)
	for i := 1; i <= 25; i++ {
		tracks = append(tracks, PlaylistTrack{
			Artist: "Artist",
			Title:  "Track " + strconv.Itoa(i),
		})
	}
	if err := PlexSyncPlaylist(context.Background(), server.URL, token, "我的 歌单", tracks); err != nil {
		t.Fatalf("large playlist create failed: %v", err)
	}
	if createCalls != 1 {
		t.Fatalf("createCalls = %d, want 1", createCalls)
	}
	if strings.Contains(createRawQuery, "+") {
		t.Fatalf("create query should percent-encode spaces as %%20, got %q", createRawQuery)
	}
	if !strings.Contains(createRawQuery, "id-fallback-99") {
		t.Fatalf("expected /identity machineIdentifier in create query, got %q", createRawQuery)
	}
	if len(createRawQuery) > 512 {
		t.Fatalf("create query unexpectedly long (%d bytes): %q", len(createRawQuery), createRawQuery)
	}
	if len(createdItems) != 25 || createdItems[0] != "1" || createdItems[24] != "25" {
		t.Fatalf("createdItems = %v, want 1..25 in order", createdItems)
	}
}

func TestPlexSyncPlaylistRequiresToken(t *testing.T) {
	if err := PlexSyncPlaylist(context.Background(), "http://127.0.0.1:9", "", "Mix", nil); err == nil {
		t.Fatal("missing token should fail before any request")
	}
}
