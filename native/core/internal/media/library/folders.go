package library

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// FolderItem 是可浏览的目录；Selectable 表示是否可登记，Registered 由传输层补齐。
type FolderItem struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Registered bool   `json:"registered"`
	Selectable bool   `json:"selectable"`
}

// FolderListing 表示当前目录及其直接子目录。
type FolderListing struct {
	Path       string       `json:"path"`
	Parent     *string      `json:"parent"`
	CanGoUp    bool         `json:"can_go_up"`
	Registered bool         `json:"registered"`
	Selectable bool         `json:"selectable"`
	Truncated  bool         `json:"truncated"`
	Items      []FolderItem `json:"items"`
}

// FolderPermissionError 记录读取目录失败时进程的有效 UID 和 GID。
type FolderPermissionError struct {
	UID        int
	GID        int
	Deployment string
	cause      error
}

func (e *FolderPermissionError) Error() string { return "没有读取此文件夹的权限。" }
func (e *FolderPermissionError) Unwrap() error { return e.cause }

func browseRootsFile() string {
	return os.Getenv("MUSICOPS_BROWSE_ROOTS_FILE")
}

// ListFolders 从文件系统根开始浏览；首层使用配置的目录列表或挂载点。
func ListFolders(input string, reservedPaths []string, limit int) (FolderListing, error) {
	if input == "" {
		input = "/"
	}
	boundary, err := libraryPathBoundary(reservedPaths)
	if err != nil {
		return FolderListing{}, err
	}
	var mounted map[string]bool
	if input == "/" {
		if file := browseRootsFile(); file != "" {
			return listBrowseRoots(file, limit, boundary)
		}
		data, err := os.ReadFile("/proc/self/mountinfo")
		if err == nil {
			mounted = mountedTopDirectories(string(data))
		}
	}
	if !filepath.IsAbs(input) || input != filepath.Clean(input) {
		return FolderListing{}, errors.New("打不开这个文件夹")
	}
	if input != "/" {
		if _, err := boundary.validate(input); err != nil {
			return FolderListing{}, err
		}
	}
	return listFoldersAt(input, limit, boundary, mounted)
}

func listBrowseRoots(file string, limit int, boundary pathBoundary) (FolderListing, error) {
	listing := FolderListing{Path: "/", Items: []FolderItem{}}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return listing, nil
	}
	if err != nil {
		return FolderListing{}, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || !utf8.ValidString(line) {
			continue
		}
		path, err := boundary.validate(line)
		if err != nil || path != line {
			continue
		}
		if len(listing.Items) >= limit {
			listing.Truncated = true
			break
		}
		listing.Items = append(listing.Items, FolderItem{Name: path, Path: path, Selectable: true})
	}
	return listing, nil
}

// ListFoldersWithin 只浏览登记根本身及其子目录，不允许向根外导航或选择根本身。
func ListFoldersWithin(input, rootPath string, reservedPaths []string, limit int) (FolderListing, error) {
	boundary, err := libraryPathBoundary(reservedPaths)
	if err != nil {
		return FolderListing{}, err
	}
	root, err := boundary.validate(rootPath)
	if err != nil {
		return FolderListing{}, err
	}
	if input == "" {
		input = root
	}
	if !filepath.IsAbs(input) || input != filepath.Clean(input) {
		return FolderListing{}, errors.New("打不开这个文件夹")
	}
	current, err := boundary.validate(input)
	if err != nil {
		return FolderListing{}, err
	}
	if _, err := relativePathWithinRoot(root, current); err != nil {
		return FolderListing{}, err
	}
	listing, err := listFoldersAt(current, limit, boundary, nil)
	if err != nil {
		return FolderListing{}, err
	}
	if current == root {
		listing.Parent = nil
		listing.CanGoUp = false
		listing.Selectable = false
	}
	return listing, nil
}

func listFoldersAt(current string, limit int, boundary pathBoundary, mounted map[string]bool) (FolderListing, error) {
	listing := FolderListing{Path: current, Selectable: current != "/", Items: []FolderItem{}}
	if current != "/" {
		parent := filepath.Dir(current)
		listing.Parent = &parent
		listing.CanGoUp = true
	}
	entries, err := os.ReadDir(current)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			permission := &FolderPermissionError{UID: os.Geteuid(), GID: os.Getegid(), cause: err}
			if browseRootsFile() != "" {
				permission.Deployment = "fnos"
			}
			return FolderListing{}, permission
		}
		return FolderListing{}, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsDir() || strings.HasPrefix(name, ".") || !utf8.ValidString(name) {
			continue
		}
		path := filepath.Join(current, name)
		if !boundary.permits(path) || (mounted != nil && !mounted[name]) {
			continue
		}
		if len(listing.Items) >= limit {
			listing.Truncated = true
			break
		}
		listing.Items = append(listing.Items, FolderItem{
			Name: name, Path: path, Selectable: true,
		})
	}
	return listing, nil
}

// mountinfo 的分隔符是 ASCII 空格；内核用八进制转义挂载点名称中的空白与反斜杠。
func mountedTopDirectories(data string) map[string]bool {
	mounted := make(map[string]bool)
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(data, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fsType, _, _ := strings.Cut(right, " ")
		switch fsType {
		case "proc", "sysfs", "tmpfs", "ramfs", "devtmpfs", "devpts", "mqueue", "cgroup", "cgroup2", "overlay",
			"securityfs", "debugfs", "tracefs", "configfs", "pstore", "bpf", "fusectl", "hugetlbfs", "autofs", "nsfs", "binfmt_misc":
			continue
		}
		fields := strings.SplitN(left, " ", 6)
		if len(fields) < 6 || fields[4] == "/" {
			continue
		}
		top, _, _ := strings.Cut(strings.TrimPrefix(fields[4], "/"), "/")
		mounted[unescape.Replace(top)] = true
	}
	return mounted
}
