package audiorelease

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

const pathIndexVersion = "v1"

var pathIndexReadyKey = []byte("library/path-index-" + pathIndexVersion + "/ready")

type pathIndexEntry struct {
	key   []byte
	value []byte
}

func pathIndexNamespace(path string) string {
	sum := sha256.Sum256([]byte(pathKey(path)))
	return hex.EncodeToString(sum[:])
}

func pathReleaseIndexPrefix(path string) []byte {
	return []byte("library/path-release-index-" + pathIndexVersion + "/" + pathIndexNamespace(path) + "/")
}

func pathReleaseIndexKey(path, requestID string) []byte {
	return append(pathReleaseIndexPrefix(path), []byte(requestID)...)
}

func pathAlbumIndexPrefix(path string) []byte {
	return []byte("library/path-album-index-" + pathIndexVersion + "/" + pathIndexNamespace(path) + "/")
}

func pathAlbumIndexKey(path, requestID string, albumKey []byte) []byte {
	sum := sha256.Sum256(albumKey)
	suffix := requestID + "/" + hex.EncodeToString(sum[:])
	return append(pathAlbumIndexPrefix(path), []byte(suffix)...)
}

func pathReleaseIndexEntry(path, requestID string) pathIndexEntry {
	return pathIndexEntry{key: pathReleaseIndexKey(path, requestID), value: []byte(pathKey(path))}
}

func pathAlbumIndexEntry(path, requestID string, albumKey []byte) pathIndexEntry {
	return pathIndexEntry{key: pathAlbumIndexKey(path, requestID, albumKey), value: append([]byte(nil), albumKey...)}
}

func appendPathReleaseIndex(conditions *[]dataengine.Condition, mutations *[]dataengine.Mutation, path, requestID string) {
	entry := pathReleaseIndexEntry(path, requestID)
	*conditions = append(*conditions, dataengine.Condition{Key: entry.key, Absent: true})
	*mutations = append(*mutations, dataengine.Mutation{Key: entry.key, Value: entry.value})
}

func appendPathAlbumIndex(conditions *[]dataengine.Condition, mutations *[]dataengine.Mutation, path, requestID string, albumKeys ...[]byte) {
	for _, albumKey := range albumKeys {
		if len(albumKey) == 0 {
			continue
		}
		entry := pathAlbumIndexEntry(path, requestID, albumKey)
		*conditions = append(*conditions, dataengine.Condition{Key: entry.key, Absent: true})
		*mutations = append(*mutations, dataengine.Mutation{Key: entry.key, Value: entry.value})
	}
}
func hasMutationKey(mutations []dataengine.Mutation, key []byte) bool {
	for _, mutation := range mutations {
		if bytes.Equal(mutation.Key, key) {
			return true
		}
	}
	return false
}

func appendPathReleaseIndexIfMissing(engine *dataengine.Engine, conditions *[]dataengine.Condition, mutations *[]dataengine.Mutation, path, requestID string) error {
	entry := pathReleaseIndexEntry(path, requestID)
	if hasMutationKey(*mutations, entry.key) {
		return nil
	}
	value, found, err := readRaw(engine, entry.key)
	if err != nil {
		return err
	}
	if found {
		if !bytes.Equal(value, entry.value) {
			return ErrConflict
		}
		return nil
	}
	*conditions = append(*conditions, dataengine.Condition{Key: entry.key, Absent: true})
	*mutations = append(*mutations, dataengine.Mutation{Key: entry.key, Value: entry.value})
	return nil
}

func appendPathAlbumIndexIfMissing(engine *dataengine.Engine, conditions *[]dataengine.Condition, mutations *[]dataengine.Mutation, path, requestID string, albumKeys ...[]byte) error {
	for _, albumKey := range albumKeys {
		if len(albumKey) == 0 {
			continue
		}
		entry := pathAlbumIndexEntry(path, requestID, albumKey)
		if hasMutationKey(*mutations, entry.key) {
			continue
		}
		value, found, err := readRaw(engine, entry.key)
		if err != nil {
			return err
		}
		if found {
			if !bytes.Equal(value, entry.value) {
				return ErrConflict
			}
			continue
		}
		*conditions = append(*conditions, dataengine.Condition{Key: entry.key, Absent: true})
		*mutations = append(*mutations, dataengine.Mutation{Key: entry.key, Value: entry.value})
	}
	return nil
}

func appendDeletePathReleaseIndexIfPresent(engine *dataengine.Engine, conditions *[]dataengine.Condition, mutations *[]dataengine.Mutation, path, requestID string) error {
	if strings.TrimSpace(path) == "" || !validID(requestID) {
		return nil
	}
	key := pathReleaseIndexKey(path, requestID)
	raw, found, err := readRaw(engine, key)
	if err != nil || !found {
		return err
	}
	*conditions = append(*conditions, dataengine.Condition{Key: key, Value: raw})
	*mutations = append(*mutations, dataengine.Mutation{Key: key, Delete: true})
	return nil
}

func appendDeletePathAlbumIndexIfPresent(engine *dataengine.Engine, conditions *[]dataengine.Condition, mutations *[]dataengine.Mutation, path, requestID string, albumRecordKey []byte) error {
	if strings.TrimSpace(path) == "" || !validID(requestID) || len(albumRecordKey) == 0 {
		return nil
	}
	key := pathAlbumIndexKey(path, requestID, albumRecordKey)
	raw, found, err := readRaw(engine, key)
	if err != nil || !found {
		return err
	}
	*conditions = append(*conditions, dataengine.Condition{Key: key, Value: raw})
	*mutations = append(*mutations, dataengine.Mutation{Key: key, Delete: true})
	return nil
}

func deleteStalePathIndexEntries(engine *dataengine.Engine, stale []pathIndexEntry) error {
	const batchSize = 256
	for start := 0; start < len(stale); start += batchSize {
		end := start + batchSize
		if end > len(stale) {
			end = len(stale)
		}
		for _, entry := range stale[start:end] {
			_, err := engine.CompareAndSwap(
				[]dataengine.Condition{{Key: entry.key, Value: entry.value}},
				[]dataengine.Mutation{{Key: entry.key, Delete: true}},
			)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func ensurePathIndex(engine *dataengine.Engine) error {
	var ready bool
	if err := engine.View(func(view *dataengine.View) error {
		raw, found, err := view.Get(pathIndexReadyKey)
		ready = err == nil && found && string(raw) == pathIndexVersion
		return err
	}); err != nil || ready {
		if err != nil {
			return fmt.Errorf("read path index marker: %w", err)
		}
		return nil
	}

	backfillPrefix := func(prefix []byte, build func(key, raw []byte) (pathIndexEntry, bool)) error {
		var after []byte
		for {
			batch := make([]pathIndexEntry, 0, 200)
			var next []byte
			err := engine.View(func(view *dataengine.View) error {
				page, err := view.Scan(prefix, after, 200)
				if err != nil {
					return err
				}
				for _, item := range page.Items {
					if entry, ok := build(item.Key, item.Value); ok {
						batch = append(batch, entry)
					}
				}
				next = append([]byte(nil), page.Next...)
				return nil
			})
			if err != nil {
				return err
			}
			if len(batch) > 0 {
				sort.Slice(batch, func(i, j int) bool { return string(batch[i].key) < string(batch[j].key) })
				if err := installPathIndexEntries(engine, batch); err != nil {
					return err
				}
			}
			if len(next) == 0 {
				return nil
			}
			after = next
		}
	}

	if err := backfillPrefix([]byte("library/audio/"), func(_ []byte, raw []byte) (pathIndexEntry, bool) {
		var rec record
		if json.Unmarshal(raw, &rec) != nil || !validID(rec.RequestID) || strings.TrimSpace(rec.Path) == "" {
			return pathIndexEntry{}, false
		}
		return pathReleaseIndexEntry(rec.Path, rec.RequestID), true
	}); err != nil {
		return fmt.Errorf("backfill release path index: %w", err)
	}
	if err := backfillPrefix([]byte("library/album-audio/"), func(key, raw []byte) (pathIndexEntry, bool) {
		var rec record
		if json.Unmarshal(raw, &rec) != nil || !validID(rec.RequestID) || strings.TrimSpace(rec.Path) == "" {
			return pathIndexEntry{}, false
		}
		return pathAlbumIndexEntry(rec.Path, rec.RequestID, key), true
	}); err != nil {
		return fmt.Errorf("backfill album path index: %w", err)
	}
	ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: pathIndexReadyKey, Absent: true}},
		[]dataengine.Mutation{{Key: pathIndexReadyKey, Value: []byte(pathIndexVersion)}},
	)
	if err != nil {
		return fmt.Errorf("mark path index ready: %w", err)
	}
	if !ok {
		// A concurrent backfill completed the same deterministic image.
		return nil
	}
	return nil
}

func installPathIndexEntries(engine *dataengine.Engine, entries []pathIndexEntry) error {
	const batchSize = 512
	for start := 0; start < len(entries); start += batchSize {
		end := start + batchSize
		if end > len(entries) {
			end = len(entries)
		}
		if err := installPathIndexBatch(engine, entries[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func installPathIndexBatch(engine *dataengine.Engine, entries []pathIndexEntry) error {
	if len(entries) == 0 {
		return nil
	}
	conditions := make([]dataengine.Condition, 0, len(entries))
	mutations := make([]dataengine.Mutation, 0, len(entries))
	for _, entry := range entries {
		conditions = append(conditions, dataengine.Condition{Key: entry.key, Absent: true})
		mutations = append(mutations, dataengine.Mutation{Key: entry.key, Value: entry.value})
	}
	ok, err := engine.CompareAndSwap(conditions, mutations)
	if err != nil || ok {
		return err
	}
	if len(entries) == 1 {
		// The only conflict is an already present deterministic index row.
		return nil
	}
	middle := len(entries) / 2
	if err := installPathIndexBatch(engine, entries[:middle]); err != nil {
		return err
	}
	return installPathIndexBatch(engine, entries[middle:])
}
