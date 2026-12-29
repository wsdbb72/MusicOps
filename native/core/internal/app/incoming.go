package app

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
)

// uploadIncoming receives one audio file into incoming/. It only delivers the
// bytes: the name, extension and size are checked here, but the audio itself
// is verified later by /v1/audio/release, which is the only step that can
// put a file into the library. Nothing is written anywhere else, and an
// existing file is never overwritten.
var incomingUploadSeq atomic.Uint64

func (a *App) uploadIncoming(w http.ResponseWriter, r *http.Request) {
	limit := a.incomingAudioLimit()
	r.Body = http.MaxBytesReader(w, r.Body, limit+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "AUDIO_TOO_LARGE"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	origin := "local_import"
	if values := r.MultipartForm.Value["origin"]; len(values) > 0 && values[0] != "" {
		origin = values[0]
	}
	if origin != "manual" && origin != "local_import" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	defer file.Close()
	name := header.Filename
	if !validIncomingName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".wav", ".flac":
	default:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "AUDIO_REJECTED", "class": "audio_rejected"})
		return
	}
	if header.Size <= 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "AUDIO_REJECTED", "class": "audio_rejected"})
		return
	}
	if header.Size > limit {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "AUDIO_TOO_LARGE"})
		return
	}
	incoming := a.workPath("incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE"})
		return
	}
	// 仅在锁内登记缓存预留配额后立刻释放全局互斥锁，避免整文件拷贝阻塞其它音频写入。
	reservationID := "incoming-upload-" + strconv.FormatUint(incomingUploadSeq.Add(1), 10)
	if err := a.reserveAudioCacheDownload(reservationID, incoming, header.Size); err != nil {
		writeJSON(w, http.StatusInsufficientStorage, map[string]any{"ok": false, "code": "CACHE_LIMIT", "error": err.Error()})
		return
	}
	defer a.clearAudioCacheDownload(reservationID)
	// The name is a validated basename, so the destination is always inside
	// incoming/. O_EXCL keeps an existing delivery from being overwritten.
	out, err := os.OpenFile(filepath.Join(incoming, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "INCOMING_EXISTS"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE"})
		return
	}
	sum := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, sum), file)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		os.Remove(filepath.Join(incoming, name))
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE"})
		return
	}
	if written == 0 {
		os.Remove(filepath.Join(incoming, name))
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "AUDIO_REJECTED", "class": "audio_rejected"})
		return
	}
	if written > limit {
		os.Remove(filepath.Join(incoming, name))
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "AUDIO_TOO_LARGE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "source_name": name, "size": written, "sha256": hex.EncodeToString(sum.Sum(nil)[:]), "origin": origin,
	})
}

func (a *App) incomingAudioLimit() int64 {
	if a != nil && a.incomingLimitOverride > 0 {
		return a.incomingLimitOverride
	}
	return audiorelease.MaxAudioBytes
}

// validIncomingName accepts only a plain basename with no leading/trailing
// whitespace, directories, or separators, matching safeIncomingName used at
// release time so an uploaded file is never rejected later on publish.
func validIncomingName(name string) bool {
	return safeIncomingName(name)
}
