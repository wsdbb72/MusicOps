package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/dsp/opra"
)

func newMediaOPRATestApp(t *testing.T) *App {
	t.Helper()
	raw := `{"type":"vendor","id":"v1","data":{"name":"Sennheiser"}}
{"type":"product","id":"p1","data":{"vendor_id":"v1","name":"HD 650","subtype":"over_the_ear"}}
{"type":"eq","id":"eq1","data":{"type":"parametric_eq","product_id":"p1","author":"oratory1990","details":"Harman","link":"https://example.com/eq1","parameters":{"gain_db":-6.2,"bands":[{"type":"peak_dip","frequency":105,"gain_db":6.5,"q":0.7},{"type":"low_pass","frequency":20000,"slope":12}]}}}`
	catalog, err := opra.ParseUpstream(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	application := newApp(t)
	application.mediaOPRAOverride = catalog
	return application
}

func TestMediaOPRAHandlers(t *testing.T) {
	application := newMediaOPRATestApp(t)

	stats := getAuth(t, application, "/v1/media/dsp/opra/stats")
	var statsBody map[string]any
	if stats.Code != http.StatusOK || json.Unmarshal(stats.Body.Bytes(), &statsBody) != nil || statsBody["vendors"] != float64(1) || statsBody["eqs"] != float64(1) {
		t.Fatalf("unexpected stats: %d %s", stats.Code, stats.Body.String())
	}

	body := post(t, application, "/v1/media/dsp/opra/search", map[string]any{"query": "sennheiser hd 650"})
	matches, _ := body["matches"].([]any)
	if body["ok"] != true || len(matches) != 1 {
		t.Fatalf("unexpected search: %v", body)
	}
	first, _ := matches[0].(map[string]any)
	if first["eq_count"] != float64(1) {
		t.Fatalf("unexpected search match: %v", first)
	}

	body = post(t, application, "/v1/media/dsp/opra/eqs", map[string]any{"product_id": "p1"})
	eqs, _ := body["eqs"].([]any)
	if body["ok"] != true || len(eqs) != 1 {
		t.Fatalf("unexpected eqs: %v", body)
	}

	body = post(t, application, "/v1/media/dsp/opra/map", map[string]any{"product_id": "p1", "index": 0})
	mapped, _ := body["mapped"].(map[string]any)
	if body["ok"] != true || mapped == nil || mapped["preamp_db"] != float64(-6.2) {
		t.Fatalf("unexpected map: %v", body)
	}
	bands, _ := mapped["bands"].([]any)
	if len(bands) != 2 {
		t.Fatalf("unexpected mapped bands: %v", mapped)
	}

	body = post(t, application, "/v1/media/dsp/opra/map", map[string]any{"eq_id": "eq1"})
	if body["ok"] != true {
		t.Fatalf("map by eq_id failed: %v", body)
	}

	body = post(t, application, "/v1/media/dsp/opra/import", map[string]any{"text": "Preamp: -3 dB\nFilter 1: ON PK Fc 1000 Hz Gain 2 dB Q 1\n"})
	result, _ := body["result"].(map[string]any)
	if body["ok"] != true || result["preamp_db"] != float64(-3) {
		t.Fatalf("unexpected import: %v", body)
	}

	// 空导入返回 422 且保留部分解析结果。
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/dsp/opra/import", strings.NewReader(`{"text":"Preamp: -1 dB"}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnprocessableEntity || !strings.Contains(recorder.Body.String(), "OPRA_IMPORT_EMPTY") {
		t.Fatalf("unexpected empty import response: %d %s", recorder.Code, recorder.Body.String())
	}

	notice := getAuth(t, application, "/v1/media/dsp/opra/notice")
	if notice.Code != http.StatusOK || !strings.Contains(notice.Body.String(), "OPRA") || !strings.Contains(notice.Body.String(), "Creative Commons") {
		t.Fatalf("unexpected notice: %d %s", notice.Code, notice.Body.String()[:min(len(notice.Body.String()), 200)])
	}
}
