package pathutil

import (
	"errors"
	"io/fs"
	"path/filepath"
)

// ResolveForCreate 返回 path 的规范绝对路径，允许末尾若干层尚不存在：对最深的已存在祖先解析符号链接，再接上其余部分。
func ResolveForCreate(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var missing []string
	for current := absolute; ; {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return resolved, nil
		}
		parent := filepath.Dir(current)
		if !errors.Is(err, fs.ErrNotExist) || parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}
