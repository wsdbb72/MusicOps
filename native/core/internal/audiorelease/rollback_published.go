package audiorelease

import (
	"encoding/json"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

// RollbackPublished removes the release record and its path indexes for one
// requestID and, when created is true, deletes the library file this call
// created if no other record references it. It also reads the path directly
// from the stored record so a caller whose PathFor failed can still clean up
// the orphan file instead of leaving it behind on disk.
func RollbackPublished(engine *dataengine.Engine, requestID, rootID string, track int, created bool) (string, bool, error) {
	if engine == nil || !validID(requestID) {
		return "", false, dataengine.ErrInvalidRequest
	}
	raw, found, err := readRaw(engine, releaseKey(requestID))
	if err != nil {
		return "", false, err
	}
	path, digest := "", ""
	if found {
		var rec record
		if json.Unmarshal(raw, &rec) == nil {
			path, digest = rec.Path, rec.SHA256
			if validID(rec.RootID) {
				rootID = rec.RootID
			}
		}
	}
	if validID(rootID) && track > 0 {
		if err := RemoveIndexed(engine, requestID, rootID, track); err != nil {
			return path, false, err
		}
	}
	// RemoveIndexed only deletes the release key when the album slot still
	// points at this request. If the album slot is missing/corrupt, remove the
	// remaining release key and its path index explicitly.
	if rest, stillFound, err := readRaw(engine, releaseKey(requestID)); err != nil {
		return path, false, err
	} else if stillFound {
		conditions := []dataengine.Condition{{Key: releaseKey(requestID), Value: rest}}
		mutations := []dataengine.Mutation{{Key: releaseKey(requestID), Delete: true}}
		if path != "" {
			pathKey := pathReleaseIndexKey(path, requestID)
			if idxRaw, idxFound, idxErr := readRaw(engine, pathKey); idxErr != nil {
				return path, false, idxErr
			} else if idxFound {
				conditions = append(conditions, dataengine.Condition{Key: pathKey, Value: idxRaw})
				mutations = append(mutations, dataengine.Mutation{Key: pathKey, Delete: true})
			}
		}
		if _, err := engine.CompareAndSwap(conditions, mutations); err != nil {
			return path, false, err
		}
	}
	if !created || path == "" || digest == "" {
		return path, false, nil
	}
	removed, err := RemoveRolledBackFile(engine, path, digest)
	return path, removed, err
}
