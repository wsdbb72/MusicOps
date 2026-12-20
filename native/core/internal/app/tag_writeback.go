package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/curation/fillverify"
	"github.com/wsdbb72/MusicOps/native/core/internal/tagwriteback"
)

type tagWritebackBackend struct {
	app *App
}

func (b *tagWritebackBackend) ResolvePath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("path is required")
	}
	resolved, err := b.app.resolveLibraryPath(raw)
	if err != nil {
		return "", err
	}
	if err := b.verifyTarget(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// verifyTarget 在每次实际读写前复核目标：Lstat 必须仍是常规文件而非符号链接，
// EvalSymlinks 解析后仍等于已解析路径，并且再次通过允许库根目录的包含校验，
// 缩小 ResolvePath 与实际打开/写入之间的 TOCTOU 窗口。
func (b *tagWritebackBackend) verifyTarget(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("path is required")
	}
	if !strings.EqualFold(filepath.Ext(path), ".flac") {
		return fmt.Errorf("only FLAC tags are supported")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("tag writeback target must not be a symbolic link")
	}
	if !info.Mode().IsRegular() {
		return errors.New("tag writeback target is not a regular file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return errors.New("tag writeback target changed or resolves through a symbolic link")
	}
	checked, err := b.app.resolveLibraryPath(resolved)
	if err != nil {
		return err
	}
	if checked != resolved {
		return errors.New("tag writeback target is outside the allowed library roots")
	}
	return nil
}

func (b *tagWritebackBackend) ReadTags(path string) (map[string][]string, error) {
	if err := b.verifyTarget(path); err != nil {
		return nil, err
	}
	tags, err := flactags.ReadMetadata(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(tags.Raw))
	for key, values := range tags.Raw {
		out[key] = append([]string(nil), values...)
	}
	return out, nil
}

func (b *tagWritebackBackend) WriteTags(path string, updates map[string][]string) error {
	resolved, err := b.ResolvePath(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return errors.New("path changed before tag write")
	}
	if err := b.verifyTarget(resolved); err != nil {
		return err
	}
	return writeFLACTags(resolved, updates)
}

func (b *tagWritebackBackend) RestoreTags(path string, before map[string][]string) error {
	resolved, err := b.ResolvePath(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return errors.New("path changed before tag restore")
	}
	if err := b.verifyTarget(resolved); err != nil {
		return err
	}
	tags, err := flactags.ReadMetadata(resolved)
	if err != nil {
		return err
	}
	updates := map[string][]string{}
	for key := range tags.Raw {
		if _, keep := before[key]; !keep {
			updates[key] = nil
		}
	}
	for key, values := range before {
		updates[key] = append([]string(nil), values...)
	}
	if len(updates) == 0 {
		return nil
	}
	if err := b.verifyTarget(resolved); err != nil {
		return err
	}
	return writeFLACTags(resolved, updates)
}

func (b *tagWritebackBackend) InvalidateScanCache(paths ...string) {
	b.app.invalidateLibraryAutomationScanEntries(paths...)
	b.app.invalidatePlaylistLibraryCache()
}

type tagWritebackChangeBody struct {
	Path     string                     `json:"path"`
	Tags     map[string]json.RawMessage `json:"tags"`
	Fields   map[string]json.RawMessage `json:"fields,omitempty"`
	Quote    string                     `json:"quote,omitempty"`
	Source   string                     `json:"source,omitempty"`
	Encoding string                     `json:"encoding,omitempty"`
}

type tagWritebackRequestBody struct {
	Path            string                     `json:"path,omitempty"`
	Tags            map[string]json.RawMessage `json:"tags,omitempty"`
	Fields          map[string]json.RawMessage `json:"fields,omitempty"`
	Quote           string                     `json:"quote,omitempty"`
	Source          string                     `json:"source,omitempty"`
	Encoding        string                     `json:"encoding,omitempty"`
	Changes         []tagWritebackChangeBody   `json:"changes,omitempty"`
	AllowUnverified bool                       `json:"allow_unverified,omitempty"`
	StrictVerify    bool                       `json:"strict_verify,omitempty"`
}

type tagWritebackVerification struct {
	Path  string `json:"path"`
	Field string `json:"field"`
	Tag   string `json:"tag,omitempty"`
	Value string `json:"value"`
	fillverify.Result
}

type tagWritebackLegacySuggestion struct {
	Path     string `json:"path"`
	Field    string `json:"field"`
	Tag      string `json:"tag"`
	Original string `json:"original"`
	Encoding string `json:"encoding"`
	Value    string `json:"value"`
	Decoded  string `json:"decoded"`
}

type tagWritebackPreviewChange struct {
	tagwriteback.Change
	Verifications     []tagWritebackVerification     `json:"verifications,omitempty"`
	LegacySuggestions []tagWritebackLegacySuggestion `json:"legacy_suggestions,omitempty"`
}

func tagWritebackFieldForTag(key string) string {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "TITLE":
		return "title"
	case "ARTIST", "ARTISTS":
		return "artist"
	case "ALBUM":
		return "album"
	case "ALBUMARTIST", "ALBUMARTISTS":
		return "album_artist"
	case "TRACKNUMBER":
		return "track_number"
	case "DISCNUMBER":
		return "disc_number"
	case "DATE", "YEAR":
		return "year"
	case "GENRE":
		return "genre"
	case "COMPOSER":
		return "composer"
	case "LYRICS":
		return "lyrics"
	default:
		return strings.ToLower(strings.TrimSpace(key))
	}
}

// tagWritebackAudit 按写前标签、目标值与路径重新执行 fillverify 校验，并列出
// before 标签中可无损还原的旧编码乱码候选。
func tagWritebackAudit(changes []tagwriteback.Change) ([]tagWritebackVerification, []tagWritebackLegacySuggestion) {
	verifications := make([]tagWritebackVerification, 0)
	legacy := make([]tagWritebackLegacySuggestion, 0)
	for _, change := range changes {
		keys := make([]string, 0, len(change.After))
		for key := range change.After {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			field := tagWritebackFieldForTag(key)
			for _, value := range change.After[key] {
				result := fillverify.VerifyProposal(fillverify.Proposal{
					Field:        field,
					Value:        value,
					Path:         change.Path,
					Quote:        change.Quote,
					Source:       change.Source,
					Encoding:     change.Encoding,
					OriginalTags: change.Before,
				})
				verifications = append(verifications, tagWritebackVerification{
					Path: change.Path, Field: field, Tag: key, Value: value, Result: result,
				})
			}
		}
		beforeKeys := make([]string, 0, len(change.Before))
		for key := range change.Before {
			beforeKeys = append(beforeKeys, key)
		}
		sort.Strings(beforeKeys)
		for _, key := range beforeKeys {
			field := tagWritebackFieldForTag(key)
			for _, value := range change.Before[key] {
				decoded, encoding, ok := fillverify.DecodeLegacy(value)
				if !ok {
					continue
				}
				legacy = append(legacy, tagWritebackLegacySuggestion{
					Path: change.Path, Field: field, Tag: key, Original: value,
					Encoding: encoding, Value: decoded, Decoded: decoded,
				})
			}
		}
	}
	return verifications, legacy
}

func tagWritebackVerifyFailed(verifications []tagWritebackVerification, changes []tagwriteback.Change) bool {
	for _, item := range verifications {
		if !item.OK || !item.Verified || item.NeedsReview {
			return true
		}
	}
	for _, change := range changes {
		if change.NeedsReview {
			return true
		}
	}
	return false
}

func tagWritebackVerifyWarnings(verifications []tagWritebackVerification, changes []tagwriteback.Change) int {
	warnings := 0
	failedPaths := map[string]bool{}
	for _, item := range verifications {
		if !item.OK || !item.Verified || item.NeedsReview {
			warnings++
			failedPaths[item.Path] = true
		}
	}
	for _, change := range changes {
		if change.NeedsReview && !failedPaths[change.Path] {
			warnings++
		}
	}
	return warnings
}

// filterUncoveredLegacy 只保留未被本次实际写入字段覆盖的旧乱码提示。
func filterUncoveredLegacy(legacy []tagWritebackLegacySuggestion, changes []tagwriteback.Change) []tagWritebackLegacySuggestion {
	if len(legacy) == 0 {
		return legacy
	}
	covered := map[string]bool{}
	for _, change := range changes {
		if change.Status != tagwriteback.ChangeApplied {
			continue
		}
		for key := range change.After {
			covered[change.Path+"\x00"+strings.ToUpper(strings.TrimSpace(key))] = true
		}
	}
	out := make([]tagWritebackLegacySuggestion, 0, len(legacy))
	for _, item := range legacy {
		if covered[item.Path+"\x00"+strings.ToUpper(strings.TrimSpace(item.Tag))] {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (body tagWritebackRequestBody) inputs() ([]tagwriteback.ChangeInput, error) {
	items := body.Changes
	if len(items) == 0 {
		items = []tagWritebackChangeBody{{Path: body.Path, Tags: body.Tags, Fields: body.Fields}}
	}
	inputs := make([]tagwriteback.ChangeInput, 0, len(items))
	for _, item := range items {
		path := strings.TrimSpace(item.Path)
		if path == "" {
			return nil, fmt.Errorf("path is required")
		}
		rawTags := item.Tags
		if len(rawTags) == 0 {
			rawTags = item.Fields
		}
		if len(rawTags) == 0 {
			return nil, fmt.Errorf("tags are required")
		}
		updates, err := parseTagUpdates(rawTags)
		if err != nil {
			return nil, err
		}
		// MusicOps 写回的歌词统一带署名；幂等，已带署名的提案原样保留。
		if lyrics, ok := updates["LYRICS"]; ok && len(lyrics) > 0 {
			updates["LYRICS"] = []string{lrc.AppendMusicOpsLyricsAttribution(strings.Join(lyrics, "\n"))}
		}
		quote := item.Quote
		if quote == "" {
			quote = body.Quote
		}
		source := item.Source
		if source == "" {
			source = body.Source
		}
		encoding := item.Encoding
		if encoding == "" {
			encoding = body.Encoding
		}
		inputs = append(inputs, tagwriteback.ChangeInput{
			Path: path, Tags: updates, Quote: quote, Source: source, Encoding: encoding,
		})
	}
	return inputs, nil
}

func (a *App) tagWritebackService() *tagwriteback.Service {
	if a.tagWriteback == nil && a.engine != nil {
		a.tagWriteback = tagwriteback.New(a.engine, &tagWritebackBackend{app: a})
	}
	return a.tagWriteback
}

func writeTagWritebackError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "TAG_WRITEBACK_FAILED"
	switch {
	case errors.Is(err, tagwriteback.ErrInvalidRequest):
		status, code = http.StatusBadRequest, "INVALID_REQUEST"
	case errors.Is(err, tagwriteback.ErrRunNotFound):
		status, code = http.StatusNotFound, "RUN_NOT_FOUND"
	case errors.Is(err, tagwriteback.ErrRunNotRevertable):
		status, code = http.StatusConflict, "RUN_NOT_REVERTABLE"
	case errors.Is(err, tagwriteback.ErrBackendUnavailable):
		status, code = http.StatusServiceUnavailable, "TAG_WRITEBACK_UNAVAILABLE"
	}
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error()})
}

// POST /v1/library/tag-writeback/preview
func (a *App) tagWritebackPreview(w http.ResponseWriter, r *http.Request) {
	var body tagWritebackRequestBody
	if err := decode(r, &body); err != nil {
		writeTagWritebackError(w, fmt.Errorf("%w: %v", tagwriteback.ErrInvalidRequest, err))
		return
	}
	inputs, err := body.inputs()
	if err != nil {
		writeTagWritebackError(w, fmt.Errorf("%w: %v", tagwriteback.ErrInvalidRequest, err))
		return
	}
	service := a.tagWritebackService()
	if service == nil {
		writeTagWritebackError(w, tagwriteback.ErrBackendUnavailable)
		return
	}
	result, err := service.Preview(inputs)
	if err != nil {
		writeTagWritebackError(w, err)
		return
	}
	verifications, legacy := tagWritebackAudit(result.Changes)
	previewChanges := make([]tagWritebackPreviewChange, 0, len(result.Changes))
	for _, change := range result.Changes {
		item := tagWritebackPreviewChange{Change: change}
		for _, verification := range verifications {
			if verification.Path == change.Path {
				item.Verifications = append(item.Verifications, verification)
			}
		}
		for _, suggestion := range legacy {
			if suggestion.Path == change.Path {
				item.LegacySuggestions = append(item.LegacySuggestions, suggestion)
			}
		}
		previewChanges = append(previewChanges, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "changes": previewChanges, "ready": result.Ready, "needs_review": result.NeedsReview,
		"verifications": verifications, "legacy_suggestions": legacy,
	})
}

// POST /v1/library/tag-writeback/apply
func (a *App) tagWritebackApply(w http.ResponseWriter, r *http.Request) {
	var body tagWritebackRequestBody
	if err := decode(r, &body); err != nil {
		writeTagWritebackError(w, fmt.Errorf("%w: %v", tagwriteback.ErrInvalidRequest, err))
		return
	}
	inputs, err := body.inputs()
	if err != nil {
		writeTagWritebackError(w, fmt.Errorf("%w: %v", tagwriteback.ErrInvalidRequest, err))
		return
	}
	service := a.tagWritebackService()
	if service == nil {
		writeTagWritebackError(w, tagwriteback.ErrBackendUnavailable)
		return
	}
	allowUnverified := body.AllowUnverified
	if body.StrictVerify {
		allowUnverified = false
		preview, err := service.Preview(inputs)
		if err != nil {
			writeTagWritebackError(w, err)
			return
		}
		verifications, legacy := tagWritebackAudit(preview.Changes)
		if tagWritebackVerifyFailed(verifications, preview.Changes) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"ok": false, "code": "TAG_WRITEBACK_VERIFICATION_FAILED",
				"error":              "strict_verify rejected unverified or destructive tag writeback",
				"verifications":      verifications,
				"legacy_suggestions": legacy,
			})
			return
		}
	}
	run, err := service.Apply(inputs, allowUnverified)
	if err != nil {
		writeTagWritebackError(w, err)
		return
	}
	verifications, legacy := tagWritebackAudit(run.Changes)
	legacy = filterUncoveredLegacy(legacy, run.Changes)
	verifyWarnings := tagWritebackVerifyWarnings(verifications, run.Changes)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "run_id": run.RunID, "status": run.Status, "run": run,
		"changes": run.Changes, "summary": run.Summarize(),
		"verifications": verifications, "legacy_suggestions": legacy,
		"verify_warnings": verifyWarnings,
	})
}

// GET /v1/library/tag-writeback/runs
func (a *App) tagWritebackRuns(w http.ResponseWriter, _ *http.Request) {
	service := a.tagWritebackService()
	if service == nil {
		writeTagWritebackError(w, tagwriteback.ErrBackendUnavailable)
		return
	}
	runs, err := service.Runs()
	if err != nil {
		writeTagWritebackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "runs": runs, "count": len(runs)})
}

// POST /v1/library/tag-writeback/revert
func (a *App) tagWritebackRevert(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RunID string `json:"run_id"`
		Force bool   `json:"force,omitempty"`
	}
	if err := decode(r, &body); err != nil && !errors.Is(err, io.EOF) {
		writeTagWritebackError(w, fmt.Errorf("%w: %v", tagwriteback.ErrInvalidRequest, err))
		return
	}
	if strings.TrimSpace(body.RunID) == "" {
		body.RunID = r.URL.Query().Get("run_id")
	}
	if strings.TrimSpace(body.RunID) == "" {
		writeTagWritebackError(w, fmt.Errorf("%w: run_id is required", tagwriteback.ErrInvalidRequest))
		return
	}
	service := a.tagWritebackService()
	if service == nil {
		writeTagWritebackError(w, tagwriteback.ErrBackendUnavailable)
		return
	}
	run, err := service.RevertWithOptions(body.RunID, body.Force)
	if err != nil {
		writeTagWritebackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "run_id": run.RunID, "status": run.Status, "run": run,
		"changes": run.Changes, "summary": run.Summarize(),
	})
}
