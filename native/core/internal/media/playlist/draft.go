// Package playlist 提供歌单草稿整理（保序去重、时长汇总与不可用条目报告），
// 不依赖数据库，也不写曲库。
package playlist

import (
	"strings"
)

// UnavailableError 表示草稿中有路径无法读取或不存在；整份草稿会被拒绝。
type UnavailableError struct {
	Paths []string
}

func (e *UnavailableError) Error() string {
	return "曲目不存在或不可读取：" + strings.Join(e.Paths, "、")
}

// Draft 是整理后的歌单草稿。
type Draft struct {
	ID              string   `json:"draft_id,omitempty"`
	Title           string   `json:"title,omitempty"`
	Note            string   `json:"note,omitempty"`
	Paths           []string `json:"paths"`
	Count           int      `json:"track_count"`
	DurationSeconds float64  `json:"duration_seconds"`
	Duplicates      []string `json:"duplicates"`
}

// Build 按输入顺序保序去重，并用 duration 读取每条路径的秒数。
// duration 返回 (秒数, 是否可用)；任一路径不可用则整次返回 UnavailableError。
func Build(id, title, note string, paths []string, duration func(string) (float64, bool)) (Draft, error) {
	draft := Draft{ID: id, Title: title, Note: note, Paths: []string{}, Duplicates: []string{}}
	seen := make(map[string]bool, len(paths))
	unique := make([]string, 0, len(paths))
	duplicates := make([]string, 0)
	for _, raw := range paths {
		path := strings.TrimSpace(raw)
		if path == "" {
			continue
		}
		if seen[path] {
			duplicates = append(duplicates, path)
			continue
		}
		seen[path] = true
		unique = append(unique, path)
	}
	if len(unique) == 0 {
		return Draft{}, &UnavailableError{Paths: []string{"(空)"}}
	}
	if duration == nil {
		return Draft{}, &UnavailableError{Paths: unique}
	}
	missing := make([]string, 0)
	for _, path := range unique {
		seconds, ok := duration(path)
		if !ok {
			missing = append(missing, path)
			continue
		}
		draft.Paths = append(draft.Paths, path)
		draft.DurationSeconds += seconds
	}
	if len(missing) > 0 {
		return Draft{}, &UnavailableError{Paths: missing}
	}
	draft.Duplicates = duplicates
	draft.Count = len(draft.Paths)
	return draft, nil
}
