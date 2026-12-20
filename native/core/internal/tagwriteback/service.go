package tagwriteback

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/curation/fillverify"
)

const runKeyPrefix = "app/library/tag-writeback/runs/"

// Service owns the durable writeback ledger and serializes apply/revert operations.
type Service struct {
	engine  *dataengine.Engine
	backend Backend
	mu      sync.Mutex
	now     func() time.Time
}

func New(engine *dataengine.Engine, backend Backend) *Service {
	return &Service{engine: engine, backend: backend, now: time.Now}
}

func runKey(runID string) []byte {
	return []byte(runKeyPrefix + runID)
}

func validRunID(runID string) bool {
	if len(runID) == 0 || len(runID) > 96 {
		return false
	}
	for _, r := range runID {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func newRunID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "twb_" + hex.EncodeToString(raw[:]), nil
}

func cloneTagMap(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for key, values := range in {
		out[key] = append([]string(nil), values...)
	}
	return out
}

func normalizeInputTags(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for key, values := range in {
		canonical := strings.ToUpper(strings.TrimSpace(key))
		if canonical == "" {
			continue
		}
		if canonical == "LYRICS" || canonical == "UNSYNCEDLYRICS" {
			// 所有歌词写回路径统一追加署名；函数幂等，可安全重复调用。
			joined := lrc.AppendMusicOpsLyricsAttribution(strings.Join(values, "\n"))
			out[canonical] = []string{joined}
			continue
		}
		out[canonical] = append([]string(nil), values...)
	}
	return out
}

func fieldForTagKey(key string) string {
	switch strings.ToUpper(key) {
	case "TITLE":
		return "title"
	case "ARTIST", "ARTISTS":
		return "artist"
	case "ALBUM":
		return "album"
	case "ALBUMARTIST", "ALBUMARTISTS":
		return "album_artist"
	case "TRACKNUMBER":
		return "track_number"
	case "DISCNUMBER":
		return "disc_number"
	case "DATE", "YEAR":
		return "year"
	case "GENRE":
		return "genre"
	case "COMPOSER":
		return "composer"
	case "LYRICS":
		return "lyrics"
	default:
		return strings.ToLower(key)
	}
}

func beforeFieldText(before map[string][]string, field string) string {
	var keys []string
	switch field {
	case "title":
		keys = []string{"TITLE"}
	case "artist":
		keys = []string{"ARTIST", "ARTISTS"}
	case "album":
		keys = []string{"ALBUM"}
	case "album_artist":
		keys = []string{"ALBUMARTIST", "ALBUMARTISTS"}
	case "track_number":
		keys = []string{"TRACKNUMBER"}
	case "disc_number":
		keys = []string{"DISCNUMBER"}
	case "year":
		keys = []string{"DATE", "YEAR"}
	case "genre":
		keys = []string{"GENRE"}
	case "composer":
		keys = []string{"COMPOSER"}
	case "lyrics":
		keys = []string{"LYRICS"}
	}
	var values []string
	for _, key := range keys {
		for existingKey, vals := range before {
			if strings.EqualFold(existingKey, key) {
				values = append(values, vals...)
			}
		}
	}
	return strings.Join(values, " / ")
}

func canonicalTagLookup(in map[string][]string, keepEmpty bool) map[string][]string {
	out := make(map[string][]string, len(in))
	for key, values := range in {
		canonical := strings.ToUpper(strings.TrimSpace(key))
		if canonical == "" {
			continue
		}
		if len(values) == 0 {
			if keepEmpty {
				out[canonical] = nil
			}
			continue
		}
		out[canonical] = append([]string(nil), values...)
	}
	return out
}

func tagsEqual(a, b map[string][]string) bool {
	left, right := canonicalTagLookup(a, false), canonicalTagLookup(b, false)
	if len(left) != len(right) {
		return false
	}
	for key, values := range left {
		other, ok := right[key]
		if !ok || len(values) != len(other) {
			return false
		}
		for i := range values {
			if values[i] != other[i] {
				return false
			}
		}
	}
	return true
}

// changeFieldsMatch reports whether every field touched by the proposal still
// holds the expected value. expected is a full tag map or change.After; only
// keys present in expected are compared, so unrelated external changes do not
// hide a conflict on the fields this run actually wrote.
func changeFieldsMatch(current, expected map[string][]string) bool {
	now := canonicalTagLookup(current, false)
	want := canonicalTagLookup(expected, true)
	for key, values := range want {
		got := now[key]
		if len(got) != len(values) {
			return false
		}
		for i := range values {
			if got[i] != values[i] {
				return false
			}
		}
	}
	return true
}

// changeFieldsMatchBefore compares only the fields touched by After against
// their recorded Before values.
func changeFieldsMatchBefore(current, before, after map[string][]string) bool {
	touched := make(map[string][]string, len(after))
	beforeMap := canonicalTagLookup(before, true)
	for key := range after {
		canonical := strings.ToUpper(strings.TrimSpace(key))
		if canonical == "" {
			continue
		}
		touched[canonical] = beforeMap[canonical]
	}
	return changeFieldsMatch(current, touched)
}

func revertableStatus(status string) bool {
	switch status {
	case ChangeApplied, ChangeRevertFailed, ChangeInterrupted, ChangeWriting:
		return true
	default:
		return false
	}
}

func verifyChange(before map[string][]string, path string, input ChangeInput, after map[string][]string) (bool, string) {
	verified := true
	var reasons []string
	seenReason := map[string]bool{}
	addReason := func(reason string) {
		verified = false
		if reason == "" {
			reason = "提案未通过原文引文校验"
		}
		if !seenReason[reason] {
			seenReason[reason] = true
			reasons = append(reasons, reason)
		}
	}
	keys := make([]string, 0, len(after))
	for key := range after {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		values := after[key]
		field := fieldForTagKey(key)
		if len(values) == 0 {
			addReason(fmt.Sprintf("%s: 删除标签字段需要人工复核", key))
			continue
		}
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				addReason(fmt.Sprintf("%s: 目标值为空需要人工复核", key))
				continue
			}
			result := fillverify.VerifyProposal(fillverify.Proposal{
				Field:        field,
				Value:        value,
				Before:       beforeFieldText(before, field),
				Path:         path,
				Quote:        input.Quote,
				Source:       input.Source,
				Encoding:     input.Encoding,
				OriginalTags: before,
			})
			if !result.OK || !result.Verified || result.NeedsReview {
				addReason(fmt.Sprintf("%s: %s", key, result.Reason))
			}
		}
	}
	return verified, strings.Join(reasons, "; ")
}

func (s *Service) buildChanges(inputs []ChangeInput) ([]Change, error) {
	if len(inputs) == 0 {
		return nil, fmt.Errorf("%w: changes are required", ErrInvalidRequest)
	}
	if s.backend == nil {
		return nil, ErrBackendUnavailable
	}
	seenPaths := map[string]bool{}
	changes := make([]Change, 0, len(inputs))
	for _, input := range inputs {
		if strings.TrimSpace(input.Path) == "" || len(input.Tags) == 0 {
			return nil, fmt.Errorf("%w: path and tags are required", ErrInvalidRequest)
		}
		resolved, err := s.backend.ResolvePath(input.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: path rejected: %v", ErrInvalidRequest, err)
		}
		if strings.TrimSpace(resolved) == "" {
			return nil, fmt.Errorf("%w: empty resolved path", ErrInvalidRequest)
		}
		if seenPaths[resolved] {
			return nil, fmt.Errorf("%w: duplicate path %s", ErrInvalidRequest, resolved)
		}
		seenPaths[resolved] = true
		read, err := s.backend.ReadTags(resolved)
		if err != nil {
			return nil, fmt.Errorf("%w: read tags: %v", ErrInvalidRequest, err)
		}
		before := cloneTagMap(read)
		after := normalizeInputTags(input.Tags)
		if len(after) == 0 {
			return nil, fmt.Errorf("%w: tags are required", ErrInvalidRequest)
		}
		verified, reason := verifyChange(before, resolved, input, after)
		status := ChangeReady
		if !verified {
			status = ChangeNeedsReview
		}
		changes = append(changes, Change{
			Path:        resolved,
			Before:      before,
			After:       after,
			Status:      status,
			Reason:      reason,
			Verified:    verified,
			NeedsReview: !verified,
			Quote:       input.Quote,
			Source:      input.Source,
			Encoding:    input.Encoding,
		})
	}
	return changes, nil
}

// Preview 生成 dry-run diff 并逐条执行原文引文与版本守卫校验。
func (s *Service) Preview(inputs []ChangeInput) (PreviewResult, error) {
	changes, err := s.buildChanges(inputs)
	if err != nil {
		return PreviewResult{}, err
	}
	result := PreviewResult{Changes: changes}
	for _, change := range changes {
		if change.NeedsReview {
			result.NeedsReview++
		} else {
			result.Ready++
		}
	}
	return result, nil
}

// Apply 执行受控批量写回；默认跳过未通过校验的条目，allowUnverified 为 true 时才显式写入。
func (s *Service) Apply(inputs []ChangeInput, allowUnverified bool) (*Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine == nil {
		return nil, dataengine.ErrClosed
	}
	changes, err := s.buildChanges(inputs)
	if err != nil {
		return nil, err
	}
	runID, err := newRunID()
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	for i := range changes {
		if changes[i].NeedsReview {
			changes[i].Status = ChangeNeedsReview
		} else {
			changes[i].Status = ChangePending
		}
	}
	run := &Run{
		RunID:           runID,
		CreatedAt:       now,
		UpdatedAt:       now,
		Status:          StatusRunning,
		AllowUnverified: allowUnverified,
		Changes:         changes,
	}
	if err := s.saveRun(run, nil); err != nil {
		return nil, err
	}
	for i := range run.Changes {
		change := &run.Changes[i]
		if change.NeedsReview && !allowUnverified {
			change.Status = ChangeSkipped
			change.Error = "needs_review: " + change.Reason
			run.UpdatedAt = s.now().UTC()
			if err := s.saveRun(run, nil); err != nil {
				return run, err
			}
			continue
		}
		resolved, resolveErr := s.backend.ResolvePath(change.Path)
		if resolveErr != nil || resolved != change.Path {
			change.Status = ChangeFailed
			if resolveErr != nil {
				change.Error = "path rejected before write: " + resolveErr.Error()
			} else {
				change.Error = "resolved path changed before write"
			}
			run.UpdatedAt = s.now().UTC()
			if err := s.saveRun(run, nil); err != nil {
				return run, err
			}
			continue
		}
		// 写文件前先持久化 writing 状态（含 Before/After），崩溃恢复时才能识别
		// 未确认的写入并按当前标签对账，而不是留下不可撤销的孤儿修改。
		change.Status = ChangeWriting
		change.Error = ""
		run.UpdatedAt = s.now().UTC()
		if err := s.saveRun(run, nil); err != nil {
			return run, err
		}
		if writeErr := s.backend.WriteTags(resolved, cloneTagMap(change.After)); writeErr != nil {
			change.Status = ChangeFailed
			change.Error = writeErr.Error()
		} else {
			change.Status = ChangeApplied
			change.Error = ""
			s.backend.InvalidateScanCache(resolved)
		}
		run.UpdatedAt = s.now().UTC()
		if err := s.saveRun(run, nil); err != nil {
			return run, err
		}
	}
	finished := s.now().UTC()
	run.UpdatedAt = finished
	run.FinishedAt = &finished
	run.Status = finalRunStatus(run.Changes)
	if run.Status == StatusFailed {
		run.Error = "no change was applied"
	}
	if err := s.saveRun(run, nil); err != nil {
		return run, err
	}
	return run, nil
}

func finalRunStatus(changes []Change) string {
	applied := 0
	for _, change := range changes {
		if change.Status == ChangeApplied {
			applied++
		}
	}
	switch {
	case applied == len(changes) && len(changes) > 0:
		return StatusApplied
	case applied > 0:
		return StatusPartial
	default:
		return StatusFailed
	}
}

// Revert 按 run_id 将本次已应用的变更恢复为写前 Before 标签，并更新账本为 reverted。
func (s *Service) Revert(runID string) (*Run, error) {
	return s.RevertWithOptions(runID, false)
}

// RevertWithOptions 撤销一次写回；force 为 true 时允许覆盖已被外部修改的标签。
func (s *Service) RevertWithOptions(runID string, force bool) (*Run, error) {
	if !validRunID(strings.TrimSpace(runID)) {
		return nil, fmt.Errorf("%w: invalid run_id", ErrInvalidRequest)
	}
	runID = strings.TrimSpace(runID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine == nil {
		return nil, dataengine.ErrClosed
	}
	run, err := s.loadRun(runID)
	if err != nil {
		return nil, err
	}
	if run.Status == StatusRunning {
		return nil, fmt.Errorf("%w: run is still running", ErrRunNotRevertable)
	}
	if run.Status == StatusReverted {
		return run, nil
	}
	if s.backend == nil {
		return nil, ErrBackendUnavailable
	}
	revertFailed := 0
	for i := range run.Changes {
		change := &run.Changes[i]
		if !revertableStatus(change.Status) {
			continue
		}
		resolved, resolveErr := s.backend.ResolvePath(change.Path)
		if resolveErr != nil || resolved != change.Path {
			change.Status = ChangeRevertFailed
			if resolveErr != nil {
				change.Error = "revert path rejected: " + resolveErr.Error()
			} else {
				change.Error = "revert resolved path changed"
			}
			revertFailed++
			run.UpdatedAt = s.now().UTC()
			if err := s.saveRun(run, nil); err != nil {
				return run, err
			}
			continue
		}
		current, readErr := s.backend.ReadTags(resolved)
		if readErr != nil {
			change.Status = ChangeRevertFailed
			change.Error = "revert read tags failed: " + readErr.Error()
			revertFailed++
			run.UpdatedAt = s.now().UTC()
			if err := s.saveRun(run, nil); err != nil {
				return run, err
			}
			continue
		}
		if changeFieldsMatchBefore(current, change.Before, change.After) {
			// 当前标签已经等于写前状态（例如写入尚未发生或上次恢复后未落账），
			// 无需再次写文件，直接确认已恢复。
			change.Status = ChangeReverted
			change.Error = ""
			run.UpdatedAt = s.now().UTC()
			if err := s.saveRun(run, nil); err != nil {
				return run, err
			}
			continue
		}
		if !changeFieldsMatch(current, change.After) && !force {
			change.Status = ChangeRevertFailed
			change.Error = "revert conflict: current tags differ from recorded after and before; pass force to overwrite"
			revertFailed++
			run.UpdatedAt = s.now().UTC()
			if err := s.saveRun(run, nil); err != nil {
				return run, err
			}
			continue
		}
		if restoreErr := s.backend.RestoreTags(resolved, cloneTagMap(change.Before)); restoreErr != nil {
			change.Status = ChangeRevertFailed
			change.Error = "revert failed: " + restoreErr.Error()
			revertFailed++
		} else {
			change.Status = ChangeReverted
			change.Error = ""
			s.backend.InvalidateScanCache(resolved)
		}
		run.UpdatedAt = s.now().UTC()
		if err := s.saveRun(run, nil); err != nil {
			return run, err
		}
	}
	now := s.now().UTC()
	run.UpdatedAt = now
	if revertFailed == 0 {
		run.RevertedAt = &now
		run.Status = StatusReverted
		run.Error = ""
	} else {
		// 保留 partial，失败的 revert_failed 条目下次仍可重试。
		run.RevertedAt = nil
		run.Status = StatusPartial
		run.Error = "some changes could not be reverted"
	}
	if err := s.saveRun(run, nil); err != nil {
		return run, err
	}
	return run, nil
}

// RecoverInterrupted 将上次异常中断遗留的 running 账本标记为 interrupted。
func (s *Service) RecoverInterrupted() (int, error) {
	if s.engine == nil {
		return 0, dataengine.ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := []byte(runKeyPrefix)
	var after []byte
	recovered := 0
	for {
		var page dataengine.Page
		if err := s.engine.View(func(v *dataengine.View) error {
			var err error
			page, err = v.Scan(prefix, after, 200)
			return err
		}); err != nil {
			return recovered, err
		}
		for _, item := range page.Items {
			var run Run
			if err := json.Unmarshal(item.Value, &run); err != nil {
				continue
			}
			if run.Status != StatusRunning {
				continue
			}
			now := s.now().UTC()
			run.Status = StatusInterrupted
			run.UpdatedAt = now
			run.FinishedAt = &now
			run.Error = "interrupted: previous process exited while running"
			for i := range run.Changes {
				switch run.Changes[i].Status {
				case ChangePending:
					run.Changes[i].Status = ChangeInterrupted
					run.Changes[i].Error = "interrupted before confirmation"
				case ChangeWriting:
					run.Changes[i].Status = ChangeInterrupted
					run.Changes[i].Error = "interrupted while writing; reconcile current tags before revert"
				}
			}
			encoded, err := json.Marshal(&run)
			if err != nil {
				return recovered, err
			}
			ok, err := s.engine.CompareAndSwap(
				[]dataengine.Condition{{Key: item.Key, Value: item.Value}},
				[]dataengine.Mutation{{Key: item.Key, Value: encoded}},
			)
			if err != nil {
				return recovered, err
			}
			if !ok {
				// 并发写入已改变账本，下一次启动或调用会重新判断。
				continue
			}
			recovered++
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	return recovered, nil
}

// Runs 返回全部账本，按创建时间从新到旧排序。
func (s *Service) Runs() ([]Run, error) {
	if s.engine == nil {
		return nil, dataengine.ErrClosed
	}
	prefix := []byte(runKeyPrefix)
	var after []byte
	runs := make([]Run, 0)
	for {
		var page dataengine.Page
		if err := s.engine.View(func(v *dataengine.View) error {
			var err error
			page, err = v.Scan(prefix, after, 200)
			return err
		}); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			var run Run
			if err := json.Unmarshal(item.Value, &run); err != nil {
				continue
			}
			runs = append(runs, run)
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	sort.SliceStable(runs, func(i, j int) bool {
		if !runs[i].CreatedAt.Equal(runs[j].CreatedAt) {
			return runs[i].CreatedAt.After(runs[j].CreatedAt)
		}
		return runs[i].RunID > runs[j].RunID
	})
	return runs, nil
}

// GetRun 按 run_id 读取单个账本。
func (s *Service) GetRun(runID string) (*Run, error) {
	if !validRunID(strings.TrimSpace(runID)) {
		return nil, fmt.Errorf("%w: invalid run_id", ErrInvalidRequest)
	}
	return s.loadRun(strings.TrimSpace(runID))
}

func (s *Service) loadRun(runID string) (*Run, error) {
	if s.engine == nil {
		return nil, dataengine.ErrClosed
	}
	var raw []byte
	var found bool
	if err := s.engine.View(func(v *dataengine.View) error {
		var err error
		raw, found, err = v.Get(runKey(runID))
		return err
	}); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrRunNotFound
	}
	var run Run
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, err
	}
	if run.Changes == nil {
		run.Changes = []Change{}
	}
	return &run, nil
}

func (s *Service) saveRun(run *Run, _ *dataengine.Condition) error {
	if s.engine == nil {
		return dataengine.ErrClosed
	}
	encoded, err := json.Marshal(run)
	if err != nil {
		return err
	}
	key := runKey(run.RunID)
	var current []byte
	var present bool
	if err := s.engine.View(func(v *dataengine.View) error {
		var err error
		current, present, err = v.Get(key)
		return err
	}); err != nil {
		return err
	}
	conditions := []dataengine.Condition{{Key: key, Absent: !present}}
	if present {
		conditions[0].Value = current
	}
	ok, err := s.engine.CompareAndSwap(conditions, []dataengine.Mutation{{Key: key, Value: encoded}})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("tag writeback ledger changed concurrently")
	}
	return nil
}
