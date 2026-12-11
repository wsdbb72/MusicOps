package audiorelease

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

// RemoveRolledBackFile deletes a library file that one cancelled publish
// created, but only when that is provably safe:
//
//   - the caller must already have removed its own record (RemoveIndexed);
//     if that record is somehow still present, the file is kept with it;
//   - no release record (another root adopting the same bytes, an
//     indexed existing file, a dedupe alias, ...) still references the path;
//   - the bytes on disk still match the digest this publish wrote.
//
// The check and the removal run under the same per-path lock that Release
// uses, so a concurrent Release adopting the same path cannot interleave.
// It reports whether the file was removed. A file that is kept is never an
// error: keeping a file is always the safe outcome.
func RemoveRolledBackFile(engine *dataengine.Engine, path, digest string) (bool, error) {
	if engine == nil || strings.TrimSpace(path) == "" || strings.TrimSpace(digest) == "" {
		return false, dataengine.ErrInvalidRequest
	}
	unlock := lockReleasePath(path)
	defer unlock()
	referenced, err := pathReferenced(engine, path)
	if err != nil || referenced {
		return false, err
	}
	if err := sameFile(path, digest); err != nil {
		// Missing, or different bytes now live at the path: nothing of ours
		// to delete.
		return false, nil
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// pathReferenced reports whether any release record still points at path,
// through either secondary path index.
func pathReferenced(engine *dataengine.Engine, path string) (bool, error) {
	referenced := false
	err := engine.View(func(view *dataengine.View) error {
		scan := func(prefix []byte, visit func(key, value []byte) (bool, error)) error {
			var after []byte
			for {
				page, err := view.Scan(prefix, after, 200)
				if err != nil {
					return err
				}
				for _, item := range page.Items {
					stop, err := visit(item.Key, item.Value)
					if err != nil || stop {
						return err
					}
				}
				if len(page.Next) == 0 {
					return nil
				}
				after = page.Next
			}
		}
		matches := func(raw []byte) bool {
			var rec record
			if json.Unmarshal(raw, &rec) != nil {
				// An unreadable record cannot prove the path is free.
				return true
			}
			return strings.TrimSpace(rec.Path) != "" && sameReleasePath(rec.Path, path)
		}
		releasePrefix := pathReleaseIndexPrefix(path)
		if err := scan(releasePrefix, func(key, _ []byte) (bool, error) {
			id := strings.TrimPrefix(string(key), string(releasePrefix))
			if !validID(id) {
				return false, nil
			}
			raw, found, err := view.Get(releaseKey(id))
			if err != nil {
				return false, err
			}
			if found && matches(raw) {
				referenced = true
				return true, nil
			}
			return false, nil
		}); err != nil || referenced {
			return err
		}
		return scan(pathAlbumIndexPrefix(path), func(_ []byte, albumKey []byte) (bool, error) {
			if len(albumKey) == 0 {
				return false, nil
			}
			raw, found, err := view.Get(albumKey)
			if err != nil {
				return false, err
			}
			if found && matches(raw) {
				referenced = true
				return true, nil
			}
			return false, nil
		})
	})
	return referenced, err
}
