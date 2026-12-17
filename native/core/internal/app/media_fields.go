package app

// 曲库字段解析：使用 internal/media/catalog/fieldresolve，按人工、模型、扫描、
// 外部、程序的层序计算一个发行或曲目的字段取值与显示行。纯函数，不读写库。

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func (a *App) mediaFieldsResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Object struct {
			Type           string                     `json:"type"`
			ScanBasis      map[string]json.RawMessage `json:"scan_basis"`
			CompletedScope bool                       `json:"completed_scope"`
			ExternalOrder  []string                   `json:"external_order"`
		} `json:"object"`
		Candidates []fieldresolve.Candidate `json:"candidates"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	objectType := fieldresolve.ObjectType(strings.ToLower(strings.TrimSpace(body.Object.Type)))
	if objectType != fieldresolve.Release && objectType != fieldresolve.Track {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "object.type 必须是 release 或 track"})
		return
	}
	if len(body.Candidates) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "candidates 不能为空"})
		return
	}
	rows := fieldresolve.Resolve(fieldresolve.Object{
		Type: objectType, ScanBasis: body.Object.ScanBasis,
		CompletedScope: body.Object.CompletedScope, ExternalOrder: body.Object.ExternalOrder,
	}, body.Candidates)
	if rows == nil {
		rows = fieldresolve.Rows{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rows": rows})
}
