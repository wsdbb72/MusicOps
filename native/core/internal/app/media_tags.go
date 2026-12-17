package app

// 标签差异预览：读取曲库文件当前标签（支持 FLAC/MP3/M4A/APE/OGG/DSF 等格式），
// 与期望字段比较并返回 before/after 差异。只读，不写文件。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser"
)

type mediaTagChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

func mediaDesiredString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s := mediaDesiredString(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "; ")
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func mediaObservationField(observation parser.AudioObservation, field string) (any, bool) {
	switch field {
	case "title":
		return observation.Title, true
	case "artist":
		return observation.Artist, true
	case "album":
		return observation.Album, true
	case "album_artist":
		return observation.AlbumArtist, true
	case "compilation":
		return observation.Compilation, true
	case "medium_title":
		return observation.MediumTitle, true
	case "status":
		return observation.Status, true
	case "date", "year":
		if observation.Year == 0 {
			return "", true
		}
		return strconv.Itoa(observation.Year), true
	case "genre", "genres":
		return strings.Join(observation.Genres, "; "), true
	case "track_number":
		if observation.TrackNumber == 0 {
			return "", true
		}
		return strconv.Itoa(observation.TrackNumber), true
	case "disc_number":
		if observation.DiscNumber == 0 {
			return "", true
		}
		return strconv.Itoa(observation.DiscNumber), true
	case "isrc":
		return observation.ISRC, true
	case "label":
		return observation.Label, true
	case "catalog", "catalog_number":
		return observation.Catalog, true
	case "barcode":
		return observation.Barcode, true
	case "edition":
		return observation.Edition, true
	case "country":
		return observation.Country, true
	case "language":
		return observation.Language, true
	case "script":
		return observation.Script, true
	case "media_type":
		return observation.MediaType, true
	case "work":
		return observation.Work, true
	case "movement_name":
		return observation.MovementName, true
	case "movement_number":
		if observation.MovementNumber == 0 {
			return "", true
		}
		return strconv.Itoa(observation.MovementNumber), true
	}
	return nil, false
}

// mediaTagsDiff is POST /v1/media/tags/diff.
func (a *App) mediaTagsDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Path    string         `json:"path"`
		Desired map[string]any `json:"desired"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if strings.TrimSpace(body.Path) == "" || len(body.Desired) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要 path 与非空的 desired"})
		return
	}
	if len(body.Desired) > 50 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "desired 字段过多"})
		return
	}
	full, err := a.resolveLibraryRelative(body.Path)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	observation, err := parser.ParseAudioFile(full)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "PARSE_FAILED", "error": err.Error()})
		return
	}
	changes := []mediaTagChange{}
	unchanged := []string{}
	unknown := []string{}
	fields := make([]string, 0, len(body.Desired))
	for field := range body.Desired {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		rawValue := body.Desired[field]
		current, known := mediaObservationField(observation, field)
		if !known {
			unknown = append(unknown, field)
			continue
		}
		before := mediaDesiredString(current)
		after := mediaDesiredString(rawValue)
		if before == after {
			unchanged = append(unchanged, field)
			continue
		}
		changes = append(changes, mediaTagChange{Field: field, Before: before, After: after})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "path": body.Path, "changed": len(changes) > 0,
		"changes": changes, "unchanged": unchanged, "unknown_fields": unknown,
		"note": "仅预览字段差异，不修改音频文件。",
	})
}
