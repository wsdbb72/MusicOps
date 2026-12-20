// Package tagwriteback 提供可恢复的受控标签批量写回账本与执行逻辑。
// 账本保存在 dataengine 中，文件读写与路径安全由注入的后端调用现有标签工具完成。
package tagwriteback

import (
	"errors"
	"time"
)

const (
	StatusRunning     = "running"
	StatusApplied     = "applied"
	StatusPartial     = "partial"
	StatusReverted    = "reverted"
	StatusFailed      = "failed"
	StatusInterrupted = "interrupted"
)

const (
	ChangePending      = "pending"
	ChangeReady        = "ready"
	ChangeNeedsReview  = "needs_review"
	ChangeWriting      = "writing"
	ChangeApplied      = "applied"
	ChangeSkipped      = "skipped"
	ChangeFailed       = "failed"
	ChangeReverted     = "reverted"
	ChangeRevertFailed = "revert_failed"
	ChangeInterrupted  = "interrupted"
)

var (
	ErrInvalidRequest     = errors.New("invalid tag writeback request")
	ErrBackendUnavailable = errors.New("tag writeback backend unavailable")
	ErrRunNotFound        = errors.New("tag writeback run not found")
	ErrRunNotRevertable   = errors.New("tag writeback run cannot be reverted")
)

// Backend 封装库内路径解析、FLAC 标签读写和扫描缓存失效。
type Backend interface {
	ResolvePath(raw string) (string, error)
	ReadTags(path string) (map[string][]string, error)
	WriteTags(path string, updates map[string][]string) error
	RestoreTags(path string, before map[string][]string) error
	InvalidateScanCache(paths ...string)
}

// ChangeInput 是一次受控写回请求中的单文件目标。
type ChangeInput struct {
	Path     string              `json:"path"`
	Tags     map[string][]string `json:"tags"`
	Quote    string              `json:"quote,omitempty"`
	Source   string              `json:"source,omitempty"`
	Encoding string              `json:"encoding,omitempty"`
}

// Change 是账本中的一条文件变更记录。
type Change struct {
	Path        string              `json:"path"`
	Before      map[string][]string `json:"before"`
	After       map[string][]string `json:"after"`
	Status      string              `json:"status"`
	Error       string              `json:"error,omitempty"`
	Reason      string              `json:"reason,omitempty"`
	Verified    bool                `json:"verified"`
	NeedsReview bool                `json:"needs_review"`
	Quote       string              `json:"quote,omitempty"`
	Source      string              `json:"source,omitempty"`
	Encoding    string              `json:"encoding,omitempty"`
}

// Run 是一次批量写回账本。
type Run struct {
	RunID           string     `json:"run_id"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at,omitempty"`
	FinishedAt      *time.Time `json:"finished_at,omitempty"`
	RevertedAt      *time.Time `json:"reverted_at,omitempty"`
	Status          string     `json:"status"`
	AllowUnverified bool       `json:"allow_unverified,omitempty"`
	Error           string     `json:"error,omitempty"`
	Changes         []Change   `json:"changes"`
}

// PreviewResult 是 dry-run 预览结果，区分可直接写回与需人工复核的条目。
type PreviewResult struct {
	Changes     []Change `json:"changes"`
	Ready       int      `json:"ready"`
	NeedsReview int      `json:"needs_review"`
	Unchanged   int      `json:"unchanged,omitempty"`
}

// Summary 汇总一次执行或撤销的条目状态。
type Summary struct {
	Total        int `json:"total"`
	Applied      int `json:"applied"`
	Skipped      int `json:"skipped"`
	Failed       int `json:"failed"`
	Reverted     int `json:"reverted"`
	RevertFailed int `json:"revert_failed,omitempty"`
	NeedsReview  int `json:"needs_review"`
}

// Summarize 计算账本的状态汇总。
func (r Run) Summarize() Summary {
	summary := Summary{Total: len(r.Changes)}
	for _, change := range r.Changes {
		if change.NeedsReview {
			summary.NeedsReview++
		}
		switch change.Status {
		case ChangeApplied:
			summary.Applied++
		case ChangeSkipped:
			summary.Skipped++
		case ChangeFailed:
			summary.Failed++
		case ChangeReverted:
			summary.Reverted++
		case ChangeRevertFailed:
			summary.RevertFailed++
		}
	}
	return summary
}
