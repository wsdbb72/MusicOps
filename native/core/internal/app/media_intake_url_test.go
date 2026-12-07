package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIntakeURLPlaylistUsesConfiguredPlaylistBaseInsteadOfRawURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200,
			"playlist": map[string]any{
				"id":         590536461,
				"name":       "测试歌单",
				"trackCount": 1,
				"tracks": []any{
					map[string]any{
						"id":   1001,
						"name": "测试歌曲",
						"ar":   []any{map[string]any{"name": "测试歌手"}},
						"al":   map[string]any{"name": "测试专辑"},
					},
				},
				"trackIds": []any{map[string]any{"id": 1001}},
			},
		})
	}))
	defer server.Close()

	application := newApp(t)
	application.playlistBases = map[string]string{"netease": server.URL}

	rawURL := "https://music.163.com/playlist?id=590536461&uct2=U2FsdGVkX19xJxlhl/4g44wpkUIwKK+R8htUYshBHz4="
	resp := post(t, application, "/v1/intake/url", map[string]any{
		"url":            rawURL,
		"subscribe":      false,
		"complete_album": false,
	})
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got: %#v", resp)
	}
	if resp["playlist_id"] != "netease-590536461" {
		t.Fatalf("expected playlist_id netease-590536461, got: %#v", resp["playlist_id"])
	}
}
