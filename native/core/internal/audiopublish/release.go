// Package audiopublish copies one controlled audio file into an album folder.
// The source stays in place. This is not a site download and not a production verification.
package audiopublish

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
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/pathcomponent"
)

var ErrConflict = errors.New("library release conflict")

// Request publishes one WAV that the caller already obtained from a controlled source.
type Request struct {
	RequestID string
	Artist    string
	Album     string
	Title     string
	Track     int
	Library   string
	SourceURL string
	Now       time.Time
}

// Result is the organized file. Downloaded stays false because the bytes were not taken from a tracker or streaming service.
type Result struct {
	RequestID          string `json:"request_id"`
	Path               string `json:"path"`
	SHA256             string `json:"sha256"`
	SourcePreserved    bool   `json:"source_preserved"`
	Organized          bool   `json:"organized"`
	Origin             string `json:"origin"`
	Replayed           bool   `json:"replayed"`
	Downloaded         bool   `json:"downloaded"`
	ProductionVerified bool   `json:"production_verified"`
}

type record struct {
	RequestID string `json:"request_id"`
	Track     int    `json:"track,omitempty"`
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Origin    string `json:"origin"`
	State     string `json:"state"`
}

// Publish reads a loopback WAV, checks the header, and renames a synced copy inside the library.
func Publish(ctx context.Context, engine *dataengine.Engine, input Request) (Result, error) {
	if engine == nil || !validID(input.RequestID) || input.Track < 1 || input.Track > 999 || input.Now.IsZero() {
		return Result{}, dataengine.ErrInvalidRequest
	}
	artist, album, title, err := cleanNames(input.Artist, input.Album, input.Title)
	if err != nil {
		return Result{}, err
	}
	library, err := filepath.Abs(input.Library)
	if err != nil {
		return Result{}, dataengine.ErrInvalidRequest
	}
	endpoint, err := loopback(input.SourceURL)
	if err != nil {
		return Result{}, err
	}
	if existing, found, err := read(engine, input.RequestID); err != nil {
		return Result{}, err
	} else if found && existing.State == "published" {
		if err := sameFile(existing.Path, existing.SHA256); err != nil {
			return Result{}, err
		}
		return resultFrom(existing, true), nil
	}
	body, err := fetch(ctx, endpoint)
	if err != nil {
		return Result{}, err
	}
	if err := validateWAV(body); err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	folder := filepath.Join(library, artist, album)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return Result{}, err
	}
	// 文件名不再带音轨序号前缀；同一专辑目录内不同音轨标题重名时，按稳定
	// 顺序追加“ (2)”“ (3)”等后缀。目标路径从首次检查到 CAS 提交全程持锁，
	// 同 RequestID 并发发布在锁内重读记录后走 replay。
	var dest string
	var unlockPath func()
	for suffix := 1; ; suffix++ {
		dest = filepath.Join(folder, publishTrackName(title, suffix))
		unlockPath = lockPublishPath(dest)
		if existing, found, err := read(engine, input.RequestID); err != nil {
			unlockPath()
			return Result{}, err
		} else if found && existing.State == "published" {
			unlockPath()
			if err := sameFile(existing.Path, existing.SHA256); err != nil {
				return Result{}, err
			}
			return resultFrom(existing, true), nil
		}
		occupied, occupiedErr := publishPathOwnedByOtherTrack(engine, dest, input.Track)
		if occupiedErr != nil {
			unlockPath()
			return Result{}, occupiedErr
		}
		if !occupied {
			break
		}
		unlockPath()
		if suffix >= 9999 {
			return Result{}, ErrConflict
		}
	}
	defer unlockPath()
	tempFile, err := os.CreateTemp(folder, ".musicops-"+input.RequestID+"-*.publish")
	if err != nil {
		return Result{}, err
	}
	temp := tempFile.Name()
	if err := writeTempBody(tempFile, body); err != nil {
		_ = tempFile.Close()
		_ = os.Remove(temp)
		return Result{}, err
	}
	select {
	case <-ctx.Done():
		_ = os.Remove(temp)
		return Result{}, ctx.Err()
	default:
	}
	if _, err := os.Stat(dest); err == nil {
		_ = os.Remove(temp)
		return Result{}, ErrConflict
	}
	if err := claimTempNoOverwrite(temp, dest); err != nil {
		_ = os.Remove(temp)
		return Result{}, err
	}
	rollbackDest := func() {
		if sameFile(dest, digest) == nil {
			_ = os.Remove(dest)
		}
	}
	if err := sameFile(dest, digest); err != nil {
		rollbackDest()
		return Result{}, err
	}
	rec := record{RequestID: input.RequestID, Track: input.Track, Path: dest, SHA256: digest, Origin: "controlled_audio", State: "published"}
	encoded, err := json.Marshal(rec)
	if err != nil {
		rollbackDest()
		return Result{}, err
	}
	pathSum := sha256.Sum256([]byte(dest))
	pathKey := []byte("library/path/" + hex.EncodeToString(pathSum[:]))
	releaseKey := []byte("library/release/" + input.RequestID)
	ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: releaseKey, Absent: true}, {Key: pathKey, Absent: true}},
		[]dataengine.Mutation{{Key: releaseKey, Value: encoded}, {Key: pathKey, Value: []byte(input.RequestID)}},
	)
	if err != nil {
		rollbackDest()
		return Result{}, err
	}
	if !ok {
		// 先检查是否同 RequestID 已并发落库。
		if existing, found, readErr := read(engine, input.RequestID); readErr != nil {
			rollbackDest()
			return Result{}, readErr
		} else if found && existing.State == "published" {
			if existing.Path != dest {
				rollbackDest()
			}
			if err := sameFile(existing.Path, existing.SHA256); err != nil {
				return Result{}, err
			}
			return resultFrom(existing, true), nil
		}
		// 若 pathKey 指向已失效的旧路径（原文件已被外部清理/移动），允许接管该路径键。
		oldOwner, pathFound, pathErr := readRaw(engine, pathKey)
		if pathErr != nil {
			rollbackDest()
			return Result{}, pathErr
		}
		if pathFound {
			ok, err = engine.CompareAndSwap(
				[]dataengine.Condition{{Key: releaseKey, Absent: true}, {Key: pathKey, Value: oldOwner}},
				[]dataengine.Mutation{{Key: releaseKey, Value: encoded}, {Key: pathKey, Value: []byte(input.RequestID)}},
			)
			if err != nil {
				rollbackDest()
				return Result{}, err
			}
			if ok {
				return resultFrom(rec, false), nil
			}
		}
		rollbackDest()
		return Result{}, ErrConflict
	}
	return resultFrom(rec, false), nil
}

// publishTrackName 生成受控音频的目标文件名。suffix 为 1 时使用不带音轨
// 序号的干净标题。
func publishTrackName(title string, suffix int) string {
	if suffix <= 1 {
		return title + ".wav"
	}
	return fmt.Sprintf("%s (%d).wav", title, suffix)
}

// publishPathOwnedByOtherTrack 查询目标路径的私有路径键及所属发布记录，
// 已登记且音轨号不同的所有者、或没有可归属记录但已存在的同名普通文件都
// 会让当前发布改用重名后缀；同音轨冲突仍交由既有的 ErrConflict 处理。
func publishPathOwnedByOtherTrack(engine *dataengine.Engine, path string, track int) (bool, error) {
	pathSum := sha256.Sum256([]byte(path))
	pathKey := []byte("library/path/" + hex.EncodeToString(pathSum[:]))
	ownerRaw, found, err := readRaw(engine, pathKey)
	if err != nil {
		return false, err
	}
	if found {
		ownerID := string(ownerRaw)
		if validID(ownerID) {
			raw, ok, readErr := readRaw(engine, []byte("library/release/"+ownerID))
			if readErr != nil {
				return false, readErr
			}
			if ok {
				var owner record
				if json.Unmarshal(raw, &owner) != nil {
					return false, ErrConflict
				}
				return owner.Track > 0 && owner.Track != track, nil
			}
		}
	}
	// 没有可归属的发布记录时，目标位置已有普通文件就换用重名后缀，避免
	// 同名标题的不同音轨直接撞上 ErrConflict。
	info, statErr := os.Lstat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return false, nil
		}
		return false, statErr
	}
	return info.Mode().IsRegular(), nil
}

// RollbackUnrecorded removes a controlled-audio release file and its private
// audiopublish keys when downstream catalogue registration rejects the file,
// so a subsequent retry can fetch a fresh copy instead of endlessly replaying
// the rejected file.
func RollbackUnrecorded(engine *dataengine.Engine, requestID, path, digest string) error {
	if engine == nil || !validID(requestID) || strings.TrimSpace(path) == "" || strings.TrimSpace(digest) == "" {
		return nil
	}
	// 与 Publish 共用同一目标路径锁，避免回滚删除与并发发布落盘交错。
	unlock := lockPublishPath(path)
	defer unlock()
	existing, found, err := read(engine, requestID)
	if err != nil || !found {
		return err
	}
	if existing.Path != path || existing.SHA256 != digest {
		return nil
	}
	pathSum := sha256.Sum256([]byte(path))
	pathKey := []byte("library/path/" + hex.EncodeToString(pathSum[:]))
	releaseKey := []byte("library/release/" + requestID)
	rawRelease, releaseFound, err := readRaw(engine, releaseKey)
	if err != nil || !releaseFound {
		return err
	}
	conds := []dataengine.Condition{{Key: releaseKey, Value: rawRelease}}
	muts := []dataengine.Mutation{{Key: releaseKey, Delete: true}}
	if owner, ownerFound, ownerErr := readRaw(engine, pathKey); ownerErr == nil && ownerFound && string(owner) == requestID {
		conds = append(conds, dataengine.Condition{Key: pathKey, Value: owner})
		muts = append(muts, dataengine.Mutation{Key: pathKey, Delete: true})
	}
	ok, err := engine.CompareAndSwap(conds, muts)
	if err != nil || !ok {
		return err
	}
	if sameFile(path, digest) == nil {
		_ = os.Remove(path)
	}
	return nil
}

// claimTempNoOverwrite 将已写完的临时文件放到目标路径且绝不覆盖已有文件：
// 优先用 os.Link 的原子 EEXIST 语义；文件系统不支持硬链接时在路径锁下
// 重新确认目标不存在再 rename。
func claimTempNoOverwrite(temp, dest string) error {
	if err := os.Link(temp, dest); err == nil {
		_ = os.Remove(temp)
		return nil
	} else if errors.Is(err, os.ErrExist) || os.IsExist(err) {
		return ErrConflict
	}
	if _, err := os.Stat(dest); err == nil {
		return ErrConflict
	} else if !os.IsNotExist(err) {
		return err
	}
	return renameFileWithRetry(temp, dest)
}

type publishPathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	publishPathLocksMu sync.Mutex
	publishPathLocks   = map[string]*publishPathLockEntry{}
)

// lockPublishPath 对同一目标路径串行化发布检查、文件落盘与记录提交。
func lockPublishPath(path string) func() {
	key := filepath.Clean(path)
	if abs, err := filepath.Abs(key); err == nil {
		key = filepath.Clean(abs)
	}
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	publishPathLocksMu.Lock()
	entry := publishPathLocks[key]
	if entry == nil {
		entry = &publishPathLockEntry{}
		publishPathLocks[key] = entry
	}
	entry.refs++
	publishPathLocksMu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		publishPathLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 && publishPathLocks[key] == entry {
			delete(publishPathLocks, key)
		}
		publishPathLocksMu.Unlock()
	}
}

var renameFile = os.Rename

func renameFileWithRetry(oldPath, newPath string) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = renameFile(oldPath, newPath); err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrPermission) {
			return err
		}
		if attempt < 4 {
			time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
		}
	}
	return err
}

func fetch(ctx context.Context, endpoint *url.URL) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20+1))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || len(body) == 0 || len(body) > 8<<20 {
		return nil, errors.New("controlled audio response was rejected")
	}
	return body, nil
}

func validateWAV(body []byte) error {
	if len(body) < 44 || string(body[0:4]) != "RIFF" || string(body[8:12]) != "WAVE" {
		return errors.New("audio is not a WAV file")
	}
	format := binary.LittleEndian.Uint16(body[20:22])
	channels := binary.LittleEndian.Uint16(body[22:24])
	rate := binary.LittleEndian.Uint32(body[24:28])
	if format != 1 || (channels != 1 && channels != 2) || rate == 0 {
		return errors.New("WAV layout is not supported")
	}
	if !bytesContains(body[12:], []byte("data")) {
		return errors.New("WAV data chunk is missing")
	}
	return nil
}

func writeTempBody(file *os.File, body []byte) error {
	if _, err := file.Write(body); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	return file.Close()
}

func sameFile(path, digest string) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != digest {
		return ErrConflict
	}
	return nil
}

func loopback(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" {
		return nil, dataengine.ErrInvalidRequest
	}
	return parsed, nil
}

func cleanNames(artist, album, title string) (string, string, string, error) {
	out := []string{}
	for _, raw := range []string{artist, album, title} {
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

func validID(id string) bool {
	if len(id) < 1 || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func read(engine *dataengine.Engine, id string) (record, bool, error) {
	var rec record
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		raw, ok, err := v.Get([]byte("library/release/" + id))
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

func readRaw(engine *dataengine.Engine, key []byte) ([]byte, bool, error) {
	var out []byte
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		raw, ok, err := v.Get(key)
		if err != nil || !ok {
			return err
		}
		found = true
		out = append([]byte(nil), raw...)
		return nil
	})
	return out, found, err
}

func resultFrom(rec record, replayed bool) Result {
	return Result{RequestID: rec.RequestID, Path: rec.Path, SHA256: rec.SHA256, SourcePreserved: true, Organized: true, Origin: rec.Origin, Replayed: replayed}
}

func bytesContains(haystack, needle []byte) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(haystack, needle []byte) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
