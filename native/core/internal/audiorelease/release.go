// Package audiorelease copies one verified audio file into this process's library.
// A torrent payload, a fixture marker, or a failed check never becomes a download.
// Production verification stays false: this is file acceptance, not a live-site receipt.
// A local file that was never fetched from a tracker or streaming service is not
// a download either: Downloaded stays false for every local import.
package audiorelease

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/pathcomponent"
)

// MaxAudioBytes is the largest single audio file the manually authenticated
// import and release paths accept. It matches the internally generated
// staging ceiling so a legitimate 44.1/48 kHz FLAC is not forced through
// lossy downsampling merely to fit an arbitrary 32 MiB multipart limit.
const MaxAudioBytes = 320 << 20

// MaxStagedAudioBytes is the separate ceiling for internal download staging.
const MaxStagedAudioBytes = 320 << 20

type releasePathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	releasePathLocksMu sync.Mutex
	releasePathLocks   = map[string]*releasePathLockEntry{}
	// Test seams. Production leaves both nil. They are assigned before a test
	// starts its goroutines and cleared after they finish.
	releaseAfterPathScan      func()
	restoreAfterTargetRemoved func()
)

var (
	ErrRejected = errors.New("audio rejected")
	ErrMissing  = errors.New("audio file missing")
	ErrTool     = errors.New("audio decoder missing")
	ErrConflict = errors.New("library release conflict")
)

// Decoder checks one file that already passed the container rules.
// A nil decoder means the host has no ffmpeg/ffprobe; the file is then
// accepted on its structural check alone and DecodeState stays "structural".
// WAV and FLAC share this rule: the container check always runs, and a
// decoder only upgrades the check to a full decode.
type Decoder func(context.Context, string) error

// Request names one file already stored under Incoming. Library is this process's
// own library directory, never an arbitrary user music root.
// Origin says how the file reached Incoming: "manual" when a person placed it by
// hand, "local_import" otherwise. An empty Origin means "local_import".
type Request struct {
	RequestID        string
	RootID           string
	Artist           string
	FolderArtist     string
	Album            string
	Title            string
	Track            int
	SourceName       string
	Origin           string
	Incoming         string
	Library          string
	Decoder          Decoder
	InternalDownload bool
	TorrentManaged   bool
	// ReplacePath authorizes replacing this exact library file. The release path
	// still computes the destination independently and will not overwrite any
	// other existing file.
	ReplacePath string
	// TargetPath pins an authorized replacement to its existing library path.
	// Upgrades may improve tags and therefore compute a different artist/album
	// folder; the caller explicitly chooses the old path to keep one recording
	// identity while replacing its bytes.
	TargetPath string
}

// Result is the file outcome. Downloaded stays false: the bytes were verified
// from a local file, never fetched from a tracker or streaming service.
// Origin and SourceName record how the file reached Incoming, so a library file
// can be traced back to its source.
type Result struct {
	RequestID          string `json:"request_id"`
	RootID             string `json:"root_id"`
	Format             string `json:"format,omitempty"`
	DecodeState        string `json:"decode_state,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	Origin             string `json:"origin,omitempty"`
	SourceName         string `json:"source_name,omitempty"`
	Verified           bool   `json:"verified"`
	LibraryPublished   bool   `json:"library_published"`
	Downloaded         bool   `json:"downloaded"`
	SourcePreserved    bool   `json:"source_preserved"`
	Replayed           bool   `json:"replayed"`
	ProductionVerified bool   `json:"production_verified"`
	Class              string `json:"class,omitempty"`
	// Created reports that this very call wrote the library file. It is false
	// when the call adopted identical bytes already at the destination (another
	// root's file or the user's own audio) or replayed a committed record, so a
	// caller rolling back must never delete such a file.
	Created bool `json:"-"`
}

type record struct {
	RequestID        string `json:"request_id"`
	RootID           string `json:"root_id"`
	Track            int    `json:"track,omitempty"`
	Path             string `json:"path"`
	SHA256           string `json:"sha256"`
	Format           string `json:"format"`
	DecodeState      string `json:"decode_state"`
	Origin           string `json:"origin,omitempty"`
	SourceName       string `json:"source_name,omitempty"`
	State            string `json:"state"`
	Verified         bool   `json:"verified"`
	LibraryPublished bool   `json:"library_published"`
	// Library is the absolute library root the file was published under.
	// Records written before it existed leave it empty, and readers fall
	// back to the old library-audio derivation. It lets the library
	// directory move without orphaning old records: every record resolves
	// against its own root.
	Library string `json:"library,omitempty"`
	// Downloaded is retained only so records written before the local-import
	// correction still decode. New records always leave it false: a verified
	// local import is not a download.
	Downloaded     bool         `json:"downloaded"`
	TorrentManaged bool         `json:"torrent_managed,omitempty"`
	IndexedStat    *indexedStat `json:"indexed_stat,omitempty"`
	// AliasedFrom preserves the publication moved into duplicate quarantine.
	// A later merge restore uses it to put the original request identity back
	// on the restored path.
	AliasedFrom      *aliasOrigin `json:"aliased_from,omitempty"`
	AliasOfRequestID string       `json:"alias_of_request_id,omitempty"`
}

type aliasOrigin struct {
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Format      string `json:"format"`
	DecodeState string `json:"decode_state"`
	Origin      string `json:"origin,omitempty"`
	SourceName  string `json:"source_name,omitempty"`
	Library     string `json:"library,omitempty"`
}

// Release verifies the incoming file and publishes a copy. The source stays in place.
// The album is keyed by (RootID, Track): one album root holds one record per track,
// so a second track for the same root publishes as its own file instead of replaying
// the first track's receipt.
func Release(ctx context.Context, engine *dataengine.Engine, input Request) (Result, error) {
	empty := Result{RequestID: input.RequestID, RootID: input.RootID}
	if engine == nil || ctx == nil || !validID(input.RequestID) || !validID(input.RootID) || input.Track < 1 || input.Track > 999 {
		return empty, dataengine.ErrInvalidRequest
	}
	origin := input.Origin
	if origin == "" {
		origin = "local_import"
	}
	if origin != "manual" && origin != "local_import" {
		return empty, dataengine.ErrInvalidRequest
	}
	artist, album, title, err := cleanNames(input.Artist, input.Album, input.Title)
	if err != nil {
		return empty, err
	}
	incoming, library, source, err := locate(input)
	if err != nil {
		if errors.Is(err, ErrMissing) {
			// The source is gone but the release may already be committed:
			// return the stored receipt instead of reporting a failure.
			if receipt, ok, rerr := replayMissing(engine, input.RequestID); rerr == nil && ok {
				return receipt, nil
			}
			empty.Class = "audio_missing"
		}
		if errors.Is(err, ErrRejected) {
			empty.Class = "audio_rejected"
		}
		return empty, err
	}
	var (
		republishMissing  bool
		republishRaw      []byte
		republishExisting record
	)
	pinnedPath := ""
	if existingRaw, found, err := readRaw(engine, releaseKey(input.RequestID)); err != nil {
		return empty, err
	} else if found {
		var existing record
		if err := json.Unmarshal(existingRaw, &existing); err != nil {
			return empty, err
		}
		// A committed replay can race a replacement of the same library path.
		// Serialize the verification and backup cleanup with every Release call.
		unlock := lockReleasePath(existing.Path)
		// Only a target that still matches the committed digest proves the
		// replacement completed. Preserve a backup when the disk is inconsistent.
		if verifyErr := sameFile(existing.Path, existing.SHA256); verifyErr != nil {
			unlock()
			if errors.Is(verifyErr, os.ErrNotExist) {
				// 库内已发布文件被外部删除后，允许同 RootID 的请求重新导入/重发，
				// 不再把库内缺失误报为“源文件不存在”。
				if existing.RootID != input.RootID {
					return empty, fmt.Errorf("%w: committed release root does not match", ErrConflict)
				}
				republishMissing = true
				republishRaw = existingRaw
				republishExisting = existing
				pinnedPath = existing.Path
			} else {
				return empty, fmt.Errorf("%w: committed release target no longer matches its record", ErrConflict)
			}
		} else {
			_ = os.Remove(replacementBackupPath(existing.Path, input.RequestID))
			res, rerr := replay(existing, source)
			unlock()
			return res, rerr
		}
	}
	limit := MaxAudioBytes
	if input.InternalDownload {
		limit = MaxStagedAudioBytes
	}
	body, err := readAudioLimited(source, limit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if receipt, ok, rerr := replayMissing(engine, input.RequestID); rerr == nil && ok {
				return receipt, nil
			}
			empty.Class = "audio_missing"
			return empty, ErrMissing
		}
		return empty, err
	}
	before := sha256.Sum256(body)
	format, reason := classifyLimited(input.SourceName, body, limit)
	if reason != "" {
		empty.Class = reason
		return empty, ErrRejected
	}
	decodeState := "structural"
	if input.Decoder != nil {
		if err = input.Decoder(ctx, source); err != nil {
			empty.Class = "decode_failed"
			empty.Format = format
			return empty, ErrRejected
		}
		decodeState = "decoded"
	}
	digest := hex.EncodeToString(before[:])
	folderArtist := artist
	if raw := input.FolderArtist; raw != "" {
		if err := pathcomponent.ValidateRawComponent(raw); err != nil {
			return empty, dataengine.ErrInvalidRequest
		}
		if custom := strings.TrimSpace(raw); custom != "" {
			folderArtist = custom
		}
	}
	folder := filepath.Join(library, folderArtist, album)
	if !inside(library, folder) {
		return empty, dataengine.ErrInvalidRequest
	}
	name := trackName(input.Track, title, format)
	dest := filepath.Join(folder, name)
	explicitTarget := false
	if target := strings.TrimSpace(input.TargetPath); target != "" {
		explicitTarget = true
		dest, err = filepath.Abs(filepath.Clean(target))
		if err != nil || !inside(library, dest) || inside(incoming, dest) || !strings.EqualFold(filepath.Ext(dest), "."+format) {
			return empty, dataengine.ErrInvalidRequest
		}
		if !validRelativeComponents(library, dest) {
			return empty, dataengine.ErrInvalidRequest
		}
		folder = filepath.Dir(dest)
		name = filepath.Base(dest)
	} else if pinnedPath != "" {
		// 同一请求已提交的库内文件被外部删除后重发时，固定回到原记录路径，
		// 保证重复执行不会因重名后缀规则漂移到另一个文件名。
		if absPin, pinErr := filepath.Abs(filepath.Clean(pinnedPath)); pinErr == nil &&
			inside(library, absPin) && inside(library, filepath.Dir(absPin)) &&
			strings.EqualFold(filepath.Ext(absPin), "."+format) && validRelativeComponents(library, absPin) {
			dest = absPin
			folder = filepath.Dir(dest)
			name = filepath.Base(dest)
		}
	}
	if !inside(library, dest) || inside(incoming, dest) {
		return empty, dataengine.ErrInvalidRequest
	}
	// Different roots can still resolve to the same artist/album/track path.
	// Lock from the first filesystem check through CAS, rollback and cleanup.
	// 文件名不再带音轨序号前缀；同目录内不同音轨标题重名时，按稳定顺序追加
	// “ (2)”“ (3)”等后缀，避免覆盖或误报路径冲突。相同音轨的冲突语义保持不变。
	var unlockPath func()
	if explicitTarget || pinnedPath != "" {
		unlockPath = lockReleasePath(dest)
	} else {
		for suffix := 1; ; suffix++ {
			if suffix > 1 {
				name = duplicateTrackName(title, format, suffix)
				dest = filepath.Join(folder, name)
			}
			unlockPath = lockReleasePath(dest)
			canReplace := input.ReplacePath != "" && replacementPathMatches(input.ReplacePath, dest)
			occupied, occupiedErr := releasePathOwnedByOtherTrack(engine, dest, input.Track, digest, canReplace)
			if occupiedErr != nil {
				unlockPath()
				return empty, occupiedErr
			}
			if !occupied {
				break
			}
			unlockPath()
			if suffix >= 9999 {
				return empty, ErrConflict
			}
		}
	}
	defer unlockPath()
	if err = os.MkdirAll(folder, 0o700); err != nil {
		return empty, err
	}
	created := false
	exists := false
	replaceExisting := false
	backup := ""
	replacementBackup := replacementBackupPath(dest, input.RequestID)
	if input.ReplacePath != "" {
		if !replacementPathMatches(input.ReplacePath, dest) {
			return empty, ErrConflict
		}
		// Recover a process exit after the old file was moved but before the new
		// file reached the authorized destination.
		if _, destErr := os.Lstat(dest); os.IsNotExist(destErr) {
			if _, backupErr := os.Lstat(replacementBackup); backupErr == nil {
				if err = restoreBackupNoReplace(replacementBackup, dest); err != nil {
					return empty, err
				}
			} else if !os.IsNotExist(backupErr) {
				return empty, backupErr
			}
		} else if destErr != nil {
			return empty, destErr
		}
	}
	if info, statErr := os.Lstat(dest); statErr == nil {
		if !info.Mode().IsRegular() {
			return empty, ErrConflict
		}
		if sameFile(dest, digest) == nil {
			exists = true
			if input.ReplacePath != "" && replacementTargetMatches(input.ReplacePath, dest) {
				if info, backupErr := os.Lstat(replacementBackup); backupErr == nil {
					if !info.Mode().IsRegular() {
						return empty, ErrConflict
					}
					// Keep the old file until the release record commits. This is
					// the recovery state for an exit after the new rename but
					// before CAS.
					backup = replacementBackup
				} else if !os.IsNotExist(backupErr) {
					return empty, backupErr
				}
			}
		} else if input.ReplacePath != "" && replacementTargetMatches(input.ReplacePath, dest) {
			replaceExisting = true
		} else {
			return empty, ErrConflict
		}
	} else if !os.IsNotExist(statErr) {
		return empty, statErr
	}
	if releaseAfterPathScan != nil {
		releaseAfterPathScan()
	}
	restoreOriginal := func() error {
		if backup == "" {
			return nil
		}
		if restoreErr := restoreReplacedFile(dest, backup, digest); restoreErr != nil {
			return restoreErr
		}
		backup = ""
		return nil
	}
	commitReplacement := func() {
		if backup != "" {
			_ = os.Remove(backup)
			backup = ""
		}
	}
	if !exists {
		temp := filepath.Join(folder, ".musicops-"+input.RequestID+".partial")
		if err = writeNew(temp, body); err != nil {
			// 若上次发布在重命名前崩溃残留了同 RequestID 的普通 .partial 文件，
			// 在已持有路径锁的前提下安全清理后重试一次，避免下一次发布无故失败。
			if errors.Is(err, os.ErrExist) {
				if staleInfo, statErr := os.Lstat(temp); statErr == nil && staleInfo.Mode().IsRegular() {
					if removeErr := os.Remove(temp); removeErr == nil {
						err = writeNew(temp, body)
					}
				}
			}
			if err != nil {
				_ = os.Remove(temp)
				return empty, err
			}
		}
		if replaceExisting {
			backup = replacementBackup
			consumed, backupErr := consumeRestoredReplacementBackup(dest, backup)
			if backupErr != nil {
				_ = os.Remove(temp)
				return empty, backupErr
			}
			if !consumed {
				if _, statBackupErr := os.Lstat(backup); statBackupErr == nil {
					_ = os.Remove(temp)
					return empty, ErrConflict
				} else if !os.IsNotExist(statBackupErr) {
					_ = os.Remove(temp)
					return empty, statBackupErr
				}
			}
			if err = os.Rename(dest, backup); err != nil {
				_ = os.Remove(temp)
				backup = ""
				return empty, err
			}
		}
		if err = os.Rename(temp, dest); err != nil {
			_ = os.Remove(temp)
			// A concurrent identical release may have won the rename after our
			// existence check. Reuse it; a different file remains a conflict.
			if sameFile(dest, digest) != nil {
				if restoreErr := restoreOriginal(); restoreErr != nil {
					return empty, errors.Join(ErrConflict, restoreErr)
				}
				return empty, ErrConflict
			}
		} else {
			created = true
		}
		if err = sameFile(dest, digest); err != nil {
			if created {
				_ = os.Remove(dest)
			}
			if restoreErr := restoreOriginal(); restoreErr != nil {
				return empty, errors.Join(err, restoreErr)
			}
			return empty, err
		}
	}
	snapshot, statErr := indexedStatForPath(dest)
	if statErr != nil {
		if created {
			_ = os.Remove(dest)
		}
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return empty, errors.Join(statErr, restoreErr)
		}
		return empty, statErr
	}
	rec := record{
		RequestID: input.RequestID, RootID: input.RootID, Track: input.Track, Path: dest, SHA256: digest, Format: format,
		DecodeState: decodeState, Origin: origin, SourceName: input.SourceName, TorrentManaged: input.TorrentManaged,
		State: "published", Verified: true, LibraryPublished: true, Library: library, IndexedStat: snapshot,
		// Downloaded stays false: a verified local import is not a download.
	}
	if republishMissing {
		rec.AliasedFrom = republishExisting.AliasedFrom
		rec.AliasOfRequestID = republishExisting.AliasOfRequestID
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		if created {
			_ = os.Remove(dest)
		}
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return empty, errors.Join(err, restoreErr)
		}
		return empty, err
	}
	albumMappingKey := albumKey(input.RootID, input.Track)
	releaseCond := dataengine.Condition{Key: releaseKey(input.RequestID), Absent: true}
	albumCond := dataengine.Condition{Key: albumMappingKey, Absent: true}
	if republishMissing {
		releaseCond = dataengine.Condition{Key: releaseKey(input.RequestID), Value: republishRaw}
		if albumRaw, albumFound, albumErr := readRaw(engine, albumMappingKey); albumErr != nil {
			if created {
				_ = os.Remove(dest)
			}
			if restoreErr := restoreOriginal(); restoreErr != nil {
				return empty, errors.Join(albumErr, restoreErr)
			}
			return empty, albumErr
		} else if albumFound {
			var albumRec record
			if json.Unmarshal(albumRaw, &albumRec) == nil && albumRec.RequestID == input.RequestID {
				albumCond = dataengine.Condition{Key: albumMappingKey, Value: albumRaw}
			}
		}
	}
	conditions := []dataengine.Condition{
		releaseCond,
		albumCond,
	}
	mutations := []dataengine.Mutation{
		{Key: releaseKey(input.RequestID), Value: encoded},
		{Key: albumMappingKey, Value: encoded},
	}
	if err := appendPathReleaseIndexIfMissing(engine, &conditions, &mutations, dest, input.RequestID); err != nil {
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return empty, errors.Join(err, restoreErr)
		}
		return empty, err
	}
	if err := appendPathAlbumIndexIfMissing(engine, &conditions, &mutations, dest, input.RequestID, albumMappingKey); err != nil {
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return empty, errors.Join(err, restoreErr)
		}
		return empty, err
	}

	ok, err := engine.CompareAndSwap(conditions, mutations)
	if err != nil {
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return empty, errors.Join(err, restoreErr)
		}
		return empty, err
	}
	if !ok {
		current, found, readErr := readRelease(engine, input.RequestID)
		if readErr != nil {
			if restoreErr := restoreOriginal(); restoreErr != nil {
				return empty, errors.Join(readErr, restoreErr)
			}
			return empty, readErr
		}
		if found && current.SHA256 == digest && current.RootID == input.RootID && replacementPathMatches(current.Path, dest) {
			return replayCommittedReplacement(current, source, dest, commitReplacement, restoreOriginal)
		}
		// Our bytes are already in the library but no record claims them.
		// Remove our file when it still holds our bytes, so a lost CAS race
		// cannot leave an orphaned library file behind. A destination whose
		// bytes differ from our digest belongs to another publish and is left alone.
		if created {
			if sameFile(dest, digest) == nil {
				_ = os.Remove(dest)
			}
		}
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return empty, errors.Join(ErrConflict, restoreErr)
		}
		return empty, ErrConflict
	}
	commitReplacement()
	// The file and the record are committed. A source that vanished after the
	// copy is reported as not preserved, never as a failed release.
	result := resultFrom(rec, sameFile(source, digest) == nil, false)
	// A replacement moved the user's previous file aside and deleted it on
	// commit; the new file is still not something a rollback may remove
	// without losing the original, so only a fresh file counts as created.
	result.Created = created && !replaceExisting
	return result, nil
}

// PublishedInput names one file already inside the library directory.
// It is the controlled-publish counterpart of Request: the file was
// fetched and placed by audiopublish, so there is no incoming source to
// copy from — only the record is written.
type PublishedInput struct {
	RequestID string
	RootID    string
	Artist    string
	Album     string
	Title     string
	Track     int
	Path      string // absolute path of the placed file, inside Library
	Library   string
	Decoder   Decoder
}

// RecordPublished records a file that is already inside the library
// directory as a verified library entry, so the library view, dedup scan
// and artist-folder planning see the same file the publish executor just
// placed. The file is never moved or copied; only the record is written.
// A second call with the same request ID replays the stored receipt, and
// a different request for the same (root, track) slot is a conflict.
func RecordPublished(ctx context.Context, engine *dataengine.Engine, input PublishedInput) (Result, error) {
	empty := Result{RequestID: input.RequestID, RootID: input.RootID}
	if engine == nil || ctx == nil || !validID(input.RequestID) || !validID(input.RootID) || input.Track < 1 || input.Track > 999 {
		return empty, dataengine.ErrInvalidRequest
	}
	artist, album, title, err := cleanNames(input.Artist, input.Album, input.Title)
	if err != nil {
		return empty, err
	}
	library, err := filepath.Abs(input.Library)
	if err != nil {
		return empty, dataengine.ErrInvalidRequest
	}
	path, err := filepath.Abs(input.Path)
	if err != nil || !inside(library, path) {
		return empty, dataengine.ErrInvalidRequest
	}
	if existing, found, err := readRelease(engine, input.RequestID); err != nil {
		return empty, err
	} else if found {
		return replay(existing, path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		empty.Class = "audio_missing"
		return empty, ErrMissing
	}
	format, reason := classify(filepath.Base(path), body)
	if reason != "" {
		empty.Class = reason
		return empty, ErrRejected
	}
	// The record must name the organised library file for this track:
	// anything else would let a caller claim an unrelated file. 同名标题的
	// 不同音轨允许带“ (2)”“ (3)”等去重后缀。
	folderPath := filepath.Join(library, artist, album)
	if filepath.Dir(path) != folderPath || !validOrganizedTrackName(filepath.Base(path), title, format) {
		return empty, dataengine.ErrInvalidRequest
	}
	decodeState := "structural"
	if input.Decoder != nil {
		if err = input.Decoder(ctx, path); err != nil {
			empty.Class = "decode_failed"
			empty.Format = format
			return empty, ErrRejected
		}
		decodeState = "decoded"
	}
	before := sha256.Sum256(body)
	digest := hex.EncodeToString(before[:])
	snapshot, statErr := indexedStatForPath(path)
	if statErr != nil {
		return empty, statErr
	}
	rec := record{
		RequestID: input.RequestID, RootID: input.RootID, Track: input.Track, Path: path, SHA256: digest, Format: format,
		DecodeState: decodeState, Origin: "controlled_audio", SourceName: filepath.Base(path),
		State: "published", Verified: true, LibraryPublished: true, Library: library, IndexedStat: snapshot,
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return empty, err
	}
	albumMappingKey := albumKey(input.RootID, input.Track)
	conditions := []dataengine.Condition{
		{Key: releaseKey(input.RequestID), Absent: true},
		{Key: albumMappingKey, Absent: true},
	}
	mutations := []dataengine.Mutation{
		{Key: releaseKey(input.RequestID), Value: encoded},
		{Key: albumMappingKey, Value: encoded},
	}
	if err := appendPathReleaseIndexIfMissing(engine, &conditions, &mutations, path, input.RequestID); err != nil {
		return empty, err
	}
	if err := appendPathAlbumIndexIfMissing(engine, &conditions, &mutations, path, input.RequestID, albumMappingKey); err != nil {
		return empty, err
	}

	ok, err := engine.CompareAndSwap(conditions, mutations)
	if err != nil {
		return empty, err
	}
	if !ok {
		current, found, readErr := readRelease(engine, input.RequestID)
		if readErr != nil {
			return empty, readErr
		}
		if found && current.SHA256 == digest && current.RootID == input.RootID {
			return replay(current, path)
		}
		return empty, ErrConflict
	}
	return resultFrom(rec, true, false), nil
}

// Relocate updates the stored path of a published library record after
// the file itself was moved (for example by the artist-folder整理 step).
// The file at newPath must exist and still hash to the stored digest, so a
// move that lost or replaced the audio cannot silently rewrite the record.
// Both keys that hold the record (per-request and per-album) are updated in
// one CompareAndSwap against the exact bytes read, so a concurrent change
// fails instead of overwriting. Containment of newPath inside the library
// directory is the caller's job: it knows the library root and resolves
// the path before calling.
func Relocate(engine *dataengine.Engine, requestID, newPath string) error {
	if engine == nil || !validID(requestID) || newPath == "" {
		return dataengine.ErrInvalidRequest
	}
	raw, found, err := readRaw(engine, releaseKey(requestID))
	if err != nil {
		return err
	}
	if !found {
		return ErrMissing
	}
	var rec record
	if json.Unmarshal(raw, &rec) != nil {
		return ErrConflict
	}
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
		return ErrConflict
	}
	if err := sameFile(newPath, rec.SHA256); err != nil {
		return err
	}
	pathChanged := !sameReleasePath(rec.Path, newPath)
	updated := rec
	updated.Path = newPath
	encoded, err := json.Marshal(updated)
	if err != nil {
		return err
	}
	conditions := []dataengine.Condition{{Key: releaseKey(requestID), Value: raw}}
	mutations := []dataengine.Mutation{{Key: releaseKey(requestID), Value: encoded}}
	// The album key is per (root, track); find the album key(s) holding
	// this request and update them in the same atomic swap.
	if pathChanged {
		if err := appendPathReleaseIndexIfMissing(engine, &conditions, &mutations, newPath, requestID); err != nil {
			return err
		}
		if err := appendDeletePathReleaseIndexIfPresent(engine, &conditions, &mutations, rec.Path, requestID); err != nil {
			return err
		}
	}
	albumKeys, err := albumKeysFor(engine, rec.RootID)
	if err != nil {
		return err
	}
	for _, key := range albumKeys {
		keyRaw, ok, err := readRaw(engine, key)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		var keyed record
		if json.Unmarshal(keyRaw, &keyed) != nil || keyed.RequestID != requestID {
			continue
		}
		conditions = append(conditions, dataengine.Condition{Key: key, Value: keyRaw})
		mutations = append(mutations, dataengine.Mutation{Key: key, Value: encoded})
		if pathChanged {
			if err := appendPathAlbumIndexIfMissing(engine, &conditions, &mutations, newPath, requestID, key); err != nil {
				return err
			}
			if err := appendDeletePathAlbumIndexIfPresent(engine, &conditions, &mutations, rec.Path, requestID, key); err != nil {
				return err
			}
		}
	}
	ok, err := engine.CompareAndSwap(conditions, mutations)
	if err != nil {
		return err
	}
	if !ok {
		return ErrConflict
	}
	return nil
}

// PathFor returns the published path of one release record. It is a read: no
// verification, no file access.
func PathFor(engine *dataengine.Engine, requestID string) (string, bool, error) {
	if engine == nil || !validID(requestID) {
		return "", false, dataengine.ErrInvalidRequest
	}
	raw, found, err := readRaw(engine, releaseKey(requestID))
	if err != nil || !found {
		return "", false, err
	}
	var rec record
	if json.Unmarshal(raw, &rec) != nil || rec.Path == "" {
		return "", false, ErrConflict
	}
	chain, err := resolveAliasChain(engine, rec)
	if err != nil {
		return "", false, err
	}
	return chain[len(chain)-1].Path, true, nil
}

// RefreshDigest re-hashes the published file and stores the new digest. It
// exists because tag writing changes the bytes: without it the library record
// would keep the old SHA-256 and the next duplicate scan would call the file
// changed. The audio itself is not re-verified here — the caller only edits
// metadata — and a file whose path moved is refused.
func RefreshDigest(engine *dataengine.Engine, requestID string) (Result, error) {
	if engine == nil || !validID(requestID) {
		return Result{}, dataengine.ErrInvalidRequest
	}
	raw, found, err := readRaw(engine, releaseKey(requestID))
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, ErrMissing
	}
	var rec record
	if json.Unmarshal(raw, &rec) != nil {
		return Result{}, ErrConflict
	}
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
		return Result{}, ErrConflict
	}
	target, err := digestRegularFile(rec.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, ErrMissing
		}
		return Result{}, err
	}
	if target.SHA256 == rec.SHA256 && rec.IndexedStat != nil &&
		rec.IndexedStat.Size == target.IndexedStat.Size && rec.IndexedStat.ModifiedNS == target.IndexedStat.ModifiedNS {
		return resultFrom(rec, true, false), nil
	}
	updated := rec
	updated.SHA256 = target.SHA256
	updated.IndexedStat = &indexedStat{Size: target.IndexedStat.Size, ModifiedNS: target.IndexedStat.ModifiedNS}
	encoded, err := json.Marshal(updated)
	if err != nil {
		return Result{}, err
	}
	conditions := []dataengine.Condition{{Key: releaseKey(requestID), Value: raw}}
	mutations := []dataengine.Mutation{{Key: releaseKey(requestID), Value: encoded}}
	albumKeys, err := albumKeysFor(engine, rec.RootID)
	if err != nil {
		return Result{}, err
	}
	for _, key := range albumKeys {
		keyRaw, ok, err := readRaw(engine, key)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			continue
		}
		var keyed record
		if json.Unmarshal(keyRaw, &keyed) != nil || keyed.RequestID != requestID {
			continue
		}
		conditions = append(conditions, dataengine.Condition{Key: key, Value: keyRaw})
		mutations = append(mutations, dataengine.Mutation{Key: key, Value: encoded})
	}
	ok, err := engine.CompareAndSwap(conditions, mutations)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, ErrConflict
	}
	return resultFrom(updated, true, false), nil
}

// albumKeysFor returns the album keys (library/album-audio/<root>/<track>)
// that exist for one album root.
func albumKeysFor(engine *dataengine.Engine, rootID string) ([][]byte, error) {
	var keys [][]byte
	prefix := []byte("library/album-audio/" + rootID + "/")
	var after []byte
	for {
		var page dataengine.Page
		err := engine.View(func(v *dataengine.View) error {
			var scanErr error
			page, scanErr = v.Scan(prefix, after, 200)
			return scanErr
		})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			keys = append(keys, append([]byte(nil), item.Key...))
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	return keys, nil
}

func readRaw(engine *dataengine.Engine, key []byte) ([]byte, bool, error) {
	var raw []byte
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		var err error
		raw, found, err = v.Get(key)
		return err
	})
	return raw, found, err
}

// Verify re-checks a published library record: the stored file must still
// hash to the stored digest. It copies nothing and does not look at the
// original source file again, so SourcePreserved is left false: Verify
// attests the library file, not the source.
func Verify(engine *dataengine.Engine, requestID string) (Result, error) {
	rec, found, err := readRelease(engine, requestID)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, ErrMissing
	}
	chain, err := resolveAliasChain(engine, rec)
	if err != nil {
		return Result{}, err
	}
	final := chain[len(chain)-1]
	if final.State != "published" || !final.Verified || !final.LibraryPublished {
		return Result{}, ErrConflict
	}
	if err := sameFile(final.Path, final.SHA256); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, fmt.Errorf("%w: recorded path no longer exists: %v", ErrMissing, err)
		}
		return Result{}, err
	}
	result := resultFrom(final, false, false)
	result.RequestID, result.RootID = rec.RequestID, rec.RootID
	return result, nil
}

// VerifyReceipt verifies the current published file and accepts either its
// current digest or the original digest retained by a dedupe alias. This keeps
// an older playlist or publish receipt valid after duplicate maintenance points
// that logical release at a higher-quality keeper.
func VerifyReceipt(engine *dataengine.Engine, requestID, expected, format string) (Result, error) {
	rec, found, err := readRelease(engine, requestID)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, ErrMissing
	}
	chain, err := resolveAliasChain(engine, rec)
	if err != nil {
		return Result{}, err
	}
	final := chain[len(chain)-1]
	if final.State != "published" || !final.Verified || !final.LibraryPublished {
		return Result{}, ErrConflict
	}
	if err := sameFile(final.Path, final.SHA256); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, fmt.Errorf("%w: recorded path no longer exists: %v", ErrMissing, err)
		}
		return Result{}, err
	}
	expected = strings.ToLower(strings.TrimSpace(expected))
	format = strings.ToLower(strings.TrimSpace(format))
	if len(expected) != sha256.Size*2 {
		return Result{}, fmt.Errorf("%w: release receipt digest is missing or malformed", ErrConflict)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return Result{}, fmt.Errorf("%w: release receipt digest is malformed", ErrConflict)
	}
	matched := false
	for _, item := range chain {
		if item.SHA256 == expected && (format == "" || item.Format == format) {
			matched = true
			break
		}
		if item.AliasedFrom != nil && item.AliasedFrom.SHA256 == expected &&
			(format == "" || item.AliasedFrom.Format == format) {
			matched = true
			break
		}
	}
	if !matched {
		return Result{}, fmt.Errorf("%w: published record does not match the release receipt", ErrConflict)
	}
	result := resultFrom(final, false, false)
	result.RequestID, result.RootID = rec.RequestID, rec.RootID
	return result, nil
}

const maxAliasDepth = 32

func resolveAliasChain(engine *dataengine.Engine, rec record) ([]record, error) {
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
		return nil, ErrConflict
	}
	chain := []record{rec}
	seen := map[string]bool{rec.RequestID: true}
	for rec.AliasOfRequestID != "" {
		if len(chain) >= maxAliasDepth {
			return nil, fmt.Errorf("%w: duplicate alias chain is too deep", ErrConflict)
		}
		nextID := strings.TrimSpace(rec.AliasOfRequestID)
		if nextID == "" || seen[nextID] {
			return nil, fmt.Errorf("%w: duplicate alias chain contains a cycle", ErrConflict)
		}
		seen[nextID] = true
		next, found, err := readRelease(engine, nextID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: duplicate alias target %s is unavailable", ErrMissing, nextID)
		}
		if next.State != "published" || !next.Verified || !next.LibraryPublished {
			return nil, ErrConflict
		}
		chain = append(chain, next)
		rec = next
	}
	return chain, nil
}

// Albums returns root ids whose verified audio is in the library.
// PublishedRoots reports which of the given album roots already have at least
// one published track. It looks each root up by prefix instead of scanning the
// whole catalogue, so the job list costs O(page) rather than O(library): with
// 200k tracks the full scan was the dominant cost of every /v1/jobs request
// (P1-18).
func PublishedRoots(engine *dataengine.Engine, roots []string) (map[string]bool, error) {
	if engine == nil {
		return nil, dataengine.ErrInvalidRequest
	}
	out := map[string]bool{}
	seen := map[string]bool{}
	for _, root := range roots {
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		if err := engine.View(func(v *dataengine.View) error {
			// 旧库可能只写了 legacy 键 library/album-audio/<root>，
			// 新库按 (root, track) 写到 library/album-audio/<root>/<track>；
			// 两种键都检查，并沿用 Albums 的状态兼容规则。
			if raw, ok, err := v.Get([]byte("library/album-audio/" + root)); err != nil {
				return err
			} else if ok && publishedRootRecord(raw, root) {
				out[root] = true
				return nil
			}
			prefix := []byte("library/album-audio/" + root + "/")
			var after []byte
			for {
				page, err := v.Scan(prefix, after, 200)
				if err != nil {
					return err
				}
				for _, item := range page.Items {
					if publishedRootRecord(item.Value, root) {
						out[root] = true
						return nil
					}
				}
				if len(page.Next) == 0 {
					break
				}
				after = page.Next
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func publishedRootRecord(raw []byte, root string) bool {
	var rec record
	if json.Unmarshal(raw, &rec) != nil {
		return false
	}
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
		return false
	}
	return rec.RootID == root
}

func Albums(engine *dataengine.Engine) (map[string]bool, error) {
	if engine == nil {
		return nil, dataengine.ErrInvalidRequest
	}
	prefix := []byte("library/album-audio/")
	out := map[string]bool{}
	var after []byte
	for {
		var page dataengine.Page
		err := engine.View(func(v *dataengine.View) error {
			var scanErr error
			page, scanErr = v.Scan(prefix, after, 200)
			return scanErr
		})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			var rec record
			if json.Unmarshal(item.Value, &rec) != nil || rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
				continue
			}
			id := strings.TrimPrefix(string(item.Key), "library/album-audio/")
			// Per-track keys are "<root>/<track>"; legacy keys are just "<root>".
			if i := strings.Index(id, "/"); i >= 0 {
				id = id[:i]
			}
			if id == rec.RootID {
				out[id] = true
			}
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	return out, nil
}

// Entry is one verified library record, as the operations library view shows it.
type Entry struct {
	RequestID        string `json:"request_id"`
	RootID           string `json:"root_id"`
	Track            int    `json:"track"`
	File             string `json:"file"`
	Format           string `json:"format"`
	DecodeState      string `json:"decode_state"`
	SHA256           string `json:"sha256"`
	Origin           string `json:"origin"`
	SourceName       string `json:"source_name"`
	AliasOfRequestID string `json:"alias_of_request_id,omitempty"`
	TorrentManaged   bool   `json:"torrent_managed,omitempty"`
	FilePresent      bool   `json:"file_present"`
	// LibraryDir is the absolute library root the file was published
	// under, empty for records written before it was stored. Library
	// maintenance resolves File against it.
	LibraryDir string `json:"library_dir,omitempty"`

	// The fields below stay inside the process. They let a caller that already
	// listed the record verify presence without opening another Pebble read.
	fullPath          string
	indexedSize       int64
	indexedModifiedNS int64
	hasIndexedStat    bool
	metadataChanged   bool
}

// HasIndexedStat reports whether this entry carries the size/time snapshot
// that makes future presence checks O(1) instead of a full-file hash.
func (e Entry) HasIndexedStat() bool { return e.hasIndexedStat }

// IndexedSize returns the published file size captured when the entry was
// listed. Cache pruning uses it to skip impossible byte-size matches without
// reopening the library record or statting every published file.
func (e Entry) IndexedSize() (int64, bool) {
	if !e.hasIndexedStat {
		return 0, false
	}
	return e.indexedSize, true
}

// LocalPath is the resolved filesystem path of the published file, ready for
// callers that already listed the entry and must not repeat a database lookup.
func (e Entry) LocalPath() string { return e.fullPath }

// IndexedStatMatches compares a fresh stat result with the snapshot stored
// when this library record was indexed. It lets incremental reindex validate
// only the files it visits instead of statting the entire catalogue up front.
func (e Entry) IndexedStatMatches(size, modifiedNS int64) bool {
	return e.hasIndexedStat && e.indexedSize == size && e.indexedModifiedNS == modifiedNS
}

// MetadataSnapshotChanged reports a stale local index snapshot observed by List.
// Published receipts with a verified digest are excluded.
func (e Entry) MetadataSnapshotChanged() bool { return e.metadataChanged }

// PresenceUnchanged verifies this already-listed entry against the file state
// captured by List/ListIndexed. It avoids a second per-track database lookup
// when checking a large playlist.
func (e Entry) PresenceUnchanged() bool {
	ok, _ := e.CheckPresenceUnchanged()
	return ok
}

// CheckPresenceUnchanged distinguishes a changed recording from an I/O error.
// The caller can check the library mount when the file is missing.
func (e Entry) CheckPresenceUnchanged() (bool, error) {
	if e.fullPath == "" {
		return false, nil
	}
	if e.hasIndexedStat {
		info, err := os.Lstat(e.fullPath)
		if err != nil {
			return false, err
		}
		return info.Mode().IsRegular() && info.Size() == e.indexedSize && info.ModTime().UnixNano() == e.indexedModifiedNS, nil
	}
	if e.SHA256 == "" {
		return false, nil
	}
	err := sameFile(e.fullPath, e.SHA256)
	if errors.Is(err, ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

// RegularFilePresent reports whether the listed path still exists as a regular
// non-empty file, even when its indexed size/mtime snapshot or digest is stale
// after an external scrape or tag rewrite. It is only a cheap stat precheck:
// callers must not treat it as proof that the current bytes are the expected
// audio or tags when the indexed snapshot is stale.
func (e Entry) RegularFilePresent() bool {
	if e.fullPath == "" {
		return false
	}
	info, err := os.Lstat(e.fullPath)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// List returns every verified library record, ordered by album root and track
// number. FilePresent only reports whether the stored file still exists: the
// list view must not hash every file on each load, and a missing file stays
// listed so the gap is visible instead of hidden. Verify is the per-record
// check that re-hashes the file.
func List(engine *dataengine.Engine) ([]Entry, error) { return list(engine, true) }

// ListIndexed reads the catalogue without opening every file on disk. Callers
// must verify candidate paths before treating them as present.
func ListIndexed(engine *dataengine.Engine) ([]Entry, error) { return list(engine, false) }

func list(engine *dataengine.Engine, checkPresence bool) ([]Entry, error) {
	if engine == nil {
		return nil, dataengine.ErrInvalidRequest
	}
	prefix := []byte("library/album-audio/")
	entries := []Entry{}
	var after []byte
	for {
		var page dataengine.Page
		err := engine.View(func(v *dataengine.View) error {
			var scanErr error
			page, scanErr = v.Scan(prefix, after, 200)
			return scanErr
		})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			var rec record
			if json.Unmarshal(item.Value, &rec) != nil || rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
				continue
			}
			id := strings.TrimPrefix(string(item.Key), "library/album-audio/")
			root, track := id, 0
			if i := strings.LastIndex(id, "/"); i >= 0 {
				root = id[:i]
				number, _, _ := strings.Cut(id[i+1:], ":")
				track, _ = strconv.Atoi(number)
			}
			if root != rec.RootID {
				continue
			}
			fileRecord := rec
			resolved := true
			if rec.AliasOfRequestID != "" {
				chain, resolveErr := resolveAliasChain(engine, rec)
				if resolveErr != nil {
					resolved = false
				} else {
					fileRecord = chain[len(chain)-1]
				}
			}
			present, metadataChanged := resolved, false
			if checkPresence && resolved {
				info, statErr := os.Stat(fileRecord.Path)
				present = statErr == nil
				metadataChanged = present && info.Mode().IsRegular() && fileRecord.SHA256 == "" &&
					(fileRecord.IndexedStat == nil || fileRecord.IndexedStat.Size != info.Size() || fileRecord.IndexedStat.ModifiedNS != info.ModTime().UnixNano())
			}
			entry := Entry{
				RequestID: rec.RequestID, RootID: rec.RootID, Track: track,
				File: libraryFileFor(fileRecord.Path, fileRecord.Library), Format: fileRecord.Format, DecodeState: fileRecord.DecodeState,
				SHA256: fileRecord.SHA256, Origin: rec.Origin, SourceName: rec.SourceName, TorrentManaged: rec.TorrentManaged,
				AliasOfRequestID: rec.AliasOfRequestID,
				FilePresent:      present, LibraryDir: fileRecord.Library, fullPath: fileRecord.Path, metadataChanged: metadataChanged,
			}
			if fileRecord.IndexedStat != nil {
				entry.indexedSize = fileRecord.IndexedStat.Size
				entry.indexedModifiedNS = fileRecord.IndexedStat.ModifiedNS
				entry.hasIndexedStat = true
			}
			entries = append(entries, entry)
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].RootID != entries[j].RootID {
			return entries[i].RootID < entries[j].RootID
		}
		return entries[i].Track < entries[j].Track
	})
	return entries, nil
}

// IndexedEntryFromRecord decodes one committed library/album-audio record
// without touching the engine or the filesystem. It lets in-memory playlist
// indexes merge a single published track instead of rescanning the whole
// 100k-record library after every publish. Alias chains need extra lookups and
// return ok=false so the caller falls back to a full scan.
func IndexedEntryFromRecord(key string, raw []byte) (Entry, bool, error) {
	if !strings.HasPrefix(key, "library/album-audio/") {
		return Entry{}, false, nil
	}
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Entry{}, false, err
	}
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished || rec.AliasOfRequestID != "" || rec.RequestID == "" {
		return Entry{}, false, nil
	}
	id := strings.TrimPrefix(key, "library/album-audio/")
	root, track := id, 0
	if i := strings.LastIndex(id, "/"); i >= 0 {
		root = id[:i]
		number, _, _ := strings.Cut(id[i+1:], ":")
		track, _ = strconv.Atoi(number)
	}
	if root != rec.RootID {
		return Entry{}, false, nil
	}
	entry := Entry{
		RequestID: rec.RequestID, RootID: rec.RootID, Track: track,
		File: libraryFileFor(rec.Path, rec.Library), Format: rec.Format, DecodeState: rec.DecodeState,
		SHA256: rec.SHA256, Origin: rec.Origin, SourceName: rec.SourceName, TorrentManaged: rec.TorrentManaged,
		AliasOfRequestID: rec.AliasOfRequestID,
		FilePresent:      true, LibraryDir: rec.Library, fullPath: rec.Path,
	}
	if rec.IndexedStat != nil {
		entry.indexedSize = rec.IndexedStat.Size
		entry.indexedModifiedNS = rec.IndexedStat.ModifiedNS
		entry.hasIndexedStat = true
	}
	return entry, true, nil
}

// libraryFileFor returns the library-relative path of a stored file: the
// part under the library root the record was published under. When the
// root is unknown (records written before it was stored) it falls back
// to libraryFile, which derives the tail from the "library-audio" segment
// or, failing that, the last three segments.
func libraryFileFor(path, library string) string {
	if library != "" {
		if rel, err := filepath.Rel(library, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "." {
			return filepath.ToSlash(rel)
		}
	}
	return libraryFile(path)
}

// libraryFile returns the library-relative path of a stored file: the
// part after the "library-audio" directory. Names are validated on
// ingest, so an organized file always ends with Artist/Album/file, but
// a file relocated to a loose folder or the library root has fewer
// segments, and taking a fixed last-three tail would then invent a
// "library-audio" prefix that is not a real path.
// The tail is joined with "/" regardless of the host OS: Entry.File is
// a portable, slash-separated library-relative path (it is stored in
// Pebble, returned by the library API and shown in the WebUI), and the
// release/library tests assert exactly that form. Joining with the OS
// separator instead broke those tests on Windows, where the stored
// value became "Artist\Album\01 One.wav".
func libraryFile(path string) string {
	parts := strings.Split(path, string(filepath.Separator))
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == "library-audio" {
			return strings.Join(parts[i+1:], "/")
		}
	}
	if len(parts) < 3 {
		return filepath.Base(path)
	}
	return strings.Join(parts[len(parts)-3:], "/")
}

// SystemDecoder returns a ffmpeg/ffprobe check when both tools are on PATH.
func SystemDecoder() Decoder {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		return nil
	}
	return func(ctx context.Context, path string) error {
		probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		probe := exec.CommandContext(probeCtx, ffprobe, "-v", "error", "-select_streams", "a", "-show_entries", "stream=codec_type", "-of", "csv=p=0", path)
		out, err := probe.Output()
		if err != nil || !bytes.Contains(out, []byte("audio")) {
			return errors.New("audio probe failed")
		}
		decodeCtx, cancelDecode := context.WithTimeout(ctx, 30*time.Second)
		defer cancelDecode()
		command := exec.CommandContext(decodeCtx, ffmpeg, "-nostdin", "-v", "error", "-xerror", "-err_detect", "explode", "-threads", "1", "-i", path, "-map", "0:a:0", "-f", "null", "-")
		stderr, err := command.CombinedOutput()
		// -xerror and -err_detect explode make audio corruption a non-zero exit.
		// ffmpeg can still print recoverable metadata warnings (for example a
		// malformed embedded PNG cover) while returning success; those must not
		// reject otherwise valid lossless audio.
		if err != nil {
			detail := strings.TrimSpace(string(stderr))
			if len(detail) > 500 {
				detail = detail[:500]
			}
			if detail == "" {
				return fmt.Errorf("audio decode failed: %w", err)
			}
			return fmt.Errorf("audio decode failed: %s", detail)
		}
		return nil
	}
}

func replay(rec record, source string) (Result, error) {
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
		return Result{}, ErrConflict
	}
	if err := sameFile(rec.Path, rec.SHA256); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, fmt.Errorf("%w: recorded path no longer exists: %v", ErrMissing, err)
		}
		return Result{}, err
	}
	preserved := sameFile(source, rec.SHA256) == nil
	return resultFrom(rec, preserved, true), nil
}

// replayCommittedReplacement handles a release record which won the CAS race
// after this process moved the old file aside. The backup is only cleanup once
// the committed record and its target both verify; otherwise restore the old
// file so an invalid record cannot turn a safe rollback into data loss.
func replayCommittedReplacement(rec record, source, dest string, commitReplacement func(), restoreOriginal func() error) (Result, error) {
	if !replacementPathMatches(rec.Path, dest) {
		err := fmt.Errorf("%w: committed release target moved from the replacement path", ErrConflict)
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return Result{}, errors.Join(err, restoreErr)
		}
		return Result{}, err
	}
	replayed, err := replay(rec, source)
	if err != nil {
		if restoreErr := restoreOriginal(); restoreErr != nil {
			return Result{}, errors.Join(err, restoreErr)
		}
		return Result{}, err
	}
	commitReplacement()
	return replayed, nil
}

// replayMissing returns the stored receipt when the source file is gone but
// the library file still hashes to the stored digest. The release is
// committed; the missing source is reported as not preserved, never as a
// failed release. It returns ok=false when there is no committed release to
// return, so the caller reports the missing file as usual.
func replayMissing(engine *dataengine.Engine, requestID string) (Result, bool, error) {
	rec, found, err := readRelease(engine, requestID)
	if err != nil || !found {
		return Result{}, false, err
	}
	if rec.State != "published" || !rec.Verified || !rec.LibraryPublished {
		return Result{}, false, nil
	}
	if err := sameFile(rec.Path, rec.SHA256); err != nil {
		return Result{}, false, nil
	}
	return resultFrom(rec, false, true), true, nil
}

func resultFrom(rec record, preserved, replayed bool) Result {
	return Result{
		RequestID: rec.RequestID, RootID: rec.RootID, Format: rec.Format, DecodeState: rec.DecodeState,
		SHA256: rec.SHA256, Origin: rec.Origin, SourceName: rec.SourceName,
		Verified: true, LibraryPublished: true,
		// Downloaded stays false: a verified local import is not a download.
		SourcePreserved: preserved, Replayed: replayed,
	}
}

func classify(name string, body []byte) (string, string) {
	return classifyLimited(name, body, MaxAudioBytes)
}

func readAudioLimited(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(limit)+1))
}

func classifyLimited(name string, body []byte, limit int) (string, string) {
	if len(body) == 0 || len(body) > limit {
		return "", "audio_rejected"
	}
	if torrent(name, body) {
		return "", "torrent_rejected"
	}
	if bytes.Contains(body, []byte("synthetic-fixture")) || bytes.Contains(body, []byte("musicops.fixture")) {
		return "", "fixture_rejected"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".wav":
		if err := verifyWAV(body); err != nil {
			return "", "audio_rejected"
		}
		return "wav", ""
	case ".flac":
		if err := verifyFLAC(body); err != nil {
			return "", "audio_rejected"
		}
		return "flac", ""
	default:
		return "", "audio_rejected"
	}
}

func torrent(name string, body []byte) bool {
	if strings.EqualFold(filepath.Ext(name), ".torrent") {
		return true
	}
	return len(body) > 0 && body[0] == 'd' && bytes.Contains(body, []byte("4:info"))
}

func verifyWAV(body []byte) error {
	if len(body) < 44 || string(body[0:4]) != "RIFF" || string(body[8:12]) != "WAVE" {
		return ErrRejected
	}
	offset := 12
	var sawFmt, sawData bool
	var channels, bits uint16
	var rate uint32
	for offset+8 <= len(body) {
		id := string(body[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(body[offset+4 : offset+8]))
		offset += 8
		if size < 0 || offset+size > len(body) {
			return ErrRejected
		}
		payload := body[offset : offset+size]
		switch id {
		case "fmt ":
			if len(payload) < 16 {
				return ErrRejected
			}
			format := binary.LittleEndian.Uint16(payload[0:2])
			channels = binary.LittleEndian.Uint16(payload[2:4])
			rate = binary.LittleEndian.Uint32(payload[4:8])
			bits = binary.LittleEndian.Uint16(payload[14:16])
			if format != 1 {
				return ErrRejected
			}
			sawFmt = true
		case "data":
			if size == 0 {
				return ErrRejected
			}
			sawData = true
			if sawFmt {
				if channels < 1 || channels > 2 || rate == 0 || rate > 384000 {
					return ErrRejected
				}
				if bits != 8 && bits != 16 && bits != 24 && bits != 32 {
					return ErrRejected
				}
				block := int(channels) * int(bits) / 8
				if block == 0 || size%block != 0 {
					return ErrRejected
				}
			}
		}
		offset += size
		if size%2 == 1 {
			offset++
		}
	}
	if !sawFmt || !sawData {
		return ErrRejected
	}
	return nil
}

func verifyFLAC(body []byte) error {
	if len(body) < 42 || string(body[0:4]) != "fLaC" {
		return ErrRejected
	}
	kind := body[4] & 0x7f
	size := int(body[5])<<16 | int(body[6])<<8 | int(body[7])
	if kind != 0 || size < 34 || 8+size > len(body) {
		return ErrRejected
	}
	info := body[8 : 8+size]
	rate := uint32(info[10])<<12 | uint32(info[11])<<4 | uint32(info[12])>>4
	if rate == 0 || rate > 384000 {
		return ErrRejected
	}
	// Walk the metadata block chain to the first audio frame. The old
	// check looked for the frame sync immediately after STREAMINFO, but
	// a real FLAC carries further metadata blocks first (VORBIS_COMMENT
	// and others), so every multi-block FLAC was rejected. The chain
	// walk is bounded: a truncated or unterminated chain is rejected.
	offset := 8 + size
	if body[4]&0x80 == 0 {
		for {
			if offset+4 > len(body) {
				return ErrRejected
			}
			last := body[offset]&0x80 != 0
			blockSize := int(body[offset+1])<<16 | int(body[offset+2])<<8 | int(body[offset+3])
			offset += 4
			if blockSize < 0 || offset+blockSize > len(body) {
				return ErrRejected
			}
			offset += blockSize
			if last {
				break
			}
		}
	}
	frame := offset
	if frame+1 >= len(body) || body[frame] != 0xFF || body[frame+1]&0xFE != 0xF8 {
		return ErrRejected
	}
	return nil
}

func locate(input Request) (string, string, string, error) {
	if filepath.Base(input.SourceName) != input.SourceName || input.SourceName == "" || input.SourceName == "." || strings.ContainsAny(input.SourceName, `/\`) {
		return "", "", "", dataengine.ErrInvalidRequest
	}
	incoming, err := filepath.Abs(input.Incoming)
	if err != nil {
		return "", "", "", dataengine.ErrInvalidRequest
	}
	library, err := filepath.Abs(input.Library)
	if err != nil {
		return "", "", "", dataengine.ErrInvalidRequest
	}
	if incoming == library || inside(incoming, library) || inside(library, incoming) {
		return "", "", "", dataengine.ErrInvalidRequest
	}
	source := filepath.Join(incoming, input.SourceName)
	if !inside(incoming, source) {
		return "", "", "", dataengine.ErrInvalidRequest
	}
	info, err := os.Lstat(source)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", "", ErrMissing
		}
		return "", "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", "", ErrRejected
	}
	return incoming, library, source, nil
}

func inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func writeNew(path string, body []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = file.Write(body); err != nil {
		file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func replacementBackupPath(dest, requestID string) string {
	return filepath.Join(filepath.Dir(dest), ".musicops-"+requestID+".replaced")
}

func lockReleasePath(path string) func() {
	key, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		key = filepath.Clean(path)
	}
	// 统一按小写归一，避免 macOS APFS/HFS+ 或挂载的大小写不敏感卷上同一路径落到两把锁。
	key = strings.ToLower(key)
	releasePathLocksMu.Lock()
	entry := releasePathLocks[key]
	if entry == nil {
		entry = &releasePathLockEntry{}
		releasePathLocks[key] = entry
	}
	entry.refs++
	releasePathLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		releasePathLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 && releasePathLocks[key] == entry {
			delete(releasePathLocks, key)
		}
		releasePathLocksMu.Unlock()
	}
}

func replacementPathMatches(authorized, dest string) bool {
	authorizedAbs, err := filepath.Abs(filepath.Clean(authorized))
	if err != nil {
		return false
	}
	destAbs, err := filepath.Abs(filepath.Clean(dest))
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(authorizedAbs, destAbs)
	}
	return authorizedAbs == destAbs
}
func replacementTargetMatches(authorized, dest string) bool {
	authorizedInfo, err := os.Stat(authorized)
	if err != nil {
		return false
	}
	destInfo, err := os.Stat(dest)
	return err == nil && os.SameFile(authorizedInfo, destInfo)
}
func restoreReplacedFile(dest, backup, digest string) error {
	backupInfo, err := os.Lstat(backup)
	if err != nil {
		return err
	}
	if !backupInfo.Mode().IsRegular() {
		return fmt.Errorf("%w: replacement backup is not a regular file", ErrConflict)
	}

	destInfo, destErr := os.Lstat(dest)
	switch {
	case destErr == nil:
		if !destInfo.Mode().IsRegular() {
			return fmt.Errorf("%w: replacement target is not a regular file", ErrConflict)
		}
		if os.SameFile(destInfo, backupInfo) {
			// The prior process restored with a hard link and exited before
			// removing the redundant backup. Recovery already committed.
			return os.Remove(backup)
		}
		if err := sameFile(dest, digest); err != nil {
			return fmt.Errorf("%w: replacement target changed before rollback", ErrConflict)
		}
		if err := os.Remove(dest); err != nil {
			return err
		}
		if restoreAfterTargetRemoved != nil {
			restoreAfterTargetRemoved()
		}
	case !os.IsNotExist(destErr):
		return destErr
	}

	// Link creates the restored path atomically only when it is still absent.
	// Unlike rename(2), it cannot overwrite a different publish that appears
	// after the check above.
	if err := os.Link(backup, dest); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: replacement target appeared during rollback", ErrConflict)
		}
		return err
	}
	return os.Remove(backup)
}

func restoreBackupNoReplace(backup, dest string) error {
	info, err := os.Lstat(backup)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: replacement backup is not a regular file", ErrConflict)
	}
	if err := os.Link(backup, dest); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: replacement target appeared during recovery", ErrConflict)
		}
		return err
	}
	return os.Remove(backup)
}

// consumeRestoredReplacementBackup recognizes the crash window where a rollback
// linked the old file back to dest but exited before removing the backup name.
func consumeRestoredReplacementBackup(dest, backup string) (bool, error) {
	backupInfo, err := os.Lstat(backup)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !backupInfo.Mode().IsRegular() {
		return false, fmt.Errorf("%w: replacement backup is not a regular file", ErrConflict)
	}
	destInfo, err := os.Lstat(dest)
	if err != nil {
		return false, err
	}
	if !destInfo.Mode().IsRegular() {
		return false, fmt.Errorf("%w: replacement target is not a regular file", ErrConflict)
	}
	if !os.SameFile(destInfo, backupInfo) {
		return false, nil
	}
	if err := os.Remove(backup); err != nil {
		return false, err
	}
	return true, nil
}

func sameFile(path, digest string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return ErrConflict
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return ErrConflict
	}
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, info.Size()))
	if err != nil {
		return err
	}
	after, err := file.Stat()
	if err != nil {
		return err
	}
	if size != info.Size() || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) || hex.EncodeToString(hash.Sum(nil)) != digest {
		return ErrConflict
	}
	return nil
}

func cleanNames(values ...string) (string, string, string, error) {
	out := make([]string, 0, 3)
	for _, raw := range values {
		if err := pathcomponent.ValidateRawComponent(raw); err != nil {
			return "", "", "", dataengine.ErrInvalidRequest
		}
		value := strings.TrimSpace(raw)
		if len(value) > 80 {
			return "", "", "", dataengine.ErrInvalidRequest
		}
		out = append(out, value)
	}
	return out[0], out[1], out[2], nil
}

// validRelativeComponents 对 TargetPath 的每个相对路径组件执行同一套跨平台校验。
func validRelativeComponents(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	for _, component := range strings.Split(filepath.ToSlash(rel), "/") {
		if pathcomponent.ValidateComponent(component) != nil {
			return false
		}
	}
	return true
}

// trackName 生成入库文件名。自 1.0.107 起文件名不再带专辑音轨序号前缀，
// 只保留清理后的标题与扩展名；track 参数保留以兼容既有调用点。
func trackName(track int, title, format string) string {
	_ = track
	return title + "." + format
}

// duplicateTrackName 为同目录内标题重名的不同音轨追加稳定序号后缀。
// suffix 为 1 时返回不带后缀的干净文件名。
func duplicateTrackName(title, format string, suffix int) string {
	if suffix <= 1 {
		return title + "." + format
	}
	return fmt.Sprintf("%s (%d).%s", title, suffix, format)
}

// validOrganizedTrackName 校验 RecordPublished 收到的文件名确实是该标题的
// 干净命名或带合法重名序号后缀的命名，防止伪造其他文件名。
func validOrganizedTrackName(name, title, format string) bool {
	if name == title+"."+format {
		return true
	}
	prefix := title + " ("
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	suffix := ")." + format
	if !strings.HasSuffix(rest, suffix) {
		return false
	}
	number := strings.TrimSuffix(rest, suffix)
	n, err := strconv.Atoi(number)
	return err == nil && n >= 2 && n <= 9999 && strconv.Itoa(n) == number
}

// releasePathOwnedByOtherTrack 判断目标路径是否已被同一专辑目录下另一音轨
// 或无法归属的同名文件占用。同音轨（包括不同 Root 的同音轨冲突）仍返回
// false，交由既有的 ErrConflict 逻辑处理；其余占用改用重名后缀。
func releasePathOwnedByOtherTrack(engine *dataengine.Engine, path string, track int, digest string, allowReplace bool) (bool, error) {
	if allowReplace {
		return false, nil
	}
	tracks, err := releasePathClaimedTracks(engine, path)
	if err != nil {
		return false, err
	}
	other := false
	for _, claimed := range tracks {
		if claimed == track {
			return false, nil
		}
		if claimed > 0 {
			other = true
		}
	}
	if other {
		return true, nil
	}
	if len(tracks) > 0 {
		return false, nil
	}
	// 路径索引未命中时再按完整记录核对一次，兼容尚未回填路径索引的旧库。
	// 只有目标路径已存在时才需要承担这次全表扫描。
	info, statErr := os.Lstat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return false, nil
		}
		return false, statErr
	}
	matched, err := releasePathClaimedTracksScanAll(engine, path)
	if err != nil {
		return false, err
	}
	for _, claimed := range matched {
		if claimed == track {
			return false, nil
		}
		if claimed > 0 {
			other = true
		}
	}
	if other {
		return true, nil
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	// 无法从记录确认音轨归属时，相同字节仍按既有逻辑采纳；不同字节视为
	// 已被其他同名文件占用，改用重名后缀而不是直接冲突。
	return sameFile(path, digest) != nil, nil
}

func releasePathClaimedTracks(engine *dataengine.Engine, path string) ([]int, error) {
	var tracks []int
	err := engine.View(func(view *dataengine.View) error {
		seen := map[string]bool{}
		consider := func(raw []byte, fallbackTrack int) error {
			var rec record
			if json.Unmarshal(raw, &rec) != nil {
				return nil
			}
			if strings.TrimSpace(rec.Path) == "" || !sameReleasePath(rec.Path, path) {
				return nil
			}
			if seen[rec.RequestID] {
				return nil
			}
			seen[rec.RequestID] = true
			t := rec.Track
			if t == 0 {
				t = fallbackTrack
			}
			if t == 0 {
				t = albumTrackOfRequest(view, rec.RootID, rec.RequestID)
			}
			tracks = append(tracks, t)
			return nil
		}
		scanPrefix := func(prefix []byte, visit func(key, value []byte) error) error {
			var after []byte
			for {
				page, err := view.Scan(prefix, after, 200)
				if err != nil {
					return err
				}
				for _, item := range page.Items {
					if err := visit(item.Key, item.Value); err != nil {
						return err
					}
				}
				if len(page.Next) == 0 {
					return nil
				}
				after = append([]byte(nil), page.Next...)
			}
		}
		releasePrefix := pathReleaseIndexPrefix(path)
		if err := scanPrefix(releasePrefix, func(key, _ []byte) error {
			id := strings.TrimPrefix(string(key), string(releasePrefix))
			if !validID(id) {
				return nil
			}
			raw, found, err := view.Get(releaseKey(id))
			if err != nil || !found {
				return err
			}
			return consider(raw, 0)
		}); err != nil {
			return err
		}
		albumPrefix := pathAlbumIndexPrefix(path)
		return scanPrefix(albumPrefix, func(_ []byte, albumKey []byte) error {
			if len(albumKey) == 0 {
				return nil
			}
			raw, found, err := view.Get(albumKey)
			if err != nil || !found {
				return err
			}
			return consider(raw, trackFromAlbumKey(string(albumKey)))
		})
	})
	return tracks, err
}

func releasePathClaimedTracksScanAll(engine *dataengine.Engine, path string) ([]int, error) {
	var tracks []int
	err := engine.View(func(view *dataengine.View) error {
		prefix := []byte("library/audio/")
		var after []byte
		seen := map[string]bool{}
		for {
			page, err := view.Scan(prefix, after, 200)
			if err != nil {
				return err
			}
			for _, item := range page.Items {
				var rec record
				if json.Unmarshal(item.Value, &rec) != nil || rec.Path == "" || !sameReleasePath(rec.Path, path) {
					continue
				}
				if seen[rec.RequestID] {
					continue
				}
				seen[rec.RequestID] = true
				t := rec.Track
				if t == 0 {
					t = albumTrackOfRequest(view, rec.RootID, rec.RequestID)
				}
				tracks = append(tracks, t)
			}
			if len(page.Next) == 0 {
				break
			}
			after = append([]byte(nil), page.Next...)
		}
		return nil
	})
	return tracks, err
}

func albumTrackOfRequest(view *dataengine.View, rootID, requestID string) int {
	if !validID(rootID) || !validID(requestID) {
		return 0
	}
	prefix := []byte("library/album-audio/" + rootID + "/")
	var after []byte
	for {
		page, err := view.Scan(prefix, after, 200)
		if err != nil {
			return 0
		}
		for _, item := range page.Items {
			var rec record
			if json.Unmarshal(item.Value, &rec) == nil && rec.RequestID == requestID {
				if t := trackFromAlbumKey(string(item.Key)); t > 0 {
					return t
				}
			}
		}
		if len(page.Next) == 0 {
			return 0
		}
		after = append([]byte(nil), page.Next...)
	}
}

func trackFromAlbumKey(key string) int {
	const prefix = "library/album-audio/"
	if !strings.HasPrefix(key, prefix) {
		return 0
	}
	rest := strings.TrimPrefix(key, prefix)
	i := strings.LastIndex(rest, "/")
	if i < 0 {
		return 0
	}
	number, _, _ := strings.Cut(rest[i+1:], ":")
	track, err := strconv.Atoi(number)
	if err != nil || track < 1 || track > 999 {
		return 0
	}
	return track
}

func validID(id string) bool {
	if len(id) < 1 || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == ':' {
			continue
		}
		return false
	}
	return true
}

func releaseKey(id string) []byte { return []byte("library/audio/" + id) }

// albumKey is per (root, track): one album root holds one record per track.
func albumKey(id string, track int) []byte {
	return []byte("library/album-audio/" + id + "/" + strconv.Itoa(track))
}

func readRelease(engine *dataengine.Engine, id string) (record, bool, error) {
	var rec record
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		raw, ok, err := v.Get(releaseKey(id))
		if err != nil || !ok {
			return err
		}
		found = true
		if json.Unmarshal(raw, &rec) != nil {
			return ErrConflict
		}
		return nil
	})
	return rec, found, err
}
