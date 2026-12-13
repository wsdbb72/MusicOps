package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type libraryToolFile struct {
	Path string `json:"path"`
	Rel  string `json:"rel"`
	Ext  string `json:"ext"`
	Size int64  `json:"size"`
}

// scanLibraryToolsHandler 扫描曲库中所有 .wav/.ape（待转 FLAC）与 .ncm（待解密）文件。
func (a *App) scanLibraryToolsHandler(w http.ResponseWriter, r *http.Request) {
	root := a.libraryDir()
	if strings.TrimSpace(root) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "wav_ape": []libraryToolFile{}, "ncm": []libraryToolFile{}})
		return
	}
	wavApe := []libraryToolFile{}
	ncm := []libraryToolFile{}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if r != nil && r.Context().Err() != nil {
			return r.Context().Err()
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if shouldSkipLibraryDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".wav" && ext != ".ape" && ext != ".ncm" {
			return nil
		}
		info, statErr := d.Info()
		size := int64(0)
		if statErr == nil {
			size = info.Size()
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "" {
			rel = d.Name()
		}
		item := libraryToolFile{Path: path, Rel: rel, Ext: ext, Size: size}
		if ext == ".ncm" {
			ncm = append(ncm, item)
		} else {
			wavApe = append(wavApe, item)
		}
		return nil
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"wav_ape":       wavApe,
		"wav_ape_count": len(wavApe),
		"ncm":           ncm,
		"ncm_count":     len(ncm),
	})
}
