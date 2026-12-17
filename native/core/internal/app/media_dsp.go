package app

// DSP 辅助接口：OPRA 耳机/设备参数均衡器目录查询、文本参数均衡导入与映射，
// 以及把参数均衡段设计为 peq 系数。只读，不修改播放设置或音频文件。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/dsp/opra"
)

func (a *App) mediaOPRACatalog() (*opra.Catalog, error) {
	if a.mediaOPRAOverride != nil {
		return a.mediaOPRAOverride, nil
	}
	return opra.LoadEmbedded()
}

func mediaOPRAUnavailable(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"ok": false, "code": "OPRA_UNAVAILABLE", "error": err.Error(),
	})
}

// mediaOPRAStats is GET /v1/media/dsp/opra/stats.
func (a *App) mediaOPRAStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	catalog, err := a.mediaOPRACatalog()
	if err != nil {
		mediaOPRAUnavailable(w, err)
		return
	}
	counts := catalog.Counts()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "vendors": counts.Vendors, "products": counts.Products, "eqs": counts.EQs,
		"license": "CC BY-SA 4.0 (data) / MIT (upstream code)", "upstream": "https://github.com/opra-project/OPRA",
		"note": "OPRA 数据由社区与各 EQ 作者提供，Roon Labs 维护镜像；每条 EQ 保留作者、说明与来源链接。",
	})
}

// mediaOPRANotice is GET /v1/media/dsp/opra/notice: source notice and license.
func (a *App) mediaOPRANotice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	notice, err := opra.SourceNotice()
	if err != nil {
		mediaOPRAUnavailable(w, err)
		return
	}
	license, err := opra.LicenseText()
	if err != nil {
		mediaOPRAUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "source_notice": notice, "license_text": license,
	})
}

// mediaOPRASearch is POST /v1/media/dsp/opra/search.
func (a *App) mediaOPRASearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	query := strings.TrimSpace(body.Query)
	if query == "" || len([]rune(query)) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "query 需要 1 到 100 个字符"})
		return
	}
	catalog, err := a.mediaOPRACatalog()
	if err != nil {
		mediaOPRAUnavailable(w, err)
		return
	}
	matches := catalog.Search(query)
	limit := body.Limit
	if limit <= 0 || limit > 30 {
		limit = 30
	}
	if len(matches) > limit {
		matches = matches[:limit]
	}
	items := make([]map[string]any, 0, len(matches))
	for _, match := range matches {
		items = append(items, map[string]any{
			"product": match.Product, "vendor": match.Vendor,
			"eq_count": len(catalog.EQs(match.Product.ID)),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "query": query, "count": len(items), "matches": items,
	})
}

// mediaOPRAEQs is POST /v1/media/dsp/opra/eqs: list EQs for a product.
func (a *App) mediaOPRAEQs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		ProductID string `json:"product_id"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	productID := strings.TrimSpace(body.ProductID)
	if productID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要 product_id"})
		return
	}
	catalog, err := a.mediaOPRACatalog()
	if err != nil {
		mediaOPRAUnavailable(w, err)
		return
	}
	product, ok := catalog.Product(productID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": "未知 product_id"})
		return
	}
	vendor, _ := catalog.Vendor(product.VendorID)
	eqs := catalog.EQs(productID)
	items := make([]map[string]any, 0, len(eqs))
	for _, eq := range eqs {
		items = append(items, map[string]any{
			"id": eq.ID, "author": eq.Author, "details": eq.Details, "link": eq.Link,
			"band_count": len(eq.Parameters.Bands), "preamp_db": eq.Parameters.GainDB,
			"parameters": eq.Parameters,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "product": product, "vendor": vendor, "count": len(items), "eqs": items,
	})
}

// mediaOPRAMap is POST /v1/media/dsp/opra/map: map one EQ to clamped bands.
func (a *App) mediaOPRAMap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		EQID      string `json:"eq_id"`
		ProductID string `json:"product_id"`
		Index     int    `json:"index"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	eqID := strings.TrimSpace(body.EQID)
	productID := strings.TrimSpace(body.ProductID)
	if eqID == "" && productID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要 eq_id 或 product_id"})
		return
	}
	catalog, err := a.mediaOPRACatalog()
	if err != nil {
		mediaOPRAUnavailable(w, err)
		return
	}
	if eqID == "" {
		eqs := catalog.EQs(productID)
		if body.Index < 0 || body.Index >= len(eqs) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": "产品没有对应序号的 EQ"})
			return
		}
		eqID = eqs[body.Index].ID
	}
	mapped, ok := catalog.MapEQ(eqID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": "未知 eq_id"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "eq_id": eqID, "mapped": mapped,
	})
}

// mediaOPRAImport is POST /v1/media/dsp/opra/import: parse AutoEq/Equalizer APO text.
func (a *App) mediaOPRAImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := decodeLimit(r, &body, 2<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要非空的 text"})
		return
	}
	result, err := opra.ParseText(body.Text)
	if err != nil {
		if errors.Is(err, opra.ErrImportEmpty) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"ok": false, "code": "OPRA_IMPORT_EMPTY", "error": err.Error(), "result": result,
			})
			return
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "OPRA_IMPORT_FAILED", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": result})
}
