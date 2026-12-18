package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/pathutil"
)

type pathBoundary struct {
	system   []string
	reserved []string
}

func libraryPathBoundary(reservedPaths []string) (pathBoundary, error) {
	var boundary pathBoundary
	for _, path := range []string{"/proc", "/sys", "/dev", "/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/boot", "/run", "/app"} {
		real, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return boundary, err
		}
		boundary.system = append(boundary.system, real)
	}
	for _, path := range reservedPaths {
		if path == "" {
			continue
		}
		real, err := pathutil.ResolveForCreate(path)
		if err != nil {
			return boundary, err
		}
		boundary.reserved = append(boundary.reserved, real)
	}
	return boundary, nil
}

func (b pathBoundary) validate(input string) (string, error) {
	if !filepath.IsAbs(input) {
		return "", errors.New("expected absolute directory path")
	}
	clean := filepath.Clean(input)
	if !registeredRootAvailable(clean) || !b.permits(clean) {
		return "", errors.New("invalid library path")
	}
	return clean, nil
}

func (b pathBoundary) permits(path string) bool {
	if path == "/" {
		return false
	}
	for _, system := range b.system {
		if withinDirectory(system, path) {
			return false
		}
	}
	for _, reserved := range b.reserved {
		if withinDirectory(reserved, path) || withinDirectory(path, reserved) {
			return false
		}
	}
	return true
}

func withinDirectory(parent, path string) bool {
	if parent == path {
		return true
	}
	rel, err := filepath.Rel(parent, path)
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func registeredRootAvailable(root string) bool {
	absolute, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return false
	}
	info, err := os.Lstat(absolute)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	real, err := filepath.EvalSymlinks(absolute)
	return err == nil && filepath.Clean(real) == absolute
}

func relativePathWithinRoot(rootPath, current string) (string, error) {
	relative, err := filepath.Rel(rootPath, current)
	if err != nil || !filepath.IsLocal(relative) {
		return "", errors.New("打不开这个文件夹")
	}
	return filepath.ToSlash(relative), nil
}

// ValidatePath 规范化待登记的绝对路径，拒绝符号链接、系统目录和与程序自用目录重叠的路径。
func ValidatePath(input string, reservedPaths []string) (string, error) {
	boundary, err := libraryPathBoundary(reservedPaths)
	if err != nil {
		return "", err
	}
	return boundary.validate(input)
}
