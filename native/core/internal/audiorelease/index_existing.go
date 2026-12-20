package audiorelease

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

// Existing is one audio file that already lives in the user's library.
// IndexExisting records it without copying or modifying the file.
type Existing struct {
	RequestID    string
	RootID       string
	Track        int
	Path         string
	Library      string
	Format       string
	SourceName   string
	MetadataOnly bool
}

func supportedIndexFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "flac", "mp3", "wav", "aac", "alac", "aiff", "m4a", "ogg", "opus", "ape", "wv", "wma", "mka", "dsf", "dff":
		return true
	default:
		return false
	}
}

// IndexExisting writes a library record that points at an existing file.
// A second call for the same request id does nothing. Downloaded stays false.
func IndexExisting(engine *dataengine.Engine, item Existing) (bool, error) {
	if engine == nil || !validID(item.RequestID) || !validID(item.RootID) || item.Track < 1 || item.Track > 999 {
		return false, dataengine.ErrInvalidRequest
	}
	if !filepath.IsAbs(item.Path) || item.Path != filepath.Clean(item.Path) {
		return false, dataengine.ErrInvalidRequest
	}
	format := strings.ToLower(strings.TrimPrefix(filepath.Ext(item.Path), "."))
	if item.Format != "" {
		format = strings.ToLower(strings.TrimSpace(item.Format))
	}
	if !supportedIndexFormat(format) {
		return false, fmt.Errorf("unsupported indexed audio format %q for %s: %w", format, item.Path, dataengine.ErrInvalidRequest)
	}
	sum := ""
	var snapshot *indexedStat
	if item.MetadataOnly {
		info, err := os.Lstat(item.Path)
		if err != nil {
			return false, err
		}
		if !info.Mode().IsRegular() {
			return false, dataengine.ErrInvalidRequest
		}
		if info.Size() <= 0 {
			// An empty file must never become a verified publication: its
			// digest is the same for every empty file and Verify would always
			// pass. Skip it instead of failing, so one empty file cannot abort
			// a whole library scan or migration.
			return false, nil
		}
		snapshot = &indexedStat{Size: info.Size(), ModifiedNS: info.ModTime().UnixNano()}
		if found, err := refreshMetadataSnapshot(engine, item, snapshot); err != nil || found {
			return false, err
		}
	} else {
		info, err := os.Stat(item.Path)
		if err != nil {
			return false, err
		}
		if !info.Mode().IsRegular() {
			return false, dataengine.ErrInvalidRequest
		}
		if info.Size() <= 0 {
			return false, nil
		}
		file, err := os.Open(item.Path)
		if err != nil {
			return false, err
		}
		hash := sha256.New()
		_, copyErr := io.Copy(hash, file)
		closeErr := file.Close()
		if copyErr != nil {
			return false, copyErr
		}
		if closeErr != nil {
			return false, closeErr
		}
		sum = hex.EncodeToString(hash.Sum(nil))
	}
	rec := record{
		RequestID: item.RequestID, RootID: item.RootID, Track: item.Track, Path: item.Path, SHA256: sum,
		Format: format, DecodeState: "structural", Origin: "local_import",
		SourceName: item.SourceName, State: "published", Verified: true, LibraryPublished: true,
		Library: item.Library, Downloaded: false, IndexedStat: snapshot,
	}
	if rec.SourceName == "" {
		rec.SourceName = "migrated"
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	primary := albumKey(item.RootID, item.Track)
	for _, key := range [][]byte{primary, alternateAlbumKey(item.RootID, item.Track, item.RequestID)} {
		ok, err := indexRecordAt(engine, item.RequestID, item.Path, key, encoded)
		if err != nil || ok {
			return ok, err
		}
		// A verified or metadata row may already cover this exact path under
		// another request id. Adding a second row for the same file would make
		// the duplicate scanner see the file as its own duplicate.
		if mapping, found, readErr := readRaw(engine, key); readErr != nil {
			return false, readErr
		} else if found {
			var current record
			if json.Unmarshal(mapping, &current) != nil {
				return false, ErrConflict
			}
			if current.Path == item.Path {
				return false, nil
			}
		}
		if _, found, err := readRelease(engine, item.RequestID); err != nil || found {
			return false, err
		}
	}
	return false, dataengine.ErrInvalidRequest
}

func refreshMetadataSnapshot(engine *dataengine.Engine, item Existing, snapshot *indexedStat) (bool, error) {
	primary := releaseKey(item.RequestID)
	raw, found, err := readRaw(engine, primary)
	if err != nil || !found {
		return found, err
	}
	var existing record
	if json.Unmarshal(raw, &existing) != nil {
		return true, ErrConflict
	}
	if existing.Path != item.Path || existing.RootID != item.RootID || existing.SHA256 != "" ||
		existing.State != "published" || !existing.LibraryPublished || existing.IndexedStat != nil && *existing.IndexedStat == *snapshot {
		return true, nil
	}
	existing.IndexedStat = snapshot
	encoded, err := json.Marshal(existing)
	if err != nil {
		return true, err
	}
	for _, key := range [][]byte{albumKey(item.RootID, item.Track), alternateAlbumKey(item.RootID, item.Track, item.RequestID)} {
		current, exists, err := readRaw(engine, key)
		if err != nil {
			return true, err
		}
		if exists && bytes.Equal(current, raw) {
			_, err := engine.CompareAndSwap(
				[]dataengine.Condition{{Key: primary, Value: raw}, {Key: key, Value: raw}},
				[]dataengine.Mutation{{Key: primary, Value: encoded}, {Key: key, Value: encoded}},
			)
			return true, err
		}
	}
	return true, ErrConflict
}

// indexRecordAt writes the request record and one album mapping atomically.
// A stale metadata snapshot for the same logical album track is replaced in
// place. This is the KV equivalent of an UPSERT on (root, track, file): a
// converted or renamed file does not leave the old format mapped alongside
// the new one. Verified downloaded audio is never displaced by a metadata
// index; that case falls back to the path-qualified key.
func indexRecordAt(engine *dataengine.Engine, requestID, path string, key, encoded []byte) (bool, error) {
	if _, found, err := readRaw(engine, releaseKey(requestID)); err != nil || found {
		return false, err
	}
	currentRaw, found, err := readRaw(engine, key)
	if err != nil {
		return false, err
	}
	conditions := []dataengine.Condition{{Key: releaseKey(requestID), Absent: true}}
	mutations := []dataengine.Mutation{
		{Key: releaseKey(requestID), Value: encoded},
		{Key: key, Value: encoded},
	}
	if err := appendPathReleaseIndexIfMissing(engine, &conditions, &mutations, path, requestID); err != nil {
		return false, err
	}
	if err := appendPathAlbumIndexIfMissing(engine, &conditions, &mutations, path, requestID, key); err != nil {
		return false, err
	}

	if found {
		var current record
		if json.Unmarshal(currentRaw, &current) != nil {
			return false, ErrConflict
		}
		if current.RequestID == requestID {
			return false, nil
		}
		// Only a different extension/re-encode of the same file stem is a
		// version replacement. Two unnumbered files in one folder share a
		// track number but are separate recordings and must keep separate keys.
		if !sameLogicalStem(current.Path, path) {
			return false, nil
		}
		// A verified digest is a durable publish receipt, not disposable
		// metadata. Only wav-convert index rows may yield their slot.
		if current.SHA256 != "" && current.SourceName != "wav-convert" {
			return false, nil
		}
		if current.IndexedStat == nil && current.SourceName != "wav-convert" {
			return false, nil
		}
		conditions = append(conditions, dataengine.Condition{Key: key, Value: currentRaw})
		if oldRaw, oldFound, readErr := readRaw(engine, releaseKey(current.RequestID)); readErr != nil {
			return false, readErr
		} else if oldFound {
			var old record
			if json.Unmarshal(oldRaw, &old) != nil || old.RequestID != current.RequestID {
				return false, ErrConflict
			}
			conditions = append(conditions, dataengine.Condition{Key: releaseKey(current.RequestID), Value: oldRaw})
			mutations = append(mutations, dataengine.Mutation{Key: releaseKey(current.RequestID), Delete: true})
		}
		if err := appendDeletePathReleaseIndexIfPresent(engine, &conditions, &mutations, current.Path, current.RequestID); err != nil {
			return false, err
		}
		if err := appendDeletePathAlbumIndexIfPresent(engine, &conditions, &mutations, current.Path, current.RequestID, key); err != nil {
			return false, err
		}
	} else {
		conditions = append(conditions, dataengine.Condition{Key: key, Absent: true})
	}
	return engine.CompareAndSwap(conditions, mutations)
}

func sameLogicalStem(left, right string) bool {
	left, right = filepath.Clean(left), filepath.Clean(right)
	if filepath.Dir(left) != filepath.Dir(right) {
		return false
	}
	left = strings.TrimSuffix(filepath.Base(left), filepath.Ext(left))
	right = strings.TrimSuffix(filepath.Base(right), filepath.Ext(right))
	return left != "" && strings.EqualFold(left, right)
}

func alternateAlbumKey(root string, track int, request string) []byte {
	return append(albumKey(root, track), []byte(":"+request)...)
}

// RemoveIndexed deletes one indexed record. It does not delete the audio file.
func RemoveIndexed(engine *dataengine.Engine, requestID, rootID string, track int) error {
	if engine == nil || !validID(requestID) || !validID(rootID) {
		return dataengine.ErrInvalidRequest
	}
	for _, key := range [][]byte{albumKey(rootID, track), alternateAlbumKey(rootID, track, requestID)} {
		var raw []byte
		var found bool
		err := engine.View(func(v *dataengine.View) error {
			var err error
			raw, found, err = v.Get(key)
			return err
		})
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		var current record
		if json.Unmarshal(raw, &current) != nil {
			return dataengine.ErrInvalidRequest
		}
		if current.RequestID != requestID {
			continue
		}
		mutations := []dataengine.Mutation{{Key: releaseKey(requestID), Delete: true}, {Key: key, Delete: true}}
		if strings.TrimSpace(current.Path) != "" {
			mutations = append(mutations,
				dataengine.Mutation{Key: pathReleaseIndexKey(current.Path, requestID), Delete: true},
				dataengine.Mutation{Key: pathAlbumIndexKey(current.Path, requestID, key), Delete: true},
			)
		}
		ok, err := engine.CompareAndSwap(
			[]dataengine.Condition{{Key: key, Value: raw}},
			mutations,
		)
		if err != nil {
			return err
		}
		if !ok {
			return dataengine.ErrInvalidRequest
		}
		return nil
	}
	return nil
}

type indexedStat struct {
	Size       int64 `json:"size"`
	ModifiedNS int64 `json:"modified_ns"`
}

// LookupIndexedTrack checks whether requestID is already indexed under rootID
// (starting from startTrack across up to maxAttempts candidate slots) with the
// given path and sourceName. Used by live-migration retries to idempotently
// record keys already indexed during an interrupted earlier attempt.
func LookupIndexedTrack(engine *dataengine.Engine, requestID, rootID, path, sourceName string, startTrack, maxAttempts int) (int, bool, error) {
	if engine == nil || !validID(requestID) || !validID(rootID) || startTrack < 1 {
		return 0, false, nil
	}
	raw, found, err := readRaw(engine, releaseKey(requestID))
	if err != nil || !found {
		return 0, false, err
	}
	var rec record
	if json.Unmarshal(raw, &rec) != nil {
		return 0, false, nil
	}
	if rec.RequestID != requestID || rec.RootID != rootID {
		return 0, false, nil
	}
	if sourceName != "" && rec.SourceName != sourceName {
		return 0, false, nil
	}
	if path != "" && filepath.Clean(rec.Path) != filepath.Clean(path) {
		return 0, false, nil
	}
	if maxAttempts <= 0 {
		maxAttempts = 20
	}
	for attempt := 0; attempt < maxAttempts && startTrack+attempt <= 999; attempt++ {
		t := startTrack + attempt
		for _, key := range [][]byte{albumKey(rootID, t), alternateAlbumKey(rootID, t, requestID)} {
			kRaw, kFound, kErr := readRaw(engine, key)
			if kErr != nil {
				return 0, false, kErr
			}
			if !kFound {
				continue
			}
			var kRec record
			if json.Unmarshal(kRaw, &kRec) == nil && kRec.RequestID == requestID {
				return t, true, nil
			}
		}
	}
	return 0, false, nil
}

func indexedStatForPath(path string) (*indexedStat, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, dataengine.ErrInvalidRequest
	}
	return &indexedStat{Size: info.Size(), ModifiedNS: info.ModTime().UnixNano()}, nil
}

// VerifiedPresence identifies a record whose current bytes the caller has
// already verified against its published SHA-256.
type VerifiedPresence struct {
	RequestID string
	RootID    string
	Track     int
}

// StampVerifiedPresences adds size/time snapshots in bounded batches. The
// caller must have verified the current file bytes first; this function does
// not replace the published digest or any other release evidence.
func StampVerifiedPresences(engine *dataengine.Engine, items []VerifiedPresence) error {
	if engine == nil {
		return dataengine.ErrInvalidRequest
	}
	const batchSize = 200
	for start := 0; start < len(items); start += batchSize {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		type update struct {
			releaseKey  []byte
			mappingKeys [][]byte
			raw         []byte
			value       []byte
		}
		updates := []update{}
		err := engine.View(func(v *dataengine.View) error {
			for _, item := range items[start:end] {
				if !validID(item.RequestID) || !validID(item.RootID) || item.Track < 1 || item.Track > 999 {
					continue
				}
				primary := releaseKey(item.RequestID)
				raw, found, err := v.Get(primary)
				if err != nil {
					return err
				}
				if !found {
					continue
				}
				var rec record
				if json.Unmarshal(raw, &rec) != nil || rec.RequestID != item.RequestID || rec.RootID != item.RootID ||
					rec.State != "published" || !rec.LibraryPublished || rec.IndexedStat != nil {
					continue
				}
				snapshot, err := indexedStatForPath(rec.Path)
				if err != nil {
					continue
				}
				updated := rec
				updated.IndexedStat = snapshot
				encoded, err := json.Marshal(updated)
				if err != nil {
					return err
				}
				keys := make([][]byte, 0, 2)
				for _, key := range [][]byte{albumKey(item.RootID, item.Track), alternateAlbumKey(item.RootID, item.Track, item.RequestID)} {
					mapping, exists, err := v.Get(key)
					if err != nil {
						return err
					}
					if exists && bytes.Equal(mapping, raw) {
						keys = append(keys, key)
					}
				}
				if len(keys) > 0 {
					updates = append(updates, update{releaseKey: primary, mappingKeys: keys, raw: raw, value: encoded})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(updates) == 0 {
			continue
		}
		conditions := make([]dataengine.Condition, 0, len(updates)*3)
		mutations := make([]dataengine.Mutation, 0, len(updates)*3)
		for _, item := range updates {
			conditions = append(conditions, dataengine.Condition{Key: item.releaseKey, Value: item.raw})
			mutations = append(mutations, dataengine.Mutation{Key: item.releaseKey, Value: item.value})
			for _, key := range item.mappingKeys {
				conditions = append(conditions, dataengine.Condition{Key: key, Value: item.raw})
				mutations = append(mutations, dataengine.Mutation{Key: key, Value: item.value})
			}
		}
		_, err = engine.CompareAndSwap(conditions, mutations)
		if err != nil {
			return err
		}
	}
	return nil
}

// PresenceUnchanged checks the published digest or the metadata snapshot of
// an existing library file. A metadata index is not a verified download.
func PresenceUnchanged(engine *dataengine.Engine, requestID string) bool {
	rec, found, err := readRelease(engine, requestID)
	if err != nil || !found || rec.State != "published" || !rec.LibraryPublished {
		return false
	}
	if rec.IndexedStat == nil {
		return rec.SHA256 != "" && sameFile(rec.Path, rec.SHA256) == nil
	}
	info, err := os.Lstat(rec.Path)
	return err == nil && info.Mode().IsRegular() && info.Size() == rec.IndexedStat.Size && info.ModTime().UnixNano() == rec.IndexedStat.ModifiedNS
}

// IndexSnapshots commits a bounded group of existing files in one durable
// write. Unique (root, track) rows use the primary mapping; a collision such
// as two unnumbered files falls back to a path-qualified key so neither file
// is lost.
func IndexSnapshots(engine *dataengine.Engine, items []Existing) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	conditions := make([]dataengine.Condition, 0, len(items)*2)
	mutations := make([]dataengine.Mutation, 0, len(items)*2)
	keys := make(map[string]bool, len(items))
	batchable := true
	skippedEmpty := 0
	for _, item := range items {
		if !validID(item.RequestID) || !validID(item.RootID) || item.Track < 1 || item.Track > 999 ||
			!filepath.IsAbs(item.Path) || item.Path != filepath.Clean(item.Path) {
			return 0, fmt.Errorf("invalid indexed path or identity %q (%s): %w", item.Path, item.RequestID, dataengine.ErrInvalidRequest)
		}
		format := strings.ToLower(strings.TrimPrefix(filepath.Ext(item.Path), "."))
		if item.Format != "" {
			format = strings.ToLower(strings.TrimSpace(item.Format))
		}
		if !supportedIndexFormat(format) {
			return 0, fmt.Errorf("unsupported indexed audio format %q for %s: %w", format, item.Path, dataengine.ErrInvalidRequest)
		}
		info, err := os.Lstat(item.Path)
		if err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() {
			return 0, dataengine.ErrInvalidRequest
		}
		if info.Size() <= 0 {
			// Same rule as IndexExisting: never index an empty file, but do
			// not fail the batch for it.
			skippedEmpty++
			continue
		}
		rec := record{RequestID: item.RequestID, RootID: item.RootID, Track: item.Track, Path: item.Path, Format: format,
			Library: item.Library, SourceName: item.SourceName, Origin: "local_import", State: "published",
			Verified: true, LibraryPublished: true, DecodeState: "not_run",
			IndexedStat: &indexedStat{Size: info.Size(), ModifiedNS: info.ModTime().UnixNano()}}
		if rec.SourceName == "" {
			rec.SourceName = "migrated"
		}
		encoded, err := json.Marshal(rec)
		if err != nil {
			return 0, err
		}
		primary := albumKey(item.RootID, item.Track)
		if keys[string(primary)] {
			batchable = false
			continue
		}
		keys[string(primary)] = true
		conditions = append(conditions,
			dataengine.Condition{Key: releaseKey(item.RequestID), Absent: true},
			dataengine.Condition{Key: primary, Absent: true},
		)
		mutations = append(mutations,
			dataengine.Mutation{Key: releaseKey(item.RequestID), Value: encoded},
			dataengine.Mutation{Key: primary, Value: encoded},
		)
		appendPathReleaseIndex(&conditions, &mutations, item.Path, item.RequestID)
		appendPathAlbumIndex(&conditions, &mutations, item.Path, item.RequestID, primary)

	}
	if batchable {
		ok, err := engine.CompareAndSwap(conditions, mutations)
		if err != nil {
			return 0, err
		}
		if ok {
			return len(items) - skippedEmpty, nil
		}
	}
	added := 0
	for _, item := range items {
		item.MetadataOnly = true
		ok, err := IndexExisting(engine, item)
		if err != nil {
			return added, err
		}
		if ok {
			added++
		}
	}
	return added, nil
}

// PruneMissingIndexed removes metadata-only mappings whose files are gone.
// A missing verified download stays in the catalogue so the gap and its
// history remain visible. Only one full library scan calls this, after the
// walk has succeeded, and paths outside the configured library are ignored.
func PruneMissingIndexed(engine *dataengine.Engine, root string) (int, error) {
	return pruneMissingIndexed(engine, root, func(path string) (bool, error) {
		_, err := os.Stat(path)
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	})
}

// PruneMissingIndexedPaths uses the exact audio paths visited by a completed
// directory walk. It avoids a second stat for every indexed track while still
// deleting records whose stored path was not present in that walk.
func PruneMissingIndexedPaths(engine *dataengine.Engine, root string, present map[string]bool) (int, error) {
	return pruneMissingIndexed(engine, root, func(path string) (bool, error) {
		return present[strings.ToLower(filepath.Clean(path))], nil
	})
}

func pruneMissingIndexed(engine *dataengine.Engine, root string, isPresent func(string) (bool, error)) (int, error) {
	if engine == nil || root == "" || !filepath.IsAbs(root) || root != filepath.Clean(root) {
		return 0, dataengine.ErrInvalidRequest
	}
	type staleRecord struct {
		rec  record
		keys [][]byte
		raws [][]byte
	}
	stale := map[string]*staleRecord{}
	err := engine.View(func(v *dataengine.View) error {
		var after []byte
		for {
			page, err := v.Scan([]byte("library/album-audio/"), after, 200)
			if err != nil {
				return err
			}
			for _, item := range page.Items {
				var rec record
				if json.Unmarshal(item.Value, &rec) != nil || rec.RequestID == "" {
					continue
				}
				// Verified releases keep their missing path and history; only
				// metadata rows or replaceable wav-convert rows are pruned.
				if rec.SHA256 != "" && rec.SourceName != "wav-convert" {
					continue
				}
				if rec.IndexedStat == nil && rec.SourceName != "wav-convert" {
					continue
				}
				if rec.Library != root && !inside(root, rec.Path) {
					continue
				}
				present, presenceErr := isPresent(rec.Path)
				if presenceErr != nil {
					return presenceErr
				}
				if present {
					continue
				}
				group := stale[rec.RequestID]
				if group == nil {
					group = &staleRecord{rec: rec}
					stale[rec.RequestID] = group
				}
				group.keys = append(group.keys, append([]byte(nil), item.Key...))
				group.raws = append(group.raws, append([]byte(nil), item.Value...))
			}
			if len(page.Next) == 0 {
				return nil
			}
			after = page.Next
		}
	})
	if err != nil {
		return 0, err
	}
	removed := 0
	for requestID, group := range stale {
		conditions := make([]dataengine.Condition, 0, len(group.keys)+1)
		mutations := make([]dataengine.Mutation, 0, len(group.keys)+1)
		for i, key := range group.keys {
			conditions = append(conditions, dataengine.Condition{Key: key, Value: group.raws[i]})
			mutations = append(mutations, dataengine.Mutation{Key: key, Delete: true})
		}
		if raw, found, readErr := readRaw(engine, releaseKey(requestID)); readErr != nil {
			return removed, readErr
		} else if found {
			conditions = append(conditions, dataengine.Condition{Key: releaseKey(requestID), Value: raw})
			mutations = append(mutations, dataengine.Mutation{Key: releaseKey(requestID), Delete: true})
		}
		if err := appendDeletePathReleaseIndexIfPresent(engine, &conditions, &mutations, group.rec.Path, requestID); err != nil {
			return removed, err
		}
		for _, key := range group.keys {
			if err := appendDeletePathAlbumIndexIfPresent(engine, &conditions, &mutations, group.rec.Path, requestID, key); err != nil {
				return removed, err
			}
		}
		ok, err := engine.CompareAndSwap(conditions, mutations)
		if err != nil {
			return removed, err
		}
		if ok {
			removed++
		}
	}
	return removed, nil
}
