package app

// 元数据辅助接口：离线内容指纹、文本/艺人/发行类型规范化与版本冲突判定。
// 全部只读，不访问网络、不修改曲库文件。

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/classical"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
)

const mediaFingerprintMaxPaths = 200

type mediaClassicalCatalogView struct {
	System  string `json:"system"`
	Number  string `json:"number"`
	Partial bool   `json:"partial"`
	Start   int    `json:"start"`
	Length  int    `json:"length"`
}

func mediaFingerprintAlgorithm(fingerprint string) string {
	if kind, _, ok := strings.Cut(fingerprint, ":"); ok {
		return kind
	}
	return ""
}

// mediaFingerprint is POST /v1/media/fingerprint: compute the tag-independent
// content fingerprint of one or more library files without ffmpeg.
func (a *App) mediaFingerprint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if err := decodeLimit(r, &body, 1<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	paths := make([]string, 0, len(body.Paths)+1)
	if single := strings.TrimSpace(body.Path); single != "" {
		paths = append(paths, single)
	}
	for _, raw := range body.Paths {
		if rel := strings.TrimSpace(raw); rel != "" {
			paths = append(paths, rel)
		}
	}
	if len(paths) == 0 || len(paths) > mediaFingerprintMaxPaths {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "path 或 paths 需要 1 到 200 项"})
		return
	}
	ctx := r.Context()
	type item struct {
		Path        string `json:"path"`
		Fingerprint string `json:"fingerprint"`
		Algorithm   string `json:"algorithm"`
	}
	items := make([]item, 0, len(paths))
	for _, rel := range paths {
		full, err := a.resolveLibraryRelative(rel)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, os.ErrNotExist) {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": rel + ": " + err.Error()})
			return
		}
		fingerprint, err := parser.ContentFingerprint(ctx, full)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "FINGERPRINT_FAILED", "error": rel + ": " + err.Error()})
			return
		}
		if fingerprint == "" {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "FINGERPRINT_EMPTY", "error": rel + ": 文件没有可识别的音频负载"})
			return
		}
		items = append(items, item{Path: rel, Fingerprint: fingerprint, Algorithm: mediaFingerprintAlgorithm(fingerprint)})
	}
	if strings.TrimSpace(body.Path) != "" && len(body.Paths) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "path": items[0].Path, "fingerprint": items[0].Fingerprint, "algorithm": items[0].Algorithm,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": len(items), "items": items})
}

// mediaMetadataNormalize is POST /v1/media/metadata/normalize: normalize
// artist credits, title/album text, album types, genres and classical
// catalog numbers using pure media metadata rules.
func (a *App) mediaMetadataNormalize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Title       string   `json:"title"`
		Artist      string   `json:"artist"`
		Album       string   `json:"album"`
		AlbumArtist string   `json:"album_artist"`
		Edition     string   `json:"edition"`
		AlbumTypes  []string `json:"album_types"`
		Genres      []string `json:"genres"`
	}
	if err := decodeLimit(r, &body, 1<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if strings.TrimSpace(body.Title) == "" && strings.TrimSpace(body.Artist) == "" &&
		strings.TrimSpace(body.Album) == "" && strings.TrimSpace(body.AlbumArtist) == "" &&
		len(body.AlbumTypes) == 0 && len(body.Genres) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "至少提供一个需要规范化的字段"})
		return
	}
	if len(body.AlbumTypes) > 50 || len(body.Genres) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "album_types 或 genres 过多"})
		return
	}
	albumTypes, albumTypesValid := metadata.NormalizeAlbumTypes(body.AlbumTypes)
	genres := metadata.SplitGenres(body.Genres...)
	var editionPtr *string
	if edition := strings.TrimSpace(body.Edition); edition != "" {
		editionPtr = &edition
	}
	displayName, resolvedEdition, resolvedTypes := metadata.AlbumDisplay(body.Album, editionPtr, albumTypes, true)
	catalogs := classical.ParseCatalogs(body.Title)
	catalogViews := make([]mediaClassicalCatalogView, 0, len(catalogs))
	for _, entry := range catalogs {
		catalogViews = append(catalogViews, mediaClassicalCatalogView{
			System: entry.System, Number: entry.Number, Partial: entry.Partial,
			Start: entry.Start, Length: entry.Length,
		})
	}
	var edition any
	if resolvedEdition != nil {
		edition = *resolvedEdition
	}
	if resolvedTypes == nil {
		resolvedTypes = []string{}
	}
	canonicalArtists := metadata.CanonicalArtistNames(body.Artist)
	if canonicalArtists == nil {
		canonicalArtists = []string{}
	}
	roleArtists := metadata.SplitRoleCreditNames(body.Artist)
	if roleArtists == nil {
		roleArtists = []string{}
	}
	featuredArtists := metadata.TitleFeaturedArtists(body.Title)
	if featuredArtists == nil {
		featuredArtists = []string{}
	}
	if genres == nil {
		genres = []string{}
	}
	roleArtists = append([]string(nil), roleArtists...)
	canonicalArtists = append([]string(nil), canonicalArtists...)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                      true,
		"title":                   metadata.NormalizeValue(body.Title),
		"canonical_artists":       canonicalArtists,
		"canonical_track_artist":  metadata.CanonicalTrackArtist(body.Artist),
		"role_artist_names":       roleArtists,
		"title_featured_artists":  featuredArtists,
		"compilation_placeholder": metadata.IsCompilationPlaceholder(body.AlbumArtist) || metadata.IsCompilationPlaceholder(body.Artist),
		"album_display":           displayName,
		"edition":                 edition,
		"album_types":             resolvedTypes,
		"album_types_valid":       albumTypesValid,
		"genres":                  genres,
		"classical_genre":         metadata.HasClassicalGenre(genres),
		"classical_catalogs":      catalogViews,
	})
}

// mediaTitlesCompare is POST /v1/media/titles/compare: report recording
// version and album qualifier conflicts between an expected track and a
// candidate, using the same rules as the stream selection engine.
func (a *App) mediaTitlesCompare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		ExpectedTitle  string `json:"expected_title"`
		CandidateTitle string `json:"candidate_title"`
		ExpectedAlbum  string `json:"expected_album"`
		CandidateAlbum string `json:"candidate_album"`
	}
	if err := decodeLimit(r, &body, 1<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	expectedTitle := strings.TrimSpace(body.ExpectedTitle)
	candidateTitle := strings.TrimSpace(body.CandidateTitle)
	if expectedTitle == "" || candidateTitle == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要非空的 expected_title 与 candidate_title"})
		return
	}
	expectedText := expectedTitle
	if album := strings.TrimSpace(body.ExpectedAlbum); album != "" && normalizeKey(album) != normalizeKey(expectedTitle) {
		expectedText += " " + album
	}
	expectedTokens := songversion.Tokens(expectedTitle)
	candidateTokens := songversion.Tokens(candidateTitle)
	if expectedTokens == nil {
		expectedTokens = []string{}
	}
	if candidateTokens == nil {
		candidateTokens = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"expected_tokens":  expectedTokens,
		"candidate_tokens": candidateTokens,
		"title_equal":      songversion.Equal(expectedTitle, candidateTitle),
		"title_conflict":   songversion.Conflict(expectedTitle, candidateTitle),
		"album_conflict":   songversion.AlbumConflict(expectedText, body.CandidateAlbum),
	})
}
