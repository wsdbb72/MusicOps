package app

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/livemigrate"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/trackersearch"
)

// siteSettingsKey is the persisted global allowlist for tracker sites. A saved
// empty list disables all four sites for both new and previously persisted
// jobs; a non-empty list is intersected with each job's original selection.
var siteSettingsKey = []byte("app/settings/sites")

// siteSettings is the persisted global allowlist for the four tracker sites.
type siteSettings struct {
	EnabledSites []string `json:"enabled_sites"`
	UpdatedNS    int64    `json:"updated_ns"`
}

// knownSites lists the four tracker sites in display order.
func knownSites() []string { return []string{"open.cd", "dicmusic", "orpheus", "redacted"} }

func (a *App) loadSiteSettings() (siteSettings, error) {
	var out siteSettings
	err := a.engine.View(func(v *dataengine.View) error {
		raw, ok, err := v.Get(siteSettingsKey)
		if err != nil || !ok {
			return err
		}
		return json.Unmarshal(raw, &out)
	})
	if err != nil {
		return siteSettings{}, err
	}
	// Only known sites survive: a stored name from an older list is ignored,
	// and duplicates collapse to one entry.
	known := map[string]bool{}
	for _, name := range knownSites() {
		known[name] = true
	}
	seen := map[string]bool{}
	kept := []string{}
	for _, name := range out.EnabledSites {
		if known[name] && !seen[name] {
			seen[name] = true
			kept = append(kept, name)
		}
	}
	out.EnabledSites = kept
	return out, nil
}

// effectiveEnabledSites resolves the sites a job may search or acquire. A
// saved empty allowlist is authoritative and fails closed even for old jobs.
// Before settings have ever been saved, an explicit plan snapshot or the
// sites in an older job's persisted candidates are honoured for compatibility;
// otherwise the current settings apply.
func (a *App) effectiveEnabledSites(plan SearchPlan) []string {
	settings, err := a.loadSiteSettings()
	if err != nil {
		return nil
	}
	if len(plan.EnabledSites) > 0 && settings.UpdatedNS == 0 {
		return plan.EnabledSites
	}
	if len(plan.EnabledSites) == 0 && settings.UpdatedNS == 0 {
		return sitesFromAcquirePlan(plan)
	}
	if len(plan.EnabledSites) == 0 {
		return settings.EnabledSites
	}
	allowed := make(map[string]bool, len(settings.EnabledSites))
	for _, site := range settings.EnabledSites {
		allowed[site] = true
	}
	out := make([]string, 0, len(plan.EnabledSites))
	for _, site := range plan.EnabledSites {
		if allowed[site] {
			out = append(out, site)
		}
	}
	return out
}

func sitesFromAcquirePlan(plan SearchPlan) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(plan.AcquireCandidates)+1)
	add := func(site string) {
		if site != "" && !seen[site] {
			seen[site] = true
			out = append(out, site)
		}
	}
	add(plan.SelectedSite)
	for _, candidate := range plan.AcquireCandidates {
		add(candidate.Site)
	}
	return out
}

func (a *App) siteEnabledForPlan(plan SearchPlan, site string) bool {
	for _, enabled := range a.effectiveEnabledSites(plan) {
		if enabled == site {
			return true
		}
	}
	return false
}

func (a *App) saveSiteSettings(in siteSettings) (siteSettings, error) {
	in.UpdatedNS = a.now().UnixNano()
	encoded, err := json.Marshal(in)
	if err != nil {
		return siteSettings{}, err
	}
	for attempt := 0; attempt < 8; attempt++ {
		var current []byte
		var present bool
		if err := a.engine.View(func(v *dataengine.View) error {
			var err error
			current, present, err = v.Get(siteSettingsKey)
			return err
		}); err != nil {
			return siteSettings{}, err
		}
		conditions := []dataengine.Condition{{Key: siteSettingsKey, Absent: true}}
		if present {
			conditions = []dataengine.Condition{{Key: siteSettingsKey, Value: current}}
		}
		ok, err := a.engine.CompareAndSwap(conditions, []dataengine.Mutation{{Key: siteSettingsKey, Value: encoded}})
		if err != nil {
			return siteSettings{}, err
		}
		if ok {
			return in, nil
		}
	}
	return siteSettings{}, errors.New("site settings changed under the write")
}

func siteViews(settings siteSettings) []map[string]any {
	enabled := map[string]bool{}
	for _, name := range settings.EnabledSites {
		enabled[name] = true
	}
	views := make([]map[string]any, 0, len(knownSites()))
	for _, name := range knownSites() {
		views = append(views, map[string]any{"name": name, "host": trackersearch.Hosts[name], "enabled": enabled[name]})
	}
	return views
}

// sites returns the four tracker sites with the saved global allowlist. No
// settings saved yet means none enabled, which matches a search that names no
// sites and has no explicit CLI compatibility snapshot.
func (a *App) sites(w http.ResponseWriter, r *http.Request) {
	settings, err := a.loadSiteSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SITES_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sites": siteViews(settings), "count": len(settings.EnabledSites)})
}

// saveSites replaces the global site allowlist. An empty list is a real choice:
// it disables every site, including candidates and receipts from older jobs.
func (a *App) saveSites(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnabledSites []string `json:"enabled_sites"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	known := map[string]bool{}
	for _, name := range knownSites() {
		known[name] = true
	}
	seen := map[string]bool{}
	kept := []string{}
	for _, name := range body.EnabledSites {
		if !known[name] || seen[name] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "unknown or duplicate site: " + name})
			return
		}
		seen[name] = true
		kept = append(kept, name)
	}
	saved, err := a.saveSiteSettings(siteSettings{EnabledSites: kept})
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SITES_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sites": siteViews(saved), "count": len(saved.EnabledSites)})
}

// downloadSettingsKey is the persisted download default. A search that does
// not say whether streaming is on uses this; an explicit value always wins.
var downloadSettingsKey = []byte("app/settings/download")

// downloadSettings is the persisted download default: whether a search falls
// back to streaming when the trackers have no exact match, and in which
// order the fallback tries the sources. An empty order means the canonical
// order; a saved order is a permutation of the canonical source names.
type downloadSettings struct {
	StreamingEnabled bool `json:"streaming_enabled"`
	// TokenBudget is how many FL tokens one playlist batch may spend. The
	// token sites have almost no freeleech: the FL button is the normal way
	// to download, so the budget is what authorises it. 0 means "never spend
	// a token" and the job downloads normally instead.
	TokenBudget    int      `json:"token_budget"`
	StreamingOrder []string `json:"streaming_order,omitempty"`
	EngineURL      string   `json:"engine_url,omitempty"`
	UpdatedNS      int64    `json:"updated_ns"`
}

func (a *App) loadDownloadSettings() (downloadSettings, error) {
	var out downloadSettings
	err := a.engine.View(func(v *dataengine.View) error {
		raw, ok, err := v.Get(downloadSettingsKey)
		if err != nil || !ok {
			return err
		}
		return json.Unmarshal(raw, &out)
	})
	if err != nil {
		return downloadSettings{}, err
	}
	if len(out.StreamingOrder) == 0 {
		out.StreamingOrder = downloadpolicy.CanonicalOrder()
	} else {
		out.StreamingOrder = downloadpolicy.NormalizeOrder(out.StreamingOrder)
	}
	return out, nil
}

// streamingOrder returns the saved fallback order, or the canonical order
// when nothing was saved or the saved order is invalid.
func (a *App) streamingOrder() []string {
	settings, err := a.loadDownloadSettings()
	if err != nil || len(settings.StreamingOrder) == 0 {
		return downloadpolicy.CanonicalOrder()
	}
	if err := downloadpolicy.ValidateOrder(settings.StreamingOrder); err != nil {
		return downloadpolicy.CanonicalOrder()
	}
	return settings.StreamingOrder
}

func (a *App) updateDownloadSettings(mutate func(*downloadSettings)) (downloadSettings, error) {
	for attempt := 0; attempt < 8; attempt++ {
		var current []byte
		var present bool
		if err := a.engine.View(func(v *dataengine.View) error {
			var err error
			current, present, err = v.Get(downloadSettingsKey)
			return err
		}); err != nil {
			return downloadSettings{}, err
		}
		var doc downloadSettings
		if present && len(current) > 0 {
			if err := json.Unmarshal(current, &doc); err != nil {
				return downloadSettings{}, err
			}
		}
		if len(doc.StreamingOrder) == 0 {
			doc.StreamingOrder = downloadpolicy.CanonicalOrder()
		} else {
			doc.StreamingOrder = downloadpolicy.NormalizeOrder(doc.StreamingOrder)
		}
		mutate(&doc)
		doc.UpdatedNS = a.now().UnixNano()
		encoded, err := json.Marshal(doc)
		if err != nil {
			return downloadSettings{}, err
		}
		conditions := []dataengine.Condition{{Key: downloadSettingsKey, Absent: true}}
		if present {
			conditions = []dataengine.Condition{{Key: downloadSettingsKey, Value: current}}
		}
		ok, err := a.engine.CompareAndSwap(conditions, []dataengine.Mutation{{Key: downloadSettingsKey, Value: encoded}})
		if err != nil {
			return downloadSettings{}, err
		}
		if ok {
			return doc, nil
		}
	}
	return downloadSettings{}, errors.New("download settings changed under the write")
}

func (a *App) saveDownloadSettings(in downloadSettings) (downloadSettings, error) {
	in.UpdatedNS = a.now().UnixNano()
	encoded, err := json.Marshal(in)
	if err != nil {
		return downloadSettings{}, err
	}
	for attempt := 0; attempt < 8; attempt++ {
		var current []byte
		var present bool
		if err := a.engine.View(func(v *dataengine.View) error {
			var err error
			current, present, err = v.Get(downloadSettingsKey)
			return err
		}); err != nil {
			return downloadSettings{}, err
		}
		conditions := []dataengine.Condition{{Key: downloadSettingsKey, Absent: true}}
		if present {
			conditions = []dataengine.Condition{{Key: downloadSettingsKey, Value: current}}
		}
		ok, err := a.engine.CompareAndSwap(conditions, []dataengine.Mutation{{Key: downloadSettingsKey, Value: encoded}})
		if err != nil {
			return downloadSettings{}, err
		}
		if ok {
			return in, nil
		}
	}
	return downloadSettings{}, errors.New("download settings changed under the write")
}

// downloadSettingsView returns the saved streaming default plus the saved
// streaming fallback order and each source's wiring state. The order is the
// operator's saved order (canonical when nothing was saved); the fallback
// walk follows it (see acquireFallback), and the status list says honestly
// which sources have an engine behind them.
func (a *App) downloadSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := a.loadDownloadSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	steps, err := downloadpolicy.PlanOrdered(downloadpolicy.DefaultSources(), settings.StreamingOrder, downloadpolicy.Track{})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "streaming_enabled": settings.StreamingEnabled, "token_budget": settings.TokenBudget, "streaming_order": settings.StreamingOrder, "engine_url": settings.EngineURL, "streaming_sources": steps, "streaming_source_status": a.streamingSourceStatus(), "streaming_fallback_wired": true})
}

// saveDownload replaces the saved streaming default and/or the saved
// fallback order. Either field may be omitted; an omitted field keeps its
// saved value, so saving the checkbox never wipes the order.
func (a *App) saveDownload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		StreamingEnabled *bool    `json:"streaming_enabled"`
		StreamingOrder   []string `json:"streaming_order"`
		EngineURL        *string  `json:"engine_url"`
		TokenBudget      *int     `json:"token_budget"`
	}
	if err := decode(r, &body); err != nil || (body.StreamingEnabled == nil && body.StreamingOrder == nil && body.EngineURL == nil && body.TokenBudget == nil) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if body.StreamingOrder != nil {
		if err := downloadpolicy.ValidateOrder(body.StreamingOrder); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "streaming order must name each source exactly once"})
			return
		}
	}
	if body.TokenBudget != nil {
		if *body.TokenBudget < 0 || *body.TokenBudget > 100000 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "令牌预算需要在 0 到 100000 之间"})
			return
		}
	}
	saved, err := a.updateDownloadSettings(func(next *downloadSettings) {
		if body.StreamingEnabled != nil {
			next.StreamingEnabled = *body.StreamingEnabled
		}
		if body.StreamingOrder != nil {
			next.StreamingOrder = body.StreamingOrder
		}
		// The address field is retired: the installer ships go-music-dl and the
		// app starts it itself, so a stored address only ever pointed at a
		// service the user had to run by hand (or at nothing). Any value the page
		// still sends is dropped; MUSICOPS_ENGINE_URL is the escape hatch.
		next.EngineURL = ""
		if body.TokenBudget != nil {
			next.TokenBudget = *body.TokenBudget
		}
	})
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "streaming_enabled": saved.StreamingEnabled, "streaming_order": saved.StreamingOrder, "engine_url": saved.EngineURL})
}

// library lists every verified library record. A record whose file is gone
// stays listed with file_present false, so the gap is visible.
func (a *App) library(w http.ResponseWriter, r *http.Request) {
	entries, err := audiorelease.List(a.engine)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entries": entries, "count": len(entries), "catalog_base_url": a.effectiveCatalogBaseURL()})
}

// logs lists recent task activity: the real run record, newest first in
// taskrepo order. It shows what ran and how it ended; it is not a
// reconstructed narrative.
func (a *App) logs(w http.ResponseWriter, r *http.Request) {
	page, err := a.tasks.Recent(nil, 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LOGS_UNAVAILABLE"})
		return
	}
	tasks := publicTasks(page.Tasks)
	if tasks == nil {
		tasks = []taskrepo.Task{}
	}
	events, err := livemigrate.Events(a.engine)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LOGS_UNAVAILABLE"})
		return
	}
	if events == nil {
		events = []map[string]string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tasks": tasks, "events": events, "count": len(tasks)})
}
