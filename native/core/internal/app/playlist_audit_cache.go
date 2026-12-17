package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

var (
	playlistAuditCacheKey = []byte("app/library/playlist-audit-cache-v1")
	playlistAuditIndexKey = []byte("app/library/playlist-audit-index-v2")
)

const (
	playlistAuditCacheVersion = 4
	playlistAuditCacheTTL     = 6 * time.Hour
	playlistAuditCacheEntries = 16
	playlistAuditMaxEntrySize = 4 << 20
)

const (
	auditFlagPresent byte = 1 << iota
	auditFlagAlbumPresent
	auditFlagAlbumIncomplete
	auditFlagAlbumCompletionNeeded
	auditFlagAlbumCompletionUnknown
)

type playlistAuditRowState struct {
	Present                bool `json:"present"`
	AlbumPresent           bool `json:"album_present"`
	AlbumIncomplete        bool `json:"album_incomplete"`
	AlbumCompletionNeeded  bool `json:"album_completion_needed"`
	AlbumCompletionUnknown bool `json:"album_completion_unknown"`
}

type playlistAuditSummary struct {
	Total             int `json:"total"`
	Present           int `json:"present"`
	Missing           int `json:"missing"`
	AlbumPresent      int `json:"album_present"`
	AlbumIncomplete   int `json:"album_incomplete"`
	CompletionNeeded  int `json:"completion_needed"`
	CompletionUnknown int `json:"completion_unknown"`
}

type playlistAuditCacheEntry struct {
	PlaylistDigest   string                  `json:"playlist_digest"`
	LibrarySignature string                  `json:"library_signature"`
	States           []playlistAuditRowState `json:"states,omitempty"`
	PackedStates     []byte                  `json:"packed_states,omitempty"`
	Summary          playlistAuditSummary    `json:"summary"`
	CheckedNS        int64                   `json:"checked_ns"`
}

type playlistAuditCacheDocument struct {
	Version int                                `json:"version"`
	Root    string                             `json:"root"`
	Entries map[string]playlistAuditCacheEntry `json:"entries"`
}

type playlistAuditIndexDocument struct {
	Version int              `json:"version"`
	Root    string           `json:"root"`
	Entries map[string]int64 `json:"entries"`
}

func playlistAuditEntryKey(jobID string) []byte {
	sum := sha256.Sum256([]byte(jobID))
	return []byte("app/library/playlist-audit-entry-v2/" + hex.EncodeToString(sum[:16]))
}

func packPlaylistAuditStates(states []playlistAuditRowState) []byte {
	if len(states) == 0 {
		return nil
	}
	packed := make([]byte, len(states))
	for i, s := range states {
		var b byte
		if s.Present {
			b |= auditFlagPresent
		}
		if s.AlbumPresent {
			b |= auditFlagAlbumPresent
		}
		if s.AlbumIncomplete {
			b |= auditFlagAlbumIncomplete
		}
		if s.AlbumCompletionNeeded {
			b |= auditFlagAlbumCompletionNeeded
		}
		if s.AlbumCompletionUnknown {
			b |= auditFlagAlbumCompletionUnknown
		}
		packed[i] = b
	}
	return packed
}

func unpackPlaylistAuditStates(packed []byte) []playlistAuditRowState {
	if len(packed) == 0 {
		return nil
	}
	states := make([]playlistAuditRowState, len(packed))
	for i, b := range packed {
		states[i] = playlistAuditRowState{
			Present:                b&auditFlagPresent != 0,
			AlbumPresent:           b&auditFlagAlbumPresent != 0,
			AlbumIncomplete:        b&auditFlagAlbumIncomplete != 0,
			AlbumCompletionNeeded:  b&auditFlagAlbumCompletionNeeded != 0,
			AlbumCompletionUnknown: b&auditFlagAlbumCompletionUnknown != 0,
		}
	}
	return states
}

func (a *App) loadPlaylistAuditIndex(root string) playlistAuditIndexDocument {
	empty := playlistAuditIndexDocument{Version: playlistAuditCacheVersion, Root: filepath.Clean(root), Entries: map[string]int64{}}
	doc := playlistAuditIndexDocument{}
	found, err := a.loadJSONSetting(playlistAuditIndexKey, &doc)
	if err != nil || !found || doc.Entries == nil || doc.Version != playlistAuditCacheVersion || !strings.EqualFold(filepath.Clean(doc.Root), empty.Root) {
		return empty
	}
	return doc
}

// loadPlaylistAuditCacheEntry 按 jobID 独立读取单条审计缓存，避免反序列化整份多歌单大文档。
func (a *App) loadPlaylistAuditCacheEntry(root, jobID string) (playlistAuditCacheEntry, bool) {
	if a == nil || strings.TrimSpace(jobID) == "" {
		return playlistAuditCacheEntry{}, false
	}
	idx := a.loadPlaylistAuditIndex(root)
	if _, ok := idx.Entries[jobID]; !ok {
		return playlistAuditCacheEntry{}, false
	}
	var entry playlistAuditCacheEntry
	found, err := a.loadJSONSetting(playlistAuditEntryKey(jobID), &entry)
	if err != nil || !found {
		return playlistAuditCacheEntry{}, false
	}
	if len(entry.States) == 0 && len(entry.PackedStates) > 0 {
		entry.States = unpackPlaylistAuditStates(entry.PackedStates)
	}
	return entry, len(entry.States) > 0
}

func (a *App) loadPlaylistAuditCache(root string) playlistAuditCacheDocument {
	empty := playlistAuditCacheDocument{Version: playlistAuditCacheVersion, Root: filepath.Clean(root), Entries: map[string]playlistAuditCacheEntry{}}
	idx := a.loadPlaylistAuditIndex(root)
	for jobID := range idx.Entries {
		if entry, ok := a.loadPlaylistAuditCacheEntry(root, jobID); ok {
			empty.Entries[jobID] = entry
		}
	}
	return empty
}

func (a *App) savePlaylistAuditCacheEntry(root, jobID string, entry playlistAuditCacheEntry) error {
	if a == nil || strings.TrimSpace(jobID) == "" || len(entry.States) == 0 {
		return nil
	}
	// 以单字节位图紧凑编码状态行，不重复序列化冗长的布尔结构体切片。
	compact := playlistAuditCacheEntry{
		PlaylistDigest:   entry.PlaylistDigest,
		LibrarySignature: entry.LibrarySignature,
		PackedStates:     packPlaylistAuditStates(entry.States),
		Summary:          entry.Summary,
		CheckedNS:        entry.CheckedNS,
	}
	entryRaw, err := json.Marshal(compact)
	if err != nil {
		return err
	}
	if len(entryRaw) > playlistAuditMaxEntrySize {
		return nil
	}
	// 独立写入单条缓存与异步淘汰旧条目都在锁外完成，锁内只更新轻量索引文档。
	if err := a.casMutateJSON(playlistAuditEntryKey(jobID), func(found bool, current []byte) ([]byte, error) {
		return entryRaw, nil
	}); err != nil {
		return err
	}
	var evicted []string
	a.playlistAuditMu.Lock()
	type staleEntry struct {
		id string
		at int64
	}
	err = a.casMutateJSON(playlistAuditIndexKey, func(found bool, raw []byte) ([]byte, error) {
		idx := playlistAuditIndexDocument{Version: playlistAuditCacheVersion, Root: filepath.Clean(root), Entries: map[string]int64{}}
		if found && len(raw) > 0 {
			var existing playlistAuditIndexDocument
			if json.Unmarshal(raw, &existing) == nil && existing.Entries != nil && strings.EqualFold(filepath.Clean(existing.Root), filepath.Clean(root)) && existing.Version == playlistAuditCacheVersion {
				idx = existing
			}
		}
		if idx.Entries == nil {
			idx.Entries = map[string]int64{}
		}
		evicted = nil
		idx.Entries[jobID] = compact.CheckedNS
		cutoff := a.now().Add(-playlistAuditCacheTTL).UnixNano()
		stale := make([]staleEntry, 0, len(idx.Entries))
		for id, checkedNS := range idx.Entries {
			if checkedNS < cutoff {
				delete(idx.Entries, id)
				evicted = append(evicted, id)
				continue
			}
			stale = append(stale, staleEntry{id: id, at: checkedNS})
		}
		if len(idx.Entries) > playlistAuditCacheEntries {
			sort.Slice(stale, func(i, j int) bool { return stale[i].at < stale[j].at })
			for _, item := range stale[:len(idx.Entries)-playlistAuditCacheEntries] {
				delete(idx.Entries, item.id)
				evicted = append(evicted, item.id)
			}
		}
		return json.Marshal(idx)
	})
	a.playlistAuditMu.Unlock()
	if err != nil {
		return err
	}
	if a.engine != nil && len(evicted) > 0 {
		mutations := make([]dataengine.Mutation, 0, len(evicted))
		for _, id := range evicted {
			mutations = append(mutations, dataengine.Mutation{Key: playlistAuditEntryKey(id), Delete: true})
		}
		_, _ = a.engine.CompareAndSwap(nil, mutations)
	}
	return nil
}

func playlistRowsDigest(name string, rows []playlistTrack) string {
	raw, err := json.Marshal(struct {
		Name string          `json:"name"`
		Rows []playlistTrack `json:"rows"`
	}{Name: name, Rows: rows})
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func playlistLibrarySignature(entries []audiorelease.Entry) string {
	h := sha256.New()
	write := func(values ...string) {
		for _, value := range values {
			_, _ = h.Write([]byte(value))
			_, _ = h.Write([]byte{0})
		}
	}
	for _, entry := range entries {
		write(entry.RequestID, entry.RootID, strconv.Itoa(entry.Track), entry.File, entry.Format, entry.DecodeState, entry.SHA256,
			entry.Origin, entry.SourceName, entry.AliasOfRequestID, strconv.FormatBool(entry.FilePresent))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (entry playlistAuditCacheEntry) valid(playlistDigest, librarySignature string, count int, now time.Time) bool {
	return entry.PlaylistDigest != "" && entry.PlaylistDigest == playlistDigest &&
		entry.LibrarySignature != "" && entry.LibrarySignature == librarySignature &&
		len(entry.States) == count && entry.Summary.Total == count && entry.CheckedNS > 0 &&
		now.Sub(time.Unix(0, entry.CheckedNS)) <= playlistAuditCacheTTL
}
