package app

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// isGarbageTagValue 判断音频元数据字段是否为无效占位符或编码乱码（如空串、[Unknown Artist]、???、纯点号等）。
// 对合法艺术作品名保持精确放行：
// - 单个 '?' / '？' 放行（例如张韶涵/陈奕迅《？》、XXXTENTACION《?》）；
// - TITLE 字段放行纯省略号（例如朴树《...》、吴雨霏《……》），非 TITLE 字段拦截纯点号/横线占位；
// - 含 "20??" 的已知真实歌名放行。
func isGarbageTagValue(field, value string) bool {
	s := strings.TrimSpace(value)
	if s == "" {
		return true
	}
	lower := strings.ToLower(s)
	switch lower {
	case "unknown", "unknown artist", "unknown album", "unknown title",
		"[unknown]", "[unknown artist]", "[unknown album]",
		"untitled", "none", "null", "n/a":
		return true
	}
	if strings.Contains(s, "• ???") || strings.Contains(s, "· ???") {
		return true
	}
	if (strings.Contains(s, "??") || strings.Contains(s, "？？")) && !strings.Contains(s, "20??") {
		return true
	}
	qCount := 0
	allQOrSpace := true
	for _, r := range s {
		if r == '?' || r == '？' {
			qCount++
		} else if !unicode.IsSpace(r) {
			allQOrSpace = false
			break
		}
	}
	if allQOrSpace && (qCount >= 2 || (qCount >= 1 && (strings.EqualFold(field, "ARTIST") || strings.EqualFold(field, "ALBUMARTIST")))) {
		return true
	}
	if !strings.EqualFold(field, "TITLE") {
		allPunctOrSpace := true
		for _, r := range s {
			if unicode.IsSpace(r) || r == '.' || r == '。' || r == '…' || r == '·' || r == '•' || r == '-' || r == '_' {
				continue
			}
			allPunctOrSpace = false
			break
		}
		if allPunctOrSpace {
			return true
		}
	}
	return false
}

// allTagValuesGarbage 判断某标签字段的现有值列表是否全部为空或垃圾占位符。
func allTagValuesGarbage(field string, values []string) bool {
	if len(values) == 0 {
		return true
	}
	for _, v := range values {
		if !isGarbageTagValue(field, v) {
			return false
		}
	}
	return true
}

// cleanTagOrFallback 若当前标签为有效值则保留，否则回退到非垃圾的备用值。
func cleanTagOrFallback(field, primary, fallback string) string {
	if !isGarbageTagValue(field, primary) {
		return strings.TrimSpace(primary)
	}
	if !isGarbageTagValue(field, fallback) {
		return strings.TrimSpace(fallback)
	}
	return ""
}

// shouldSkipLibraryDir 在遍历音乐库时跳过已声明 .ndignore/.plexignore 的目录，
// 以及常见的 NAS 回收站与 Roon 备份目录，避免把非曲库备份碎片扫入刮削/去重/升级队列。
func shouldSkipLibraryDir(root, dirPath, name string) bool {
	if samePath(root, dirPath) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "roonbackup", "roonbackups", "@eadir", "#recycle", "$recycle.bin", ".trash", ".trashes":
		return true
	}
	if _, err := os.Stat(filepath.Join(dirPath, ".ndignore")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(dirPath, ".plexignore")); err == nil {
		return true
	}
	return false
}
