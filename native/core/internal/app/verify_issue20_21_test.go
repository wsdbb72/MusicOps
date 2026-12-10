package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestSameOriginMutationAllowedHandlesWailsProxyAndSideEffectGET(t *testing.T) {
	// Wails Origin should be allowed even when Host is rewritten to loopback.
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:54321/v1/settings/download", nil)
	req.Host = "127.0.0.1:54321"
	req.Header.Set("Origin", "http://wails.localhost")
	if !sameOriginMutationAllowed(req) {
		t.Fatalf("expected Wails Origin POST to be allowed")
	}

	// Reverse proxy X-Forwarded-Host should be honoured.
	reqFwd := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	reqFwd.Host = "127.0.0.1:8080"
	reqFwd.Header.Set("X-Forwarded-Host", "music.example.com")
	reqFwd.Header.Set("Origin", "https://music.example.com")
	if !sameOriginMutationAllowed(reqFwd) {
		t.Fatalf("expected X-Forwarded-Host matching Origin to be allowed")
	}

	// Configured MUSICOPS_ALLOWED_ORIGINS should be honoured.
	t.Setenv("MUSICOPS_ALLOWED_ORIGINS", "https://ops.internal:8443")
	reqEnv := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	reqEnv.Host = "127.0.0.1:8080"
	reqEnv.Header.Set("Origin", "https://ops.internal:8443")
	if !sameOriginMutationAllowed(reqEnv) {
		t.Fatalf("expected MUSICOPS_ALLOWED_ORIGINS matching Origin to be allowed")
	}

	// Cross-site POST must still be rejected.
	reqEvil := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	reqEvil.Host = "127.0.0.1:8080"
	reqEvil.Header.Set("Origin", "https://evil.example")
	if sameOriginMutationAllowed(reqEvil) {
		t.Fatalf("expected cross-site POST to be rejected")
	}

	// Issue #21 #9: cross-site GET on side-effect endpoints must be blocked.
	for _, path := range []string{"/v1/library/duplicates", "/v1/library/tools/scan", "/v1/qobuz/direct-download"} {
		rCross := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		rCross.Host = "127.0.0.1:8080"
		rCross.Header.Set("Sec-Fetch-Site", "cross-site")
		if sameOriginMutationAllowed(rCross) {
			t.Fatalf("expected cross-site GET %s to be blocked", path)
		}
		rSame := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		rSame.Host = "127.0.0.1:8080"
		rSame.Header.Set("Sec-Fetch-Site", "same-origin")
		if !sameOriginMutationAllowed(rSame) {
			t.Fatalf("expected same-origin GET %s to be allowed", path)
		}
	}
}

func TestImageBytesRejectsExcessivePixelArea(t *testing.T) {
	// 200x200 PNG should pass.
	small := image.NewRGBA(image.Rect(0, 0, 200, 200))
	small.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var smallBuf bytes.Buffer
	if err := png.Encode(&smallBuf, small); err != nil {
		t.Fatalf("encode small png: %v", err)
	}
	if !imageBytes(smallBuf.Bytes()) {
		t.Fatalf("expected 200x200 PNG to be accepted")
	}

	// 6000x6000 PNG (36M pixels > 25M limit) compresses small in PNG but must be rejected.
	huge := image.NewGray(image.Rect(0, 0, 6000, 6000))
	var hugeBuf bytes.Buffer
	if err := png.Encode(&hugeBuf, huge); err != nil {
		t.Fatalf("encode huge png: %v", err)
	}
	if imageBytes(hugeBuf.Bytes()) {
		t.Fatalf("expected 6000x6000 PNG to be rejected due to pixel area limit")
	}
}

func TestLoadPlaylistSourcesSelfHealsLegacyUpdatedNS(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer engine.Close()

	a := &App{engine: engine}
	legacyBad := []byte(`{"netease":{"credential_ref":"netease-cookie","timeout":15},"updated_ns":1700000000000000000}`)
	if err := a.casSaveJSON([]byte("app/settings/playlist-sources"), legacyBad); err != nil {
		t.Fatalf("seed legacy playlist-sources: %v", err)
	}

	sources, found, err := a.loadPlaylistSources()
	if err != nil || !found {
		t.Fatalf("loadPlaylistSources failed: found=%v err=%v", found, err)
	}
	if sources["netease"].CredentialRef != "netease-cookie" {
		t.Fatalf("expected netease credential_ref preserved, got %+v", sources)
	}

	// Verify the stored document was self-healed (no updated_ns remaining).
	var raw map[string]json.RawMessage
	if ok, err := a.loadJSONSetting([]byte("app/settings/playlist-sources"), &raw); err != nil || !ok {
		t.Fatalf("reload healed doc: ok=%v err=%v", ok, err)
	}
	if _, hasBad := raw["updated_ns"]; hasBad {
		t.Fatalf("expected updated_ns removed by self-heal, still present: %v", raw)
	}
}

func TestXLSXToTableRejectsWideColumnAmplification(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatalf("create sheet: %v", err)
	}
	// XFD1 is column 16384; previously expanded into 16384 tab-separated columns.
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1"><c r="XFD1" t="inlineStr"><is><t>boom</t></is></c></row>
  </sheetData>
</worksheet>`))
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	if _, err := xlsxToTable(buf.Bytes()); err == nil {
		t.Fatalf("expected wide-column xlsx to be rejected")
	}
}
