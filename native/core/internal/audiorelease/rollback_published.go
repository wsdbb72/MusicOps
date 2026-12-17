package audiorelease

import (
	"encoding/json"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

// rollbackPublishedBeforeCAS 是测试接缝：每次删除 CAS 之前触发，用于稳定
// 模拟并发修改导致的 CAS 失败。生产环境保持 nil。
var rollbackPublishedBeforeCAS func(attempt int)

// RollbackPublished removes the release record and its path indexes for one
// requestID and, when created is true, deletes the library file this call
// created if no other record references it. It also reads the path directly
// from the stored record so a caller whose PathFor failed can still clean up
// the orphan file instead of leaving it behind on disk.
//
// 专辑槽损坏或 CAS 冲突时，仍按 release 记录清理剩余键；只有释放记录确认
// 删除成功后才会尝试删除库文件，避免误删仍被引用的文件。
func RollbackPublished(engine *dataengine.Engine, requestID, rootID string, track int, created bool) (string, bool, error) {
	if engine == nil || !validID(requestID) {
		return "", false, dataengine.ErrInvalidRequest
	}
	path, digest := "", ""
	cleaned := false
	for attempt := 0; attempt < 8; attempt++ {
		rawRelease, releaseFound, err := readRaw(engine, releaseKey(requestID))
		if err != nil {
			return path, false, err
		}
		paths := map[string]bool{}
		if releaseFound {
			var rec record
			if json.Unmarshal(rawRelease, &rec) == nil {
				if rec.Path != "" {
					if path == "" {
						path = rec.Path
					}
					paths[rec.Path] = true
				}
				if rec.SHA256 != "" && digest == "" {
					digest = rec.SHA256
				}
				if validID(rec.RootID) {
					rootID = rec.RootID
				}
			}
		}
		if !releaseFound && len(paths) == 0 && digest == "" {
			cleaned = true
			break
		}
		conditions := make([]dataengine.Condition, 0, 8)
		mutations := make([]dataengine.Mutation, 0, 8)
		seen := map[string]bool{}
		addDelete := func(key, raw []byte) {
			// 同一批 CAS 中同一个 key 只能出现一次，否则 Pebble 条件语义会混乱。
			identity := string(key)
			if seen[identity] {
				return
			}
			seen[identity] = true
			conditions = append(conditions, dataengine.Condition{Key: key, Value: raw})
			mutations = append(mutations, dataengine.Mutation{Key: key, Delete: true})
		}
		if releaseFound {
			addDelete(releaseKey(requestID), rawRelease)
		}
		if validID(rootID) && track > 0 {
			for _, key := range [][]byte{albumKey(rootID, track), alternateAlbumKey(rootID, track, requestID)} {
				rawSlot, found, readErr := readRaw(engine, key)
				if readErr != nil {
					return path, false, readErr
				}
				if !found {
					continue
				}
				var current record
				if json.Unmarshal(rawSlot, &current) != nil {
					// 损坏槽位无法证明属于本请求，保留其内容；仍按 release 记录
					// 继续删除 release 键和路径索引，避免留下孤儿记录。
					continue
				}
				if current.RequestID != requestID {
					continue
				}
				if current.Path != "" {
					paths[current.Path] = true
					if path == "" {
						path = current.Path
					}
				}
				if current.SHA256 != "" && digest == "" {
					digest = current.SHA256
				}
				addDelete(key, rawSlot)
			}
		}
		for indexedPath := range paths {
			pathKey := pathReleaseIndexKey(indexedPath, requestID)
			if idxRaw, found, readErr := readRaw(engine, pathKey); readErr != nil {
				return path, false, readErr
			} else if found {
				addDelete(pathKey, idxRaw)
			}
			prefix := pathAlbumIndexPrefix(indexedPath)
			requestPrefix := requestID + "/"
			var after []byte
			for {
				var page dataengine.Page
				if scanErr := engine.View(func(view *dataengine.View) error {
					var viewErr error
					page, viewErr = view.Scan(prefix, after, 200)
					return viewErr
				}); scanErr != nil {
					return path, false, scanErr
				}
				for _, item := range page.Items {
					suffix := strings.TrimPrefix(string(item.Key), string(prefix))
					if strings.HasPrefix(suffix, requestPrefix) {
						addDelete(item.Key, item.Value)
					}
				}
				if len(page.Next) == 0 {
					break
				}
				after = page.Next
			}
		}
		if len(mutations) == 0 {
			cleaned = true
			break
		}
		if rollbackPublishedBeforeCAS != nil {
			rollbackPublishedBeforeCAS(attempt)
		}
		ok, err := engine.CompareAndSwap(conditions, mutations)
		if err != nil {
			return path, false, err
		}
		if ok {
			cleaned = true
			break
		}
	}
	if !cleaned {
		// 多次 CAS 都因并发修改失败：记录仍在，绝不能接着删除库文件。
		return path, false, ErrConflict
	}
	if !created || path == "" || digest == "" {
		return path, false, nil
	}
	removed, err := RemoveRolledBackFile(engine, path, digest)
	return path, removed, err
}
