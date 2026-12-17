package app

// 歌单草稿：对一组曲库相对路径保序去重、解析时长并汇总，任一路径缺失或不可解析
// 时整次拒绝。只读，不创建歌单、不修改文件。

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/playlist"
)

const mediaPlaylistDraftMaxPaths = 200

// mediaPlaylistDraft is POST /v1/media/playlists/draft.
func (a *App) mediaPlaylistDraft(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		ID    string   `json:"id"`
		Title string   `json:"title"`
		Note  string   `json:"note"`
		Paths []string `json:"paths"`
	}
	if err := decodeLimit(r, &body, 2<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if len(body.Paths) == 0 || len(body.Paths) > mediaPlaylistDraftMaxPaths {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "paths 需要 1 到 200 项"})
		return
	}
	if len([]rune(body.Title)) > 500 || len([]rune(body.Note)) > 2000 || len(body.ID) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "id、title 或 note 过长"})
		return
	}
	normalized := make([]string, 0, len(body.Paths))
	for _, raw := range body.Paths {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if strings.ContainsRune(value, 0) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "文件路径非法"})
			return
		}
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(value)))
		if filepath.IsAbs(filepath.FromSlash(clean)) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "文件路径必须是曲库内的相对路径"})
			return
		}
		normalized = append(normalized, clean)
	}
	if len(normalized) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "paths 不能为空"})
		return
	}
	durations := make(map[string]float64, len(normalized))
	unavailable := []string{}
	seen := make(map[string]bool, len(normalized))
	for _, rel := range normalized {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		full, err := a.resolveLibraryRelative(rel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				unavailable = append(unavailable, rel)
				continue
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": rel + ": " + err.Error()})
			return
		}
		observation, parseErr := parser.ParseAudioFile(full)
		if parseErr != nil {
			unavailable = append(unavailable, rel)
			continue
		}
		durations[rel] = observation.DurationSeconds
	}
	if len(unavailable) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok": false, "code": "TRACK_UNAVAILABLE",
			"error":       "曲目不存在或不可读取：" + strings.Join(unavailable, "、"),
			"unavailable": unavailable,
		})
		return
	}
	draft, err := playlist.Build(body.ID, strings.TrimSpace(body.Title), strings.TrimSpace(body.Note), normalized, func(path string) (float64, bool) {
		seconds, ok := durations[path]
		return seconds, ok
	})
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "TRACK_UNAVAILABLE", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "draft": draft})
}
