// Media endpoints: NCM decryption, FLAC tag read/write and LRC
// sidecar/embedded lyrics. These are synchronous handlers, not queue
// tasks: decryption is CPU work on a file already inside the state
// directory (Python decrypt_ncm likewise works on a local file, not a
// download), and tag/lyrics edits are single-file rewrites.
//
// OpenCC is deliberately absent here: the Python side converts
// traditional to simplified Chinese through the opencc package, whose
// dictionaries ship inside that package, not in this repository (a repo
// grep finds no .ocd dictionary file and no Go OpenCC implementation).
// A conversion endpoint without the dictionary data would be a fake, so
// none is provided; see the Phase 3 slice 7 notes in MIGRATION_PLAN.md.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/ncm"
	"github.com/wsdbb72/MusicOps/native/core/internal/wavflac"
)

// ---------------------------------------------------------------------------
// NCM decryption
//
// POST /v1/library/ncm/decrypt {"source": "incoming/foo.ncm"}
//
// The source must already be inside the state directory (resolveInDir
// rejects escapes, including through symlinks) and must end in .ncm. The
// decrypted audio is written to incoming/<stem>.<format> — the same
// incoming/ directory /v1/audio/release reads from, so a decrypted file
// can proceed to the library through the normal verified release path.
// It is a new work copy, never the source: the source file is hashed
// before and after and must be unchanged, the output name always carries
// the decrypted format (never .ncm), and an existing output with
// different bytes is a 409, not an overwrite. When a system decoder is
// available the decrypted output is fully decoded before it is renamed
// into place, matching the transcode proof; without a decoder the result
// is honestly reported as structural-only and still requires validation
// by /v1/audio/release (Python decrypt_ncm returns REQUIRES_VALIDATION
// for the same reason). The embedded cover is reported (presence +
// SHA-256) but not written out: there is no cover-file naming contract,
// and inventing one would strand files the library never reads.
func (a *App) decryptNCM(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string `json:"source"`
	}
	if err := decode(r, &body); err != nil || strings.TrimSpace(body.Source) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	source, err := a.resolveLibraryPath(body.Source)
	if err != nil || !strings.EqualFold(filepath.Ext(source), ".ncm") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > audiorelease.MaxAudioBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	before, err := hashFile(source)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	data, err := os.ReadFile(source)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	result, err := ncm.Decrypt(data)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "NCM_DECRYPT_FAILED", "error": err.Error()})
		return
	}
	// The source must be untouched by the decrypt.
	if after, err := hashFile(source); err != nil || after != before {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_SOURCE_CHANGED"})
		return
	}
	stem := strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	output := filepath.Join(filepath.Dir(source), stem+"."+result.Format)
	if output == source {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "NCM_CONFLICT"})
		return
	}
	outputHash := sha256.Sum256(result.Audio)
	outputDigest := hex.EncodeToString(outputHash[:])
	// Compare the existing output by streaming hash: reading a whole audio
	// file into memory just to detect a replay is not bounded by anything.
	if info, statErr := os.Stat(output); statErr == nil {
		if !info.Mode().IsRegular() {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "NCM_CONFLICT", "error": "decrypted output already exists with different content"})
			return
		}
		if sum, hashErr := hashFile(output); hashErr == nil && sum == outputDigest {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "replayed": true, "output": output, "format": result.Format, "source_sha256": before, "output_sha256": outputDigest, "metadata": ncmMetadataView(result.Metadata), "has_cover": len(result.Cover) > 0, "cover_sha256": coverDigest(result.Cover), "decode_state": "replayed", "validation_state": "pending"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "NCM_CONFLICT", "error": "decrypted output already exists with different content"})
		return
	} else if !errors.Is(statErr, os.ErrNotExist) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_UNAVAILABLE"})
		return
	}
	// Write through a temp file in the same directory plus rename, so a
	// failed decrypt or decode never leaves a partial output behind.
	temp, err := os.CreateTemp(filepath.Dir(output), ".ncm-decrypt-*")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_UNAVAILABLE"})
		return
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err := temp.Write(result.Audio); err != nil {
		temp.Close()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_UNAVAILABLE"})
		return
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_UNAVAILABLE"})
		return
	}
	if err := temp.Close(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_UNAVAILABLE"})
		return
	}
	decodeState := "structural"
	if decoder := audiorelease.SystemDecoder(); decoder != nil {
		if err := decoder(r.Context(), tempName); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "AUDIO_REJECTED", "error": "decrypted audio did not fully decode"})
			return
		}
		decodeState = "decoded"
	}
	if err := renameFileWithRetry(tempName, output); err != nil {
		if errors.Is(err, os.ErrExist) {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "NCM_CONFLICT"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_UNAVAILABLE"})
		return
	}
	if after, err := hashFile(source); err != nil || after != before {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "NCM_SOURCE_CHANGED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "output": output, "format": result.Format, "source_sha256": before, "output_sha256": outputDigest,
		"metadata": ncmMetadataView(result.Metadata), "has_cover": len(result.Cover) > 0, "cover_sha256": coverDigest(result.Cover),
		"decode_state": decodeState, "validation_state": "pending",
	})
}

func ncmMetadataView(meta ncm.Metadata) map[string]any {
	artists := make([]string, 0, len(meta.Artist))
	for _, artist := range meta.Artist {
		artists = append(artists, artist.Name)
	}
	return map[string]any{
		"title": meta.MusicName, "artists": artists, "album": meta.Album,
		"album_id": meta.AlbumID, "format": meta.Format, "duration_ms": meta.Duration,
		"bitrate": meta.Bitrate, "alias": meta.Alias,
	}
}

func coverDigest(cover []byte) string {
	if len(cover) == 0 {
		return ""
	}
	sum := sha256.Sum256(cover)
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// FLAC tags
//
// GET  /v1/library/tags?path=incoming/song.flac
// POST /v1/library/tags {"path": "...", "tags": {...}}
//
// Only FLAC is supported, matching what flactags can actually read and
// write; any other format is refused with UNSUPPORTED_FORMAT instead of
// pretending mutagen-style multi-format editing exists. The field
// whitelist mirrors Python tags.py SUPPORTED (title, artist, album,
// albumartist, tracknumber, discnumber, date, genre, composer, lyrics);
// an unknown field is a 400. A write copies the original to a backup
// temp file first, rewrites through flactags (temp file + rename, other
// metadata blocks — including picture/cover blocks — and audio bytes
// preserved verbatim), then reads the file back and compares every
// requested field; on a read-back mismatch the backup is restored and
// the write reports TAG_READBACK_MISMATCH, matching Python
// apply_tag_changes. A hardlinked file is refused, as in Python
// (HARDLINK_EDIT_FORBIDDEN).

// tagFieldWhitelist maps the JSON field name to the canonical Vorbis
// comment key.
var tagFieldWhitelist = map[string]string{
	"title": "TITLE", "artist": "ARTIST", "album": "ALBUM", "albumartist": "ALBUMARTIST",
	"tracknumber": "TRACKNUMBER", "discnumber": "DISCNUMBER", "date": "DATE",
	"genre": "GENRE", "composer": "COMPOSER", "lyrics": "LYRICS",
}

func (a *App) libraryTags(w http.ResponseWriter, r *http.Request) {
	path, err := a.resolveLibraryPath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		tags, err := flactags.ReadMetadata(path)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "TAG_READ_FAILED", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "tags": tagView(tags), "stream_info": streamInfoView(tags.StreamInfo), "identity_confirmed": false})
	case ".wav":
		described, err := wavflac.ReadDescription(path)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "TAG_READ_FAILED", "error": err.Error(), "identity_confirmed": false})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "tags": wavTagView(described), "tag_source": described.Source, "identity_confirmed": false, "note": "这是 WAV 里原来的标签，还不是目录确认的发行身份。"})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
	}
}

func wavTagView(tags wavflac.Tags) map[string]any {
	artists := []string{}
	if tags.Artist != "" {
		artists = []string{tags.Artist}
	}
	return map[string]any{
		"title": tags.Title, "artist": artists, "album": tags.Album,
		"date": tags.Date, "genre": tags.Genre, "tracknumber": tags.Track,
		"comment": tags.Comment, "encoder": tags.Encoder,
	}
}

// tagView is the API view of one file's tags. composer and discnumber have no
// named field on Tags, so they come from Raw: the completion writes them and
// the page must be able to show what was written.
func tagView(tags *flactags.Tags) map[string]any {
	return map[string]any{
		"title": tags.Title, "artist": fileArtistValues(tags), "album": tags.Album,
		"albumartist": tags.AlbumArtist, "tracknumber": tags.TrackNumber,
		"discnumber": firstTagValue(tags.Raw, "DISCNUMBER"),
		"date":       tags.Date, "genre": tags.Genre,
		"composer": firstTagValue(tags.Raw, "COMPOSER"),
		"lyrics":   tags.Lyrics, "raw": tags.Raw,
	}
}

func firstTagValue(raw map[string][]string, key string) string {
	if values := raw[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func streamInfoView(info flactags.StreamInfo) map[string]any {
	return map[string]any{
		"sample_rate": info.SampleRate, "channels": info.Channels,
		"bits_per_sample": info.BitsPerSample, "total_samples": info.TotalSamples,
	}
}

func (a *App) refreshPublishedDigests(paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	_, err := audiorelease.RefreshPathDigests(a.engine, paths)
	if err != nil {
		return err
	}
	a.invalidateLibraryAutomationScanEntries(paths...)
	a.invalidatePlaylistLibraryCache()
	return nil
}

func (a *App) saveLibraryTags(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string                     `json:"path"`
		Tags map[string]json.RawMessage `json:"tags"`
	}
	if err := decode(r, &body); err != nil || strings.TrimSpace(body.Path) == "" || len(body.Tags) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	path, err := a.resolveLibraryPath(body.Path)
	if err != nil || !strings.EqualFold(filepath.Ext(path), ".flac") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if err := checkNotHardlinked(path); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "HARDLINK_EDIT_FORBIDDEN", "error": err.Error()})
		return
	}
	updates, err := parseTagUpdates(body.Tags)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	backup, err := backupFile(path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "TAG_UNAVAILABLE"})
		return
	}
	fail := func(status int, code string, cause error) {
		restored, resultErr := restoreBackupOnFailure(path, backup, cause)
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "restored": restored, "error": resultErr.Error()})
	}
	if err := writeFLACTags(path, updates); err != nil {
		fail(http.StatusUnprocessableEntity, "TAG_WRITE_FAILED", err)
		return
	}
	tags, err := flactags.ReadMetadata(path)
	if err != nil {
		fail(http.StatusInternalServerError, "TAG_READ_FAILED", err)
		return
	}
	if err := a.refreshPublishedDigests(path); err != nil {
		fail(http.StatusInternalServerError, "RELEASE_REFRESH_FAILED", err)
		return
	}
	_ = os.Remove(backup)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "tags": tagView(tags), "stream_info": streamInfoView(tags.StreamInfo)})
}

// parseTagUpdates validates the whitelist and decodes each value. A value
// may be a string, a number (tracknumber) or an array of strings; an
// empty string/array deletes the key, matching Python's "empty values
// remove the tag" rule.
func parseTagUpdates(raw map[string]json.RawMessage) (map[string][]string, error) {
	updates := map[string][]string{}
	for field, value := range raw {
		key, ok := tagFieldWhitelist[field]
		if !ok {
			return nil, fmt.Errorf("unsupported field %q", field)
		}
		var single string
		var multi []string
		var number json.Number
		switch {
		case json.Unmarshal(value, &multi) == nil:
			for _, item := range multi {
				if !utf8.ValidString(item) {
					return nil, fmt.Errorf("field %q is not valid UTF-8", field)
				}
			}
		case json.Unmarshal(value, &single) == nil:
			if !utf8.ValidString(single) {
				return nil, fmt.Errorf("field %q is not valid UTF-8", field)
			}
			multi = []string{single}
		case json.Unmarshal(value, &number) == nil:
			multi = []string{number.String()}
		default:
			return nil, fmt.Errorf("field %q must be a string, number or array of strings", field)
		}
		if field == "tracknumber" {
			track, err := parseTrackNumberValue(multi)
			if err != nil {
				return nil, err
			}
			if track == 0 && len(multi) > 0 && strings.TrimSpace(multi[0]) != "" {
				return nil, fmt.Errorf("field %q is not a track number", field)
			}
			if track > 0 {
				multi = []string{strconv.Itoa(track)}
			} else {
				multi = nil
			}
		}
		updates[key] = multi
	}
	return updates, nil
}

// parseTrackNumberValue reads the leading integer of "3" or "3/12".
func parseTrackNumberValue(values []string) (int, error) {
	if len(values) == 0 {
		return 0, nil
	}
	text := strings.TrimSpace(values[0])
	if i := strings.IndexByte(text, '/'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	if text == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid track number %q", values[0])
	}
	return n, nil
}

// tagWriteError marks failures that must restore the backup.
type tagWriteError struct {
	code    string
	status  int
	restore bool
	err     error
}

func (e *tagWriteError) Error() string { return e.err.Error() }

// writeFLACTags applies updates to one FLAC file with a backup and a
// read-back check. updates maps canonical Vorbis keys to values; a nil
// or empty value deletes the key.
func writeFLACTags(path string, updates map[string][]string) error {
	unlock := lockGenericTagPath(path)
	defer unlock()
	// 统一入口兜底：ARTIST 只保存主艺人，多歌手列表写入 ARTISTS 多值标签；
	// ALBUMARTIST 只保留主艺人，多歌手列表写入 ALBUMARTISTS（Navidrome 用来
	// 把合作专辑挂到每位歌手主页）。Plex 不拆分 " / " 且会把重复 ARTIST 注释
	// 用 ";" 拼进 originalTitle，只有单值主艺人能让 Plex 识别出干净歌手名。
	normalized := make(map[string][]string, len(updates)+2)
	for key, values := range updates {
		normalized[key] = append([]string(nil), values...)
	}
	var artists []string
	if artistValues, ok := normalized["ARTIST"]; ok {
		if len(artistValues) == 0 {
			normalized["ARTISTS"] = nil
		} else {
			artists = normalizedArtistValues(artistValues)
			if list, okList := normalized["ARTISTS"]; okList && len(list) > 0 {
				if parsed := normalizedArtistValues(list); len(parsed) > 0 {
					artists = parsed
				}
			}
			if len(artists) > 0 {
				normalized["ARTIST"] = []string{artistDisplayCredit(artists)}
				if len(artists) > 1 {
					normalized["ARTISTS"] = append([]string(nil), artists...)
				} else {
					normalized["ARTISTS"] = nil
				}
			}
		}
	}
	if albumArtistValues, ok := normalized["ALBUMARTIST"]; ok && len(albumArtistValues) > 0 {
		if primary := primaryAlbumArtistValue(albumArtistValues...); primary != "" {
			normalized["ALBUMARTIST"] = []string{primary}
		}
	}
	if albumArtistsValues, ok := normalized["ALBUMARTISTS"]; ok {
		if parsed := normalizedArtistValues(albumArtistsValues); len(parsed) > 1 {
			normalized["ALBUMARTISTS"] = parsed
		} else {
			normalized["ALBUMARTISTS"] = nil
		}
	} else if len(artists) > 1 {
		normalized["ALBUMARTISTS"] = append([]string(nil), artists...)
	}
	updates = normalized
	if err := checkNotHardlinked(path); err != nil {
		return &tagWriteError{code: "HARDLINK_EDIT_FORBIDDEN", status: http.StatusConflict, err: err}
	}
	current, err := flactags.ReadFile(path)
	if err != nil {
		return &tagWriteError{code: "TAG_READ_FAILED", status: http.StatusUnprocessableEntity, err: err}
	}
	merged := map[string][]string{}
	for key, values := range current.Raw {
		merged[key] = append([]string(nil), values...)
	}
	for key, values := range updates {
		if len(values) == 0 {
			delete(merged, key)
			switch key {
			case "ALBUMARTIST":
				delete(merged, "ALBUMARTISTS")
				deleteAlbumArtistAliasTags(merged)
			case "ARTIST":
				delete(merged, "ARTISTS")
				deleteArtistAliasTags(merged)
			}
		} else {
			merged[key] = append([]string(nil), values...)
			switch key {
			case "ALBUMARTIST", "ALBUMARTISTS":
				if !allTagValuesGarbage("ALBUMARTIST", values) {
					deleteAlbumArtistAliasTags(merged)
				}
			case "ARTIST":
				if !allTagValuesGarbage("ARTIST", values) {
					// The canonical multi-value form lives in ARTISTS and the
					// display credit lives in ARTIST; drop legacy aliases.
					deleteArtistAliasTags(merged)
				}
			}
		}
	}
	// Keep the backup beside the file (same filesystem) so a restore is a
	// rename away; it is removed on success.
	backup, err := backupFile(path)
	if err != nil {
		return &tagWriteError{code: "TAG_UNAVAILABLE", status: http.StatusInternalServerError, err: err}
	}
	if err := flactags.Write(path, flactags.Tags{Raw: merged}); err != nil {
		// flactags.Write itself uses a same-directory temporary file and does
		// not replace the original until the complete rewrite is durable.
		_ = os.Remove(backup)
		return &tagWriteError{code: "TAG_WRITE_FAILED", status: http.StatusUnprocessableEntity, restore: true, err: err}
	}
	after, err := flactags.ReadFile(path)
	if err != nil {
		if restoreErr := restoreBackup(path, backup); restoreErr != nil {
			err = errors.Join(err, restoreErr)
		}
		return &tagWriteError{code: "TAG_READBACK_MISMATCH", status: http.StatusInternalServerError, restore: true, err: err}
	}
	for key, want := range updates {
		got := after.Raw[key]
		if len(want) == 0 {
			if len(got) != 0 {
				err := fmt.Errorf("field %s was not deleted", key)
				if restoreErr := restoreBackup(path, backup); restoreErr != nil {
					err = errors.Join(err, restoreErr)
				}
				return &tagWriteError{code: "TAG_READBACK_MISMATCH", status: http.StatusInternalServerError, restore: true, err: err}
			}
			continue
		}
		if len(got) != len(want) {
			err := fmt.Errorf("field %s read back differently", key)
			if restoreErr := restoreBackup(path, backup); restoreErr != nil {
				err = errors.Join(err, restoreErr)
			}
			return &tagWriteError{code: "TAG_READBACK_MISMATCH", status: http.StatusInternalServerError, restore: true, err: err}
		}
		for i := range want {
			if got[i] != want[i] {
				err := fmt.Errorf("field %s read back differently", key)
				if restoreErr := restoreBackup(path, backup); restoreErr != nil {
					err = errors.Join(err, restoreErr)
				}
				return &tagWriteError{code: "TAG_READBACK_MISMATCH", status: http.StatusInternalServerError, restore: true, err: err}
			}
		}
	}
	_ = os.Remove(backup)
	return nil
}

func writeTagError(w http.ResponseWriter, err error) {
	var tagErr *tagWriteError
	if errors.As(err, &tagErr) {
		writeJSON(w, tagErr.status, map[string]any{"ok": false, "code": tagErr.code, "error": tagErr.err.Error()})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "TAG_UNAVAILABLE"})
}

// backupFileHook 仅供测试观察整文件备份是否发生；生产为 nil。
var backupFileHook func(string)

// backupFile copies path to a temp file in the same directory and returns
// the temp path. The caller removes it on success.
func backupFile(path string) (string, error) {
	if backupFileHook != nil {
		backupFileHook(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("backup: %s is not a regular file", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".musicops-backup-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := func(cause error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", cause
	}
	if written, err := tmp.Write(data); err != nil {
		return cleanup(err)
	} else if written != len(data) {
		return cleanup(fmt.Errorf("backup: wrote %d of %d bytes", written, len(data)))
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return tmpName, nil
}

// restoreBackup atomically replaces path with the backup copy. A failed
// restore leaves both the current path and the backup untouched. On success
// the backup is removed, so callers never delete it before restoration has
// actually committed.
func restoreBackup(path, backup string) error {
	data, err := os.ReadFile(backup)
	if err != nil {
		return fmt.Errorf("restore backup: read %s: %w", backup, err)
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(backup); err == nil {
		mode = info.Mode().Perm()
	} else {
		return fmt.Errorf("restore backup: stat %s: %w", backup, err)
	}
	if err := replaceFileAtomically(path, data, mode); err != nil {
		return fmt.Errorf("restore backup: %w", err)
	}
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("restore backup: remove committed backup %s: %w", backup, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// LRC lyrics
//
// GET  /v1/library/lyrics?path=incoming/song.flac
// POST /v1/library/lyrics {"path": "...", "text": "...", "sidecar": true, "embed": false}
//
// The text must parse (lrc.Parse); a document with no valid timed line
// is a 400. On write the text is normalized the way Python player_lrc
// normalizes it: the [offset:] value is folded into the timestamps
// (players disagree on its sign or ignore it) and the output is
// canonical [mm:ss.cc] lines, so sidecar and embedded copies always hold
// the same timeline. The sidecar is "<audio>.lrc" next to the audio file
// (Plex/Navidrome read it); embedding writes the same normalized text
// into the FLAC LYRICS Vorbis comment (Roon/Navidrome read it) through
// the same backup + read-back path as tag writes. Embedding is FLAC-only
// — flactags is the only tag writer this process has — and a non-FLAC
// embed request is refused honestly instead of pretending to embed.
// The sidecar write overwrites an existing sidecar: this endpoint is the
// user-directed edit path, unlike lrc.WriteSidecar, which refuses to
// overwrite a different sidecar and exists for merge-time safety.

// lyricView is the parsed form of one lyric source.
func lyricView(text string) (map[string]any, error) {
	parsed, err := lrc.Parse(text)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"text": parsed.Format(), "lines": parsed.Lines, "meta": parsed.Meta,
		"offset_ms": parsed.OffsetMS, "malformed": parsed.Malformed,
	}, nil
}

func (a *App) libraryLyrics(w http.ResponseWriter, r *http.Request) {
	path, err := a.resolveLibraryPath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	var sidecar any
	if parsed, err := lrc.ReadSidecar(path); err == nil {
		view, err := lyricView(parsed.Format())
		if err == nil {
			sidecar = view
		}
	}
	var embedded any
	embeddedNote := ""
	if strings.EqualFold(filepath.Ext(path), ".flac") {
		if tags, err := flactags.ReadMetadata(path); err == nil && strings.TrimSpace(tags.Lyrics) != "" {
			view, err := lyricView(tags.Lyrics)
			if err == nil {
				embedded = view
			} else {
				embedded = map[string]any{"text": tags.Lyrics, "synchronized": false}
			}
		}
	} else {
		embeddedNote = "embedded lyrics are only supported for FLAC"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "sidecar": sidecar, "embedded": embedded, "embedded_note": embeddedNote})
}

func (a *App) saveLibraryLyrics(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path    string `json:"path"`
		Text    string `json:"text"`
		Sidecar bool   `json:"sidecar"`
		Embed   bool   `json:"embed"`
	}
	if err := decode(r, &body); err != nil || strings.TrimSpace(body.Path) == "" || (!body.Sidecar && !body.Embed) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if hasMaskedLyrics(body.Text) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "MASKED_LYRICS", "error": "歌词含 * 占位符；请使用完整歌词后重试"})
		return
	}
	path, err := a.resolveLibraryPath(body.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if body.Embed && !strings.EqualFold(filepath.Ext(path), ".flac") {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "UNSUPPORTED_FORMAT", "error": "embedded lyrics are only supported for FLAC"})
		return
	}
	if body.Embed {
		if err := checkNotHardlinked(path); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "HARDLINK_EDIT_FORBIDDEN", "error": err.Error()})
			return
		}
	}
	var (
		text      string
		lineCount int
	)
	if lrc.IsInstrumentalLyrics(body.Text) || lrc.IsInstrumentalPlaceholderLyrics(body.Text) {
		// 放行纯音乐固定两行与纯音乐占位，统一规范为两行标准格式。
		text = lrc.InstrumentalLyricsText
		lineCount = 2
	} else {
		parsed, parseErr := lrc.Parse(body.Text)
		if parseErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_LRC", "error": parseErr.Error()})
			return
		}
		// 原位折叠 [offset:] 并保留所有无时间戳双语译文行，避免 lrc.Format 丢弃译文。
		folded := lrc.FoldOffsetPreservingLines(body.Text)
		text = lrc.AppendMusicOpsLyricsAttribution(folded)
		if _, verifyErr := lrc.Parse(text); verifyErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LYRICS_UNAVAILABLE"})
			return
		}
		lineCount = len(parsed.Lines)
	}
	backup := ""
	if body.Embed {
		if backup, err = backupFile(path); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "TAG_UNAVAILABLE"})
			return
		}
	}
	failEmbed := func(cause error) {
		restored, resultErr := restoreBackupOnFailure(path, backup, cause)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "LYRICS_WRITE_FAILED", "restored": restored, "error": resultErr.Error()})
	}
	sidecarWritten, embedded := false, false
	// 先执行内嵌歌词并在失败时回滚音频备份，避免 sidecar 已落盘但内嵌失败导致回执与磁盘不一致。
	if body.Embed {
		if err := writeFLACTags(path, map[string][]string{"LYRICS": {text}}); err != nil {
			failEmbed(err)
			return
		}
		if err := a.refreshPublishedDigests(path); err != nil {
			failEmbed(err)
			return
		}
		embedded = true
	}
	if body.Sidecar {
		if err := writeSidecarOverwrite(path, text); err != nil {
			if embedded && backup != "" {
				restored, resultErr := restoreBackupOnFailure(path, backup, err)
				if restored {
					_ = a.refreshPublishedDigests(path)
				}
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LYRICS_UNAVAILABLE", "restored": restored, "error": resultErr.Error()})
				return
			}
			if backup != "" {
				_ = os.Remove(backup)
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "LYRICS_UNAVAILABLE", "error": err.Error()})
			return
		}
		sidecarWritten = true
	}
	if backup != "" {
		_ = os.Remove(backup)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "text": text, "sidecar_written": sidecarWritten, "embedded": embedded, "lines": lineCount})
}

// writeSidecarOverwrite writes normalized LRC text to "<audio>.lrc"
// through a temp file plus rename, replacing an existing sidecar. This
// is the user-directed edit path; lrc.WriteSidecar's refusal to
// overwrite exists for merge-time safety and is not used here.
func writeSidecarOverwrite(audioPath, text string) error {
	sidecar := lrc.SidecarPath(audioPath)
	dir := filepath.Dir(sidecar)
	tmp, err := os.CreateTemp(dir, ".lrc-*")
	if err != nil {
		return fmt.Errorf("lrc: create temp sidecar in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.WriteString(tmp, text); err != nil {
		tmp.Close()
		return fmt.Errorf("lrc: write temp sidecar: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("lrc: sync temp sidecar: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("lrc: close temp sidecar: %w", err)
	}
	if err := renameFileWithRetry(tmpName, sidecar); err != nil {
		return fmt.Errorf("lrc: rename temp sidecar to %s: %w", sidecar, err)
	}
	return nil
}

// streamInfoFor reads the stream parameters of one library audio file:
// FLAC STREAMINFO via flactags, WAV fmt chunk parsed directly. Anything
// else reports an error instead of guessed values.
func streamInfoFor(path, format string) (sampleRate uint32, channels int, bits int, err error) {
	switch strings.ToLower(format) {
	case "flac":
		tags, err := flactags.ReadMetadata(path)
		if err != nil {
			return 0, 0, 0, err
		}
		return tags.StreamInfo.SampleRate, tags.StreamInfo.Channels, tags.StreamInfo.BitsPerSample, nil
	case "wav":
		return wavStreamInfo(path)
	default:
		return 0, 0, 0, fmt.Errorf("no stream info for format %q", format)
	}
}

// wavStreamInfo parses the fmt chunk of a WAV file by walking RIFF chunks so
// leading metadata chunks (JUNK, bext, LIST, etc.) do not shift offsets.
func wavStreamInfo(path string) (uint32, int, int, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return 0, 0, 0, err
	}
	fileSize := stat.Size()
	var riff [12]byte
	if _, err := io.ReadFull(file, riff[:]); err != nil {
		return 0, 0, 0, errors.New("file too short for a WAV header")
	}
	if string(riff[0:4]) != "RIFF" || string(riff[8:12]) != "WAVE" {
		return 0, 0, 0, errors.New("not a WAV file")
	}
	offset := int64(12)
	for offset+8 <= fileSize {
		var chunkHeader [8]byte
		if _, err := file.ReadAt(chunkHeader[:], offset); err != nil {
			return 0, 0, 0, errors.New("incomplete WAV chunk header")
		}
		chunkID := string(chunkHeader[0:4])
		chunkSize := int64(binary.LittleEndian.Uint32(chunkHeader[4:8]))
		dataStart := offset + 8
		if dataStart+chunkSize > fileSize {
			return 0, 0, 0, errors.New("truncated WAV chunk")
		}
		if chunkID == "fmt " {
			if chunkSize < 16 {
				return 0, 0, 0, errors.New("WAV fmt chunk too short")
			}
			var fmtBuf [16]byte
			if _, err := file.ReadAt(fmtBuf[:], dataStart); err != nil {
				return 0, 0, 0, errors.New("incomplete WAV fmt chunk")
			}
			channels := int(binary.LittleEndian.Uint16(fmtBuf[2:4]))
			rate := binary.LittleEndian.Uint32(fmtBuf[4:8])
			bits := int(binary.LittleEndian.Uint16(fmtBuf[14:16]))
			return rate, channels, bits, nil
		}
		// RIFF chunks are padded to even byte boundaries.
		next := dataStart + chunkSize + (chunkSize & 1)
		if next <= offset {
			return 0, 0, 0, errors.New("invalid WAV chunk offset")
		}
		offset = next
	}
	return 0, 0, 0, errors.New("WAV fmt chunk not found")
}

// pcmFingerprint decodes one audio file to raw s16le PCM at 44.1 kHz
// stereo (the same normalization transcode uses to prove a conversion)
// and returns its SHA-256. It needs ffmpeg; the caller reports the
// no-decoder case honestly instead of substituting a file hash.
func pcmFingerprint(ctx context.Context, path string) (string, error) {
	return pcmHash(ctx, path)
}
