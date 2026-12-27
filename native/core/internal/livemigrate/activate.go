// Package livemigrate turns a 0.4.31 SQLite profile into the live Go
// library index, review queue and token ledger. It does not move or
// modify audio files. The cold archive from sqlitemigrate is kept.
package livemigrate

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/sqlitemigrate"
	"github.com/wsdbb72/MusicOps/native/core/internal/sqliteuri"
	"github.com/wsdbb72/MusicOps/native/core/internal/tokenledger"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"

	_ "modernc.org/sqlite"
)

const receiptKey = "app/migration/live"
const eventsKey = "app/migration/events"

// Report is the live-migration receipt.
type Report struct {
	SourceSHA256    string   `json:"source_sha256"`
	SourceSize      int64    `json:"source_size,omitempty"`
	SourceModTimeNS int64    `json:"source_mtime_ns,omitempty"`
	WALSize         int64    `json:"wal_size,omitempty"`
	WALModTimeNS    int64    `json:"wal_mtime_ns,omitempty"`
	Library         int      `json:"library"`
	Jobs            int      `json:"jobs"`
	Tokens          int      `json:"tokens"`
	Events          int      `json:"events"`
	LibraryKeys     []string `json:"library_keys"`
	JobIDs          []string `json:"job_ids"`
	TokenIDs        []string `json:"token_ids"`
	Replayed        bool     `json:"replayed"`
	Notes           []string `json:"notes"`
}

type libraryKey struct {
	RequestID string `json:"request_id"`
	RootID    string `json:"root_id"`
	Track     int    `json:"track"`
}

type storedReceipt struct {
	Report
	Files []libraryKey `json:"files"`
}

// Activate imports one Python profile into the open native engine.
// Missing sqlite is a skipped success. A matching receipt is a replay.
func Activate(engine *dataengine.Engine, profile string, flows *workflow.Repository, ledger *tokenledger.Ledger, now time.Time) (Report, error) {
	if engine == nil || flows == nil || ledger == nil || now.IsZero() {
		return Report{}, dataengine.ErrInvalidRequest
	}
	sqlitePath := filepath.Join(profile, "state", "musicops.sqlite")
	sourceInfo, err := os.Stat(sqlitePath)
	if errors.Is(err, os.ErrNotExist) {
		return Report{Notes: []string{"没有旧版数据库"}}, nil
	}
	if err != nil {
		return Report{}, err
	}
	sourceSize := sourceInfo.Size()
	sourceModTimeNS := sourceInfo.ModTime().UnixNano()
	var walSize, walModTimeNS int64
	if walInfo, walErr := os.Stat(sqlitePath + "-wal"); walErr == nil {
		walSize = walInfo.Size()
		walModTimeNS = walInfo.ModTime().UnixNano()
	}
	if old, ok, readErr := readReceipt(engine); readErr != nil {
		return Report{}, readErr
	} else if ok && old.SourceSHA256 != "" &&
		old.SourceSize == sourceSize && old.SourceModTimeNS == sourceModTimeNS &&
		old.WALSize == walSize && old.WALModTimeNS == walModTimeNS {
		old.Replayed = true
		return old.Report, nil
	}
	sum, err := fileSHA(sqlitePath)
	if err != nil {
		return Report{}, err
	}
	if old, ok, err := readReceipt(engine); err != nil {
		return Report{}, err
	} else if ok {
		if old.SourceSHA256 != sum {
			// 回执已存在但旧库内容已变化：必须在执行任何迁移副作用之前直接拒绝。
			return Report{}, errors.New("迁移回执已存在且来源不同，拒绝覆盖")
		}
		if old.SourceSize != sourceSize || old.SourceModTimeNS != sourceModTimeNS ||
			old.WALSize != walSize || old.WALModTimeNS != walModTimeNS {
			old.SourceSize = sourceSize
			old.SourceModTimeNS = sourceModTimeNS
			old.WALSize = walSize
			old.WALModTimeNS = walModTimeNS
			var raw []byte
			var found bool
			if err := engine.View(func(v *dataengine.View) error {
				var viewErr error
				raw, found, viewErr = v.Get([]byte(receiptKey))
				return viewErr
			}); err != nil {
				return Report{}, err
			}
			if !found {
				return Report{}, errors.New("迁移回执在指纹更新时消失")
			}
			encoded, marshalErr := json.Marshal(old)
			if marshalErr != nil {
				return Report{}, marshalErr
			}
			if _, casErr := engine.CompareAndSwap(
				[]dataengine.Condition{{Key: []byte(receiptKey), Value: raw}},
				[]dataengine.Mutation{{Key: []byte(receiptKey), Value: encoded}},
			); casErr != nil {
				return Report{}, casErr
			}
		}
		old.Replayed = true
		return old.Report, nil
	}
	if _, err = sqlitemigrate.Import(engine, sqlitePath); err != nil && !errors.Is(err, sqlitemigrate.ErrConflict) {
		return Report{}, err
	}
	if _, err = sqlitemigrate.Project(engine, 0); err != nil && !errors.Is(err, sqlitemigrate.ErrConflict) {
		return Report{}, err
	}
	db, cleanup, err := openCopy(sqlitePath)
	if err != nil {
		return Report{}, err
	}
	defer cleanup()
	libraryRoot, dirErr := libraryDir(db)
	report := Report{SourceSHA256: sum, SourceSize: sourceSize, SourceModTimeNS: sourceModTimeNS, WALSize: walSize, WALModTimeNS: walModTimeNS, Notes: []string{"音乐文件保持原路径，没有复制或改写", "旧库归档仍保留，回退时不会删除"}}
	if dirErr != nil {
		report.Notes = append(report.Notes, "读取旧库音乐库目录失败："+dirErr.Error())
	}
	var files []libraryKey
	var libraryNotes []string
	files, report.Library, libraryNotes, err = importLibrary(engine, db, libraryRoot)
	if err != nil {
		return Report{}, err
	}
	report.Notes = append(report.Notes, libraryNotes...)
	report.LibraryKeys = make([]string, len(files))
	for i, file := range files {
		report.LibraryKeys[i] = file.RequestID
	}
	report.JobIDs, err = importJobs(flows, db, now)
	if err != nil {
		return Report{}, err
	}
	report.Jobs = len(report.JobIDs)
	report.TokenIDs, err = importTokens(ledger, db, now)
	if err != nil {
		return Report{}, err
	}
	report.Tokens = len(report.TokenIDs)
	report.Events, err = importEvents(engine, db)
	if err != nil {
		return Report{}, err
	}
	stored := storedReceipt{Report: report, Files: files}
	encoded, err := json.Marshal(stored)
	if err != nil {
		return Report{}, err
	}
	ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: []byte(receiptKey), Absent: true}},
		[]dataengine.Mutation{{Key: []byte(receiptKey), Value: encoded}},
	)
	if err != nil {
		return Report{}, err
	}
	if !ok {
		if old, found, err := readReceipt(engine); err != nil {
			return Report{}, err
		} else if found && old.SourceSHA256 == sum {
			old.Replayed = true
			return old.Report, nil
		}
		return Report{}, errors.New("迁移回执已存在且来源不同，拒绝覆盖")
	}
	return report, nil
}

// Rollback removes the live index, held jobs and migrated token rows
// recorded by the receipt. If no receipt exists (e.g. a previous migration
// failed mid-way), it cleans up any partial migrated live records it can
// identify. Audio files and the cold archive stay.
func Rollback(engine *dataengine.Engine, flows *workflow.Repository, ledger *tokenledger.Ledger) error {
	stored, ok, err := readReceipt(engine)
	if err != nil {
		return err
	}
	if !ok {
		cleaned, resetErr := resetPartial(engine, flows, ledger)
		if resetErr != nil {
			return resetErr
		}
		if cleaned == 0 {
			return errors.New("未找到迁移回执，无法回退")
		}
		return nil
	}
	for _, file := range stored.Files {
		if err := audiorelease.RemoveIndexed(engine, file.RequestID, file.RootID, file.Track); err != nil {
			return err
		}
	}
	for _, id := range stored.JobIDs {
		if err := flows.RemoveHeld(id); err != nil {
			return err
		}
	}
	bySite := map[string][]string{}
	for _, id := range stored.TokenIDs {
		site, request, ok := strings.Cut(id, "/")
		if ok {
			bySite[site] = append(bySite[site], request)
		}
	}
	for site, ids := range bySite {
		if err := ledger.RemoveImported(site, ids); err != nil {
			return err
		}
	}
	raw, found, err := func() ([]byte, bool, error) {
		var raw []byte
		var found bool
		err := engine.View(func(v *dataengine.View) error {
			var err error
			raw, found, err = v.Get([]byte(receiptKey))
			return err
		})
		return raw, found, err
	}()
	if err != nil || !found {
		return err
	}
	_, err = engine.CompareAndSwap(
		[]dataengine.Condition{{Key: []byte(receiptKey), Value: raw}},
		[]dataengine.Mutation{
			{Key: []byte(receiptKey), Delete: true},
			{Key: []byte(eventsKey), Delete: true},
		},
	)
	return err
}

func resetPartial(engine *dataengine.Engine, flows *workflow.Repository, ledger *tokenledger.Ledger) (int, error) {
	cleaned := 0
	if entries, err := audiorelease.List(engine); err != nil {
		return cleaned, err
	} else {
		for _, entry := range entries {
			if entry.SourceName != "migrated" {
				continue
			}
			if err := audiorelease.RemoveIndexed(engine, entry.RequestID, entry.RootID, entry.Track); err != nil {
				return cleaned, err
			}
			cleaned++
		}
	}
	if flows != nil {
		var cursor []byte
		for {
			page, err := flows.List(cursor, 200)
			if err != nil {
				return cleaned, err
			}
			for _, job := range page.Jobs {
				// ImportHeld stores migrated jobs as needs_review with the
				// "migrated" error class (the marker RemoveHeld also requires).
				// A job the user has since moved on (retried, skipped, ...) is
				// no longer a pristine migration leftover and stays.
				if job.ErrorClass == "migrated" && job.Stage == "needs_review" && strings.HasPrefix(job.Message, "从旧版迁入") {
					if err := flows.RemoveHeld(job.ID); err != nil {
						return cleaned, err
					}
					cleaned++
				}
			}
			if len(page.Next) == 0 {
				break
			}
			cursor = page.Next
		}
	}
	if ledger != nil {
		for _, site := range tokenledger.TokenSites {
			removed, err := ledger.RemoveAllImported(site)
			if err != nil {
				return cleaned, err
			}
			cleaned += removed
		}
	}
	var eventsRaw []byte
	var eventsFound bool
	err := engine.View(func(v *dataengine.View) error {
		var err error
		eventsRaw, eventsFound, err = v.Get([]byte(eventsKey))
		return err
	})
	if err != nil {
		return cleaned, err
	}
	if eventsFound {
		if ok, casErr := engine.CompareAndSwap(
			[]dataengine.Condition{{Key: []byte(eventsKey), Value: eventsRaw}},
			[]dataengine.Mutation{{Key: []byte(eventsKey), Delete: true}},
		); casErr != nil {
			return cleaned, casErr
		} else if ok {
			cleaned++
		}
	}
	return cleaned, nil
}

func importLibrary(engine *dataengine.Engine, db *sql.DB, libraryRoot string) ([]libraryKey, int, []string, error) {
	if !tableExists(db, "library_files") {
		return nil, 0, nil, nil
	}
	rows, err := db.Query(`SELECT payload FROM library_files`)
	if err != nil {
		return nil, 0, nil, err
	}
	defer rows.Close()
	var out []libraryKey
	var notes []string
	seenRoot := map[string]int{}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, 0, notes, err
		}
		var row map[string]any
		if json.Unmarshal([]byte(payload), &row) != nil {
			continue
		}
		if str(row, "location_state") != "" && str(row, "location_state") != "library" {
			continue
		}
		path := str(row, "path")
		if path == "" || !filepath.IsAbs(path) {
			continue
		}
		artist := firstNonEmpty(str(row, "albumartist"), str(row, "artist"), "未知艺人")
		album := firstNonEmpty(str(row, "album"), "未知专辑")
		root := safeID("alb-", artist+"-"+album, 80)
		track := intFrom(row["tracknumber"])
		if track < 1 {
			track = intFrom(row["track"])
		}
		if track < 1 {
			seenRoot[root]++
			track = seenRoot[root]
		}
		if track > 999 {
			continue
		}
		request := safeID("file-", path, 80)
		format := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		startTrack := track
		var ok bool
		skipped := false
		for attempt := 0; attempt < 20 && track <= 999; attempt++ {
			ok, err = audiorelease.IndexExisting(engine, audiorelease.Existing{
				RequestID: request, RootID: root, Track: track, Path: path, Library: libraryRoot, Format: format, SourceName: "migrated",
				MetadataOnly: true,
			})
			if err != nil {
				// 迁移时单条旧文件缺失、无权限、格式不支持或记录冲突只跳过并记入 Notes，
				// 不让一条陈旧记录导致整次迁移永久失败；存储/引擎级错误仍中止。
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) ||
					errors.Is(err, dataengine.ErrInvalidRequest) || errors.Is(err, audiorelease.ErrConflict) {
					notes = append(notes, fmt.Sprintf("跳过旧库文件 %s：%v", path, err))
					skipped = true
					break
				}
				return nil, 0, notes, err
			}
			if ok {
				break
			}
			track++
		}
		if skipped {
			continue
		}
		if !ok {
			if existingTrack, exists, lookupErr := audiorelease.LookupIndexedTrack(engine, request, root, path, "migrated", startTrack, 20); lookupErr != nil {
				return nil, 0, notes, lookupErr
			} else if exists {
				ok = true
				track = existingTrack
			}
		}
		if ok {
			out = append(out, libraryKey{RequestID: request, RootID: root, Track: track})
		}
	}
	return out, len(out), notes, rows.Err()
}

func importJobs(flows *workflow.Repository, db *sql.DB, now time.Time) ([]string, error) {
	if !tableExists(db, "evidence") {
		return nil, nil
	}
	rows, err := db.Query(`SELECT id, payload FROM evidence WHERE id LIKE 'workflow:%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		var row map[string]any
		if json.Unmarshal([]byte(payload), &row) != nil {
			continue
		}
		if hidden(row["hidden"]) {
			continue
		}
		stage := str(row, "stage")
		switch stage {
		case "completed", "cancelled", "skipped", "failed", "restored":
			continue
		}
		rawID := strings.TrimPrefix(id, "workflow:")
		if rawID == "" {
			rawID = str(row, "job_id")
		}
		jobID := fitID(rawID, 120)
		scene := str(row, "scene")
		switch scene {
		case "playlist", "complete", "upgrade", "fill", "expand":
		default:
			scene = "complete"
		}
		label := trim(scrub(firstNonEmpty(str(row, "label"), str(row, "query"), jobID)), 500)
		message := "从旧版迁入，原阶段 " + firstNonEmpty(stage, "未知") + "。尚未继续下载或扣费，请核对后再处理。"
		if old := strings.TrimSpace(scrub(str(row, "message"))); old != "" {
			message += " 旧说明：" + trim(old, 240)
		}
		job := workflow.Job{
			ID: jobID, BatchID: jobID, RootID: jobID, Scene: scene, Kind: "album",
			TaskType: "album", TaskGroup: "process", Label: label, Message: message,
			ReviewKind: "interrupted", ErrorClass: "migrated",
			Revision: 1, CreatedNS: now.UnixNano(), UpdatedNS: now.UnixNano(), StageStartedNS: now.UnixNano(),
			Paused: hidden(row["paused"]),
		}
		created, err := flows.ImportHeld(job)
		if err != nil {
			return nil, err
		}
		if created {
			ids = append(ids, jobID)
		}
	}
	return ids, rows.Err()
}

func importTokens(ledger *tokenledger.Ledger, db *sql.DB, now time.Time) ([]string, error) {
	if !tableExists(db, "token_reservations") {
		return nil, nil
	}
	rows, err := db.Query(`SELECT site, resource_id, cost, state, id FROM token_reservations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var site, resource, state, id string
		var cost int
		if err := rows.Scan(&site, &resource, &cost, &state, &id); err != nil {
			return nil, err
		}
		if !tokenledger.IsTokenSite(site) {
			continue
		}
		request := fitID(id, 60)
		resource = fitID(resource, 60)
		result, err := ledger.ImportHistorical(now, site, resource, request, strings.ToUpper(state), cost)
		if err != nil {
			return nil, err
		}
		if result.LedgerRecorded && (result.State == tokenledger.StateRequestUnknown || result.State == tokenledger.StateConfirmed) {
			ids = append(ids, site+"/"+request)
		}
	}
	return ids, rows.Err()
}

func importEvents(engine *dataengine.Engine, db *sql.DB) (int, error) {
	if !tableExists(db, "events") {
		return 0, nil
	}
	rows, err := db.Query(`SELECT at, phase, COALESCE(task_id,''), payload FROM events ORDER BY seq DESC LIMIT 200`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type event struct {
		At      string `json:"at"`
		Phase   string `json:"phase"`
		TaskID  string `json:"task_id"`
		Message string `json:"message"`
	}
	var events []event
	for rows.Next() {
		var item event
		var payload string
		if err := rows.Scan(&item.At, &item.Phase, &item.TaskID, &payload); err != nil {
			return 0, err
		}
		item.Message = trim(scrub(payload), 240)
		events = append(events, item)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		return 0, err
	}
	_, err = engine.CompareAndSwap(
		[]dataengine.Condition{{Key: []byte(eventsKey), Absent: true}},
		[]dataengine.Mutation{{Key: []byte(eventsKey), Value: encoded}},
	)
	return len(events), err
}

func libraryDir(db *sql.DB) (string, error) {
	if !tableExists(db, "config_versions") {
		return "", nil
	}
	var payload string
	err := db.QueryRow(`SELECT payload FROM config_versions ORDER BY CAST(id AS INTEGER) DESC LIMIT 1`).Scan(&payload)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	var doc struct {
		Values struct {
			Paths struct {
				Library string `json:"library"`
			} `json:"paths"`
		} `json:"values"`
	}
	if err := json.Unmarshal([]byte(payload), &doc); err != nil {
		return "", fmt.Errorf("解析 config_versions: %w", err)
	}
	return doc.Values.Paths.Library, nil
}

func readReceipt(engine *dataengine.Engine) (storedReceipt, bool, error) {
	var raw []byte
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		var err error
		raw, found, err = v.Get([]byte(receiptKey))
		return err
	})
	if err != nil || !found {
		return storedReceipt{}, false, err
	}
	var stored storedReceipt
	if json.Unmarshal(raw, &stored) != nil {
		return storedReceipt{}, false, dataengine.ErrInvalidRequest
	}
	return stored, true, nil
}

// Read returns the receipt for the UI. found is false when nothing was migrated.
func Read(engine *dataengine.Engine) (Report, bool, error) {
	stored, found, err := readReceipt(engine)
	return stored.Report, found, err
}

func openCopy(source string) (*sql.DB, func(), error) {
	dir, err := os.MkdirTemp("", "musicops-live-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	copyPath := filepath.Join(dir, "source.sqlite")
	if err := copySQLiteFile(source, copyPath); err != nil {
		cleanup()
		return nil, nil, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Stat(source + suffix); statErr == nil {
			if err := copySQLiteFile(source+suffix, copyPath+suffix); err != nil {
				cleanup()
				return nil, nil, err
			}
		}
	}
	db, err := sql.Open("sqlite", sqliteuri.ReadOnlyDSN(copyPath))
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return db, func() { _ = db.Close(); cleanup() }, nil
}

func copySQLiteFile(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Events returns the scrubbed old events stored by Activate.
func Events(engine *dataengine.Engine) ([]map[string]string, error) {
	if engine == nil {
		return nil, dataengine.ErrInvalidRequest
	}
	var raw []byte
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		var err error
		raw, found, err = v.Get([]byte(eventsKey))
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	var events []map[string]string
	if json.Unmarshal(raw, &events) != nil {
		return nil, dataengine.ErrInvalidRequest
	}
	return events, nil
}

func tableExists(db *sql.DB, name string) bool {
	var found string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&found)
	return err == nil
}

func fileSHA(path string) (string, error) {
	hash := sha256.New()
	if err := hashFileInto(hash, path); err != nil {
		return "", err
	}
	if _, err := os.Stat(path + "-wal"); err == nil {
		_, _ = hash.Write([]byte{0})
		if err := hashFileInto(hash, path+"-wal"); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func hashFileInto(w io.Writer, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(w, file)
	return err
}

func fitID(raw string, limit int) string {
	if raw != "" && len(raw) <= limit && safeID("", raw, limit) == raw {
		return raw
	}
	return safeID("m-", raw, limit)
}

func safeID(prefix, raw string, limit int) string {
	var b strings.Builder
	b.WriteString(prefix)
	dropped := false
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == ':':
			b.WriteRune(r)
		default:
			dropped = true
		}
	}
	out := b.String()
	if !dropped && len(out) <= limit && len(out) > len(prefix) {
		return out
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := hex.EncodeToString(sum[:8])
	if len(out) <= len(prefix) {
		out = prefix + suffix
		if len(out) > limit {
			return out[:limit]
		}
		return out
	}
	// 保留可读前缀并附加哈希后缀，防止非 ASCII 路径或截断后碰撞。
	maxBase := limit - len(suffix) - 1
	if maxBase < len(prefix) {
		out = prefix + suffix
		if len(out) > limit {
			return out[:limit]
		}
		return out
	}
	if len(out) > maxBase {
		out = out[:maxBase]
	}
	return out + "-" + suffix
}

func str(row map[string]any, key string) string {
	value, ok := row[key]
	if !ok || value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	default:
		return ""
	}
}

func intFrom(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(typed))
		return n
	default:
		return 0
	}
}

func hidden(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func trim(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	end := 0
	for i := range value {
		if i > limit {
			break
		}
		end = i
	}
	return value[:end]
}

func scrub(value string) string {
	lower := strings.ToLower(value)
	for _, word := range []string{"cookie", "authkey", "torrent_pass", "password", "secret", "token"} {
		if strings.Contains(lower, word) {
			return "（已省略可能含凭据的内容）"
		}
	}
	return value
}
