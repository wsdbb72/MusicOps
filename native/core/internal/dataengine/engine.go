// Package dataengine is the embedded, durable KV foundation for MusicOps.
// No SQL server, CGO, network listener or Python runtime is required to use it.
package dataengine

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/cockroachdb/pebble/v2"
)

func pebbleCacheBytes() int64 {
	const defaultMB = 64
	raw := strings.TrimSpace(os.Getenv("MUSICOPS_PEBBLE_CACHE_MB"))
	if raw == "" {
		return defaultMB << 20
	}
	mb, err := strconv.Atoi(raw)
	if err != nil || mb < 8 {
		return defaultMB << 20
	}
	if mb > 512 {
		mb = 512
	}
	return int64(mb) << 20
}

var (
	ErrClosed           = errors.New("data engine is closed")
	ErrForeignDirectory = errors.New("refuse non-MusicOps data directory")
	ErrInvalidRequest   = errors.New("invalid data request")
)

const ownerFile = "MUSICOPS-ENGINE.json"
const initMarkerFile = "MUSICOPS-ENGINE.initializing"
const owner = `{"application":"MusicOps","engine":"pebble-v2","format":2}`
const initMarker = `{"application":"MusicOps","engine":"pebble-v2","initializing":true}`
const SchemaVersion = 2
const maxBatchBytes = 128 << 20

type Mutation struct {
	Key    []byte `json:"key"`
	Value  []byte `json:"value,omitempty"`
	Delete bool   `json:"delete,omitempty"`
}

// Condition compares exact bytes or asserts absence, within the same serialized
// write boundary as the mutations. It is suitable for leases and reservations.
type Condition struct {
	Key    []byte `json:"key"`
	Value  []byte `json:"value,omitempty"`
	Absent bool   `json:"absent,omitempty"`
}

type Engine struct {
	db     *pebble.DB
	life   sync.RWMutex
	write  sync.Mutex
	closed bool

	changeMu       sync.Mutex
	changeObserver ChangeObserver
}

func Open(directory string) (*Engine, error) {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(directory) == directory {
		return nil, ErrForeignDirectory
	}
	if info, err := os.Lstat(directory); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrForeignDirectory
	}
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(entries) != 0 {
		var temps []os.DirEntry
		hasOwner, hasInitMarker := false, false
		other := 0
		for _, entry := range entries {
			switch {
			case isOwnEngineTemp(entry):
				temps = append(temps, entry)
			case entry.Name() == ownerFile && entry.Type().IsRegular():
				hasOwner = true
			case entry.Name() == initMarkerFile && entry.Type().IsRegular():
				hasInitMarker = true
			default:
				other++
			}
		}
		if hasOwner {
			data, err := os.ReadFile(filepath.Join(directory, ownerFile))
			if err != nil || !bytes.Equal(data, []byte(owner)) {
				return nil, ErrForeignDirectory
			}
			for _, entry := range temps {
				_ = os.Remove(filepath.Join(directory, entry.Name()))
			}
			// owner 已落盘后，初始化标记无论完整还是半截都只是上次初始化残留，直接清理。
			if hasInitMarker {
				_ = os.Remove(filepath.Join(directory, initMarkerFile))
			}
		} else if hasInitMarker {
			data, err := os.ReadFile(filepath.Join(directory, initMarkerFile))
			// 完整标记或空/半截前缀（上次写标记时中断）且目录里只有标记/自身临时文件时
			// 可以安全恢复；其它内容或无标记的目录仍按外来目录拒绝。
			if err != nil || (!bytes.Equal(data, []byte(initMarker)) && !bytes.HasPrefix([]byte(initMarker), data)) {
				return nil, ErrForeignDirectory
			}
			if other != 0 {
				return nil, ErrForeignDirectory
			}
			for _, entry := range temps {
				_ = os.Remove(filepath.Join(directory, entry.Name()))
			}
			if err := writeOwner(directory); err != nil {
				return nil, err
			}
			_ = os.Remove(filepath.Join(directory, initMarkerFile))
		} else {
			// 目录里只有按前缀命中的临时文件、没有 owner 或有效初始化标记：这是外来目录，
			// 不能清理这些文件，也不能写入 owner 把它当成空目录接管。
			return nil, ErrForeignDirectory
		}
	} else {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return nil, err
		}
		if err := writeInitMarker(directory); err != nil {
			return nil, err
		}
		if err := writeOwner(directory); err != nil {
			return nil, err
		}
		_ = os.Remove(filepath.Join(directory, initMarkerFile))
	}
	db, err := pebble.Open(directory, &pebble.Options{
		CacheSize:                   pebbleCacheBytes(),
		MemTableSize:                16 << 20,
		MemTableStopWritesThreshold: 2,
		CompactionConcurrencyRange:  func() (int, int) { return 1, 1 },
	})
	if err != nil {
		return nil, err
	}
	engine := &Engine{db: db}
	value, closer, err := db.Get([]byte("system/schema"))
	if errors.Is(err, pebble.ErrNotFound) {
		err = db.Set([]byte("system/schema"), []byte("2"), pebble.Sync)
	} else if err == nil {
		valid := bytes.Equal(value, []byte("2"))
		closer.Close()
		if !valid {
			err = errors.New("unsupported native data schema")
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return engine, nil
}

func isOwnEngineTemp(entry os.DirEntry) bool {
	if entry == nil || !entry.Type().IsRegular() {
		return false
	}
	name := entry.Name()
	return strings.HasPrefix(name, ".musicops-engine-") && strings.HasSuffix(name, ".tmp")
}

func syncDirectory(directory string) {
	if dir, err := os.Open(directory); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
}

func writeInitMarker(directory string) error {
	// 与 owner 一样先写临时文件、Sync 后再原子重命名，避免写到一半中断留下
	// 空/半截的初始化标记。
	file, err := os.CreateTemp(directory, ".musicops-engine-*.tmp")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	if _, err = file.Write([]byte(initMarker)); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(tempPath, filepath.Join(directory, initMarkerFile)); err != nil {
		return err
	}
	cleanup = false
	syncDirectory(directory)
	return nil
}

func writeOwner(directory string) error {
	// 通过同目录临时文件 + Sync + Rename 原子落盘 owner 标记，避免首次打开中断留下半截文件导致永久 ErrForeignDirectory。
	file, err := os.CreateTemp(directory, ".musicops-engine-*.tmp")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	if _, err = file.Write([]byte(owner)); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(tempPath, filepath.Join(directory, ownerFile)); err != nil {
		return err
	}
	cleanup = false
	// 目录项本身也需要落盘，否则掉电后仍可能只看到临时文件或看不到 owner。
	syncDirectory(directory)
	return nil
}

func validKey(key []byte) bool {
	return len(key) > 0 && len(key) <= 4096 && !bytes.HasPrefix(key, []byte("system/"))
}

// ChangeObserver receives committed key mutations before CompareAndSwap returns.
// Slice values are borrowed for the duration of the call and must be treated as
// read-only. Production uses this to invalidate derived summaries without
// repeatedly scanning Pebble; observers must not call back into the engine.
type ChangeObserver func(conditions []Condition, mutations []Mutation)

// SetChangeObserver installs the process-wide committed-write observer. A
// single observer is sufficient because all derived caches belong to the App
// that owns this engine.
func (e *Engine) SetChangeObserver(observer ChangeObserver) {
	e.changeMu.Lock()
	e.changeObserver = observer
	e.changeMu.Unlock()
}

func (e *Engine) observer() ChangeObserver {
	e.changeMu.Lock()
	defer e.changeMu.Unlock()
	return e.changeObserver
}

// CompareAndSwap commits the whole batch only if every current value matches.
// Repositories own business receipts: progress uses sequence/fence deduplication,
// while critical commands atomically store their response with their state.
// There is no second, hidden per-write receipt log at this storage layer.
func (e *Engine) CompareAndSwap(conditions []Condition, mutations []Mutation) (bool, error) {
	if len(conditions) > 10000 || len(mutations) == 0 || len(mutations) > 10000 {
		return false, ErrInvalidRequest
	}
	size := 0
	for _, condition := range conditions {
		if !validKey(condition.Key) || condition.Absent && len(condition.Value) != 0 {
			return false, ErrInvalidRequest
		}
		size += len(condition.Key) + len(condition.Value)
	}
	for _, mutation := range mutations {
		if !validKey(mutation.Key) || mutation.Delete && len(mutation.Value) != 0 {
			return false, ErrInvalidRequest
		}
		size += len(mutation.Key) + len(mutation.Value)
	}
	if size > maxBatchBytes {
		return false, ErrInvalidRequest
	}
	e.life.RLock()
	if e.closed {
		e.life.RUnlock()
		return false, ErrClosed
	}
	e.write.Lock()
	unlock := func() {
		e.write.Unlock()
		e.life.RUnlock()
	}
	for _, condition := range conditions {
		current, closer, err := e.db.Get(condition.Key)
		if err != nil && !errors.Is(err, pebble.ErrNotFound) {
			unlock()
			return false, err
		}
		matches := errors.Is(err, pebble.ErrNotFound) && condition.Absent
		if err == nil {
			matches = !condition.Absent && bytes.Equal(current, condition.Value)
			closer.Close()
		}
		if !matches {
			unlock()
			return false, nil
		}
	}
	batch := e.db.NewBatch()
	defer batch.Close()
	for _, mutation := range mutations {
		var err error
		if mutation.Delete {
			err = batch.Delete(mutation.Key, nil)
		} else {
			err = batch.Set(mutation.Key, mutation.Value, nil)
		}
		if err != nil {
			unlock()
			return false, err
		}
	}
	if err := batch.Commit(pebble.Sync); err != nil {
		unlock()
		return false, err
	}
	observer := e.observer()
	unlock()
	if observer != nil {
		observer(conditions, mutations)
	}
	return true, nil
}

// View bounds snapshot lifetime to an in-process read callback. A repository
// finishes these reads before network calls, filesystem work or conditional writes.
func (e *Engine) View(read func(*View) error) error {
	e.life.RLock()
	defer e.life.RUnlock()
	if e.closed {
		return ErrClosed
	}
	snapshot := e.db.NewSnapshot()
	defer snapshot.Close()
	return read(&View{snapshot: snapshot})
}

func (e *Engine) Checkpoint(destination string) error {
	e.life.RLock()
	defer e.life.RUnlock()
	if e.closed {
		return ErrClosed
	}
	e.write.Lock()
	defer e.write.Unlock()
	if err := e.db.Checkpoint(destination, pebble.WithFlushedWAL()); err != nil {
		return err
	}
	return writeOwner(destination)
}

// Health performs a real read through the open database. It is deliberately
// independent of the HTTP process being able to answer: a container must
// restart when Pebble can no longer be read, even if the listener is alive.
func (e *Engine) Health() error {
	if e == nil || e.db == nil {
		return ErrClosed
	}
	e.life.RLock()
	defer e.life.RUnlock()
	if e.closed {
		return ErrClosed
	}
	value, closer, err := e.db.Get([]byte("system/schema"))
	if err != nil {
		return err
	}
	defer closer.Close()
	if !bytes.Equal(value, []byte(strconv.Itoa(SchemaVersion))) {
		return errors.New("native data schema is unavailable")
	}
	return nil
}

func (e *Engine) Close() error {
	e.life.Lock()
	defer e.life.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	return e.db.Close()
}

type View struct{ snapshot *pebble.Snapshot }
type Item struct {
	Key   []byte `json:"key"`
	Value []byte `json:"value"`
}
type Page struct {
	Items []Item `json:"items"`
	Next  []byte `json:"next"`
}

func (v *View) Get(key []byte) ([]byte, bool, error) {
	if !validKey(key) {
		return nil, false, ErrInvalidRequest
	}
	value, closer, err := v.snapshot.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	result := bytes.Clone(value)
	closer.Close()
	return result, true, nil
}

func prefixEnd(prefix []byte) []byte {
	end := bytes.Clone(prefix)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] != 255 {
			end[i]++
			return end[:i+1]
		}
	}
	return nil
}

func (v *View) Scan(prefix, after []byte, limit int) (Page, error) {
	page := Page{Items: make([]Item, 0)}
	if !validKey(prefix) || limit < 1 || limit > 200 || len(after) > 0 && !bytes.HasPrefix(after, prefix) {
		return page, ErrInvalidRequest
	}
	iter, err := v.snapshot.NewIter(&pebble.IterOptions{LowerBound: prefix, UpperBound: prefixEnd(prefix)})
	if err != nil {
		return page, err
	}
	defer iter.Close()
	valid := iter.First()
	if len(after) > 0 {
		valid = iter.SeekGE(after)
		if valid && bytes.Equal(iter.Key(), after) {
			valid = iter.Next()
		}
	}
	pageBytes := 0
	for valid && bytes.HasPrefix(iter.Key(), prefix) {
		if bytes.HasPrefix(iter.Key(), []byte("system/")) {
			valid = iter.Next()
			continue
		}
		size := len(iter.Key()) + len(iter.Value())
		if len(page.Items) == limit || len(page.Items) > 0 && pageBytes+size > 4<<20 {
			page.Next = bytes.Clone(page.Items[len(page.Items)-1].Key)
			break
		}
		page.Items = append(page.Items, Item{Key: bytes.Clone(iter.Key()), Value: bytes.Clone(iter.Value())})
		pageBytes += size
		valid = iter.Next()
	}
	return page, iter.Error()
}
