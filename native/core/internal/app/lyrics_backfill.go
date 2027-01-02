package app

// Lyrics sidecar backfill: older builds wrote "<audio>.flac.lrc" (a name Roon,
// Plex and Navidrome do not read) and some files only carry the LYRICS tag.
// This pass fixes both across an existing library:
//
//	standard .lrc present  -> leave it alone (it may be the user's own file)
//	old "<audio>.flac.lrc" -> rename to "<track>.lrc", content untouched
//	LYRICS tag only        -> write "<track>.lrc" from the tag
//
// Nothing is deleted and no audio file is written. A dry run only counts.
//
// A real library takes minutes to walk (one stat per file, plus a FLAC tag
// read for every track without a sidecar), so the pass runs in the background
// and the page polls progress. One pass at a time: a second POST while one is
// running returns the running state instead of starting a competing walk.

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

// lyricsBackfillMaxFiles 默认为 0（不设文件数硬上限，避免超大曲库被静默截断）；
// 仅在显式配置或单测覆写为正数时启用上限。
var lyricsBackfillMaxFiles = 0

const (
	lyricsBackfillMaxFailed = 50
	lyricsBackfillTimeout   = 30 * time.Minute
)

type lyricsBackfillReport struct {
	Scanned     int      `json:"scanned"`
	Renamed     int      `json:"renamed"`
	Written     int      `json:"written"`
	Kept        int      `json:"kept"`
	Missing     int      `json:"missing"`
	Skipped     int      `json:"skipped"`
	DryRun      bool     `json:"dry_run"`
	Truncated   bool     `json:"truncated,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	FailedCount int      `json:"failed_count,omitempty"`
	Failed      []string `json:"failed,omitempty"`
	Changed     []string `json:"changed,omitempty"`
	Started     string   `json:"started,omitempty"`
	Finished    string   `json:"finished,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// lyricsBackfillRun is the single running (or last finished) pass.
type lyricsBackfillRun struct {
	mu      sync.Mutex
	running bool
	report  lyricsBackfillReport
	started time.Time
}

func (a *App) lyricsBackfillState() *lyricsBackfillRun {
	if a == nil {
		return &lyricsBackfillRun{}
	}
	a.lyricsBackfillMu.Lock()
	defer a.lyricsBackfillMu.Unlock()
	if a.lyricsBackfill == nil {
		a.lyricsBackfill = &lyricsBackfillRun{}
	}
	return a.lyricsBackfill
}

func (run *lyricsBackfillRun) snapshot() (bool, lyricsBackfillReport) {
	run.mu.Lock()
	defer run.mu.Unlock()
	report := run.report
	if len(run.report.Failed) > 0 {
		report.Failed = append([]string(nil), run.report.Failed...)
	}
	if len(run.report.Changed) > 0 {
		report.Changed = append([]string(nil), run.report.Changed...)
	}
	if run.started.IsZero() {
		report.Started = ""
	} else {
		report.Started = run.started.Format(time.RFC3339)
	}
	return run.running, report
}

// backfillLyricsSidecars walks the library and updates the shared report as it
// goes, so the page can show progress instead of a request that never answers.
func (a *App) backfillLyricsSidecars(ctx context.Context, root string, dryRun bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	run := a.lyricsBackfillState()
	counted := 0
	truncated := false
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		run.mu.Lock()
		run.report.Error = "音乐库目录不可用"
		run.report.Finished = time.Now().Format(time.RFC3339)
		run.mu.Unlock()
		return
	}
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if walkErr != nil {
			return nil
		}
		if entry.IsDir() {
			if shouldSkipLibraryDir(root, path, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		if !audioExtensions[ext] {
			return nil
		}
		counted++
		if lyricsBackfillMaxFiles > 0 && counted > lyricsBackfillMaxFiles {
			truncated = true
			return fs.SkipAll
		}
		standard := lrc.SidecarPath(path)
		kept := false
		if data, readErr := readSafeSidecarFile(standard, maxLyricsSidecarReadBytes); readErr == nil && lyricsTextUsable(string(data)) {
			kept = true
		}
		legacy := path + ".lrc"
		renamed, written, missing, skipped := false, false, false, false
		if !kept {
			if data, readErr := readSafeSidecarFile(legacy, maxLyricsSidecarReadBytes); readErr == nil && lyricsTextUsable(string(data)) {
				if dryRun {
					renamed = true
				} else if renameErr := renameFileWithRetry(legacy, standard); renameErr != nil {
					skipped = true
					run.mu.Lock()
					run.report.recordFailure(legacy + ": " + renameErr.Error())
					run.mu.Unlock()
				} else {
					renamed = true
				}
			} else {
				// An empty .lrc is left alone but does not count as lyrics:
				// otherwise it would block the write forever.
				text := ""
				if ext == "flac" {
					text = lyricsTagOf(path)
				}
				switch {
				case !lyricsTextUsable(text):
					missing = true
				case dryRun:
					written = true
				default:
					if writeErr := writeLyricsSidecarNoOverwrite(path, text); writeErr != nil {
						skipped = true
						run.mu.Lock()
						run.report.recordFailure(path + ": " + writeErr.Error())
						run.mu.Unlock()
					} else {
						written = true
					}
				}
			}
		}
		run.mu.Lock()
		run.report.Scanned++
		if kept {
			run.report.Kept++
		}
		if renamed {
			run.report.Renamed++
			run.report.remember(legacy + " -> " + standard)
		}
		if written {
			run.report.Written++
			run.report.remember(standard + "（按标签补写）")
		}
		if missing {
			run.report.Missing++
		}
		if skipped {
			run.report.Skipped++
		}
		run.mu.Unlock()
		return nil
	})
	run.mu.Lock()
	run.report.Finished = time.Now().Format(time.RFC3339)
	if truncated {
		run.report.Truncated = true
		run.report.Limit = lyricsBackfillMaxFiles
	}
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		run.report.Error = walkErr.Error()
	}
	run.mu.Unlock()
}

// lyricsTagOf reads the LYRICS tag without loading audio or embedded artwork.
func lyricsTagOf(path string) string {
	tags, err := readFLACTagsPrefix(path)
	if err != nil {
		return ""
	}
	text := firstTagValue(tags.Raw, "LYRICS")
	if !lyricsTextUsable(text) {
		return ""
	}
	return text
}

func readFLACTagsPrefix(path string) (*flactags.Tags, error) {
	return flactags.ReadMetadata(path)
}

func (report *lyricsBackfillReport) remember(line string) {
	if len(report.Changed) < 10 {
		report.Changed = append(report.Changed, line)
	}
}

func (report *lyricsBackfillReport) recordFailure(line string) {
	report.FailedCount++
	if len(report.Failed) < lyricsBackfillMaxFailed {
		report.Failed = append(report.Failed, line)
	}
}

// startLyricsBackfill is POST /v1/library/lyrics/backfill {dry_run}.
func (a *App) startLyricsBackfill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DryRun bool `json:"dry_run"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	run := a.lyricsBackfillState()
	run.mu.Lock()
	if run.running {
		report := run.report
		if len(run.report.Failed) > 0 {
			report.Failed = append([]string(nil), run.report.Failed...)
		}
		if len(run.report.Changed) > 0 {
			report.Changed = append([]string(nil), run.report.Changed...)
		}
		run.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "running": true, "report": report, "note": "已经有一轮在跑"})
		return
	}
	run.running = true
	run.started = time.Now()
	run.report = lyricsBackfillReport{DryRun: body.DryRun}
	run.mu.Unlock()

	root := a.libraryDir()
	a.startBackgroundContext("lyrics_backfill", func(base context.Context) {
		ctx, cancel := context.WithTimeout(base, lyricsBackfillTimeout)
		defer cancel()
		defer func() {
			run.mu.Lock()
			run.running = false
			run.mu.Unlock()
		}()
		a.backfillLyricsSidecars(ctx, root, body.DryRun)
	})
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "running": true, "report": lyricsBackfillReport{DryRun: body.DryRun}})
}

// lyricsBackfillStatus is GET /v1/library/lyrics/backfill.
func (a *App) lyricsBackfillStatus(w http.ResponseWriter, r *http.Request) {
	running, report := a.lyricsBackfillState().snapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "running": running, "report": report})
}
