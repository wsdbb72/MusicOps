package app

import (
	"net/http"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/curation"
)

// mediaNamesNearby is POST /v1/media/names/nearby.
func (a *App) mediaNamesNearby(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		A string `json:"a"`
		B string `json:"b"`
	}
	if err := decode(r, &body); err != nil || body.A == "" || body.B == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要非空的 a 与 b"})
		return
	}
	if err := curation.EnsureReady(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "TEXT_NORM_UNAVAILABLE", "error": err.Error()})
		return
	}
	first, second := curation.NamePair(body.A, body.B)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "nearby": curation.NearbyName(body.A, body.B), "pair": []string{first, second},
	})
}

// mediaNamesPatch is POST /v1/media/names/patch.
func (a *App) mediaNamesPatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Local    string `json:"local"`
		External string `json:"external"`
	}
	if err := decode(r, &body); err != nil || body.Local == "" || body.External == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要非空的 local 与 external"})
		return
	}
	if err := curation.EnsureReady(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "TEXT_NORM_UNAVAILABLE", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "patched": curation.PatchNameTypo(body.Local, body.External)})
}
