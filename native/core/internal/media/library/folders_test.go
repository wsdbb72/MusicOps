package library

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestListFoldersFiltersAndSorts(t *testing.T) {
	if runtime.GOOS == "darwin" {
		// macOS 默认文件系统不区分大小写（APFS 不区分大小写卷），这些用例依赖区分大小写的文件名语义。
		t.Skip("macOS 文件系统大小写不敏感，跳过依赖 Linux 文件系统语义的用例")
	}
	root := realTestPath(t, t.TempDir())
	names := []string{"Jazz", "Disc 2", "Disc 10", "classical", ".hidden"}
	if runtime.GOOS != "windows" {
		// Windows 不允许创建无效 UTF-8 文件名（会被替换成有效字符并出现在列表里）。
		names = append(names, string([]byte{0xff}))
	}
	for _, name := range names {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "album.flac"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "Jazz"), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "Jazz", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	listing, err := ListFolders(root, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(root)
	want := FolderListing{
		Path: root, Parent: &parent, CanGoUp: true, Selectable: true,
		Items: []FolderItem{
			{Name: "Disc 10", Path: filepath.Join(root, "Disc 10"), Selectable: true},
			{Name: "Disc 2", Path: filepath.Join(root, "Disc 2"), Selectable: true},
			{Name: "Jazz", Path: filepath.Join(root, "Jazz"), Selectable: true},
			{Name: "classical", Path: filepath.Join(root, "classical"), Selectable: true},
		},
	}
	if !reflect.DeepEqual(listing, want) {
		t.Fatalf("目录列表 = %#v，预期 %#v", listing, want)
	}

	child := filepath.Join(root, "classical")
	listing, err = ListFolders(child, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	want = FolderListing{Path: child, Parent: &root, CanGoUp: true, Selectable: true, Items: []FolderItem{}}
	if !reflect.DeepEqual(listing, want) {
		t.Fatalf("空子目录列表 = %#v，预期 %#v", listing, want)
	}
}

func TestListFoldersTruncatesAfterFiltering(t *testing.T) {
	if runtime.GOOS == "darwin" {
		// macOS 默认文件系统不区分大小写（APFS 不区分大小写卷），这些用例依赖区分大小写的文件名语义。
		t.Skip("macOS 文件系统大小写不敏感，跳过依赖 Linux 文件系统语义的用例")
	}
	root := realTestPath(t, t.TempDir())
	names := []string{"c", "a", "b", ".hidden"}
	if runtime.GOOS != "windows" {
		names = append(names, string([]byte{0xff}))
	}
	for _, name := range names {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "0-file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "0-link")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		limit     int
		names     []string
		truncated bool
	}{
		{name: "超过上限", limit: 2, names: []string{"a", "b"}, truncated: true},
		{name: "恰好上限", limit: 3, names: []string{"a", "b", "c"}},
		{name: "少于上限", limit: 4, names: []string{"a", "b", "c"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			listing, err := ListFolders(root, nil, test.limit)
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Dir(root)
			want := FolderListing{Path: root, Parent: &parent, CanGoUp: true, Selectable: true, Truncated: test.truncated, Items: []FolderItem{}}
			for _, name := range test.names {
				want.Items = append(want.Items, FolderItem{Name: name, Path: filepath.Join(root, name), Selectable: true})
			}
			if !reflect.DeepEqual(listing, want) {
				t.Fatalf("截断目录列表 = %#v，预期 %#v", listing, want)
			}
		})
	}
}

func TestListFoldersRejectsInvalidPaths(t *testing.T) {
	base := realTestPath(t, t.TempDir())
	root := filepath.Join(base, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(child, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		path string
	}{
		{name: "允许范围之外", path: "/etc"},
		{name: "程序自用目录", path: other},
		{name: "相对路径", path: "child"},
		{name: "上级片段", path: root + "/../x"},
		{name: "当前片段", path: root + "/./child"},
		{name: "重复分隔符", path: root + "//child"},
		{name: "尾部分隔符", path: root + "/"},
		{name: "不存在", path: filepath.Join(root, "missing")},
		{name: "普通文件", path: file},
		{name: "目录符号链接", path: link},
		{name: "祖先符号链接", path: filepath.Join(link, "nested")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if listing, err := ListFolders(test.path, []string{other}, 2); err == nil {
				t.Fatalf("非法路径应返回错误，实际列表 %#v", listing)
			}
		})
	}
}

func TestListFoldersStartsAtFilesystemRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 盘符根目录/mountinfo 语义不同，Linux 挂载点列表由 Linux CI 覆盖")
	}
	t.Setenv("MUSICOPS_BROWSE_ROOTS_FILE", "")
	listing, err := ListFolders("", nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if listing.Path != "/" || listing.Selectable || listing.Parent != nil || listing.CanGoUp {
		t.Fatalf("根目录列表 = %#v", listing)
	}
	for _, item := range listing.Items {
		if filepath.Dir(item.Path) != "/" || !item.Selectable {
			t.Fatalf("根目录条目 = %#v", item)
		}
	}
}

func TestListFoldersUsesBrowseRootsFile(t *testing.T) {
	base := realTestPath(t, t.TempDir())
	first := filepath.Join(base, "Music Share")
	second := filepath.Join(base, "Authorized")
	third := filepath.Join(base, "Another Folder")
	for _, path := range []string{first, second, third} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	listFile := filepath.Join(base, "browse_roots")
	t.Setenv("MUSICOPS_BROWSE_ROOTS_FILE", listFile)
	wantListing := func(truncated bool, paths ...string) FolderListing {
		items := make([]FolderItem, 0, len(paths))
		for _, path := range paths {
			items = append(items, FolderItem{Name: path, Path: path, Selectable: true})
		}
		return FolderListing{Path: "/", Truncated: truncated, Items: items}
	}
	assertListing := func(limit int, want FolderListing) {
		t.Helper()
		got, err := ListFolders("/", nil, limit)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("列表 = %#v，错误 = %v，预期 %#v", got, err, want)
		}
	}
	writeList := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(listFile, []byte(strings.Join(lines, "\n")), 0600); err != nil {
			t.Fatal(err)
		}
	}

	assertListing(10, wantListing(false))
	writeList("", first, "relative", filepath.Join(base, "missing"), second+"/", second, "")
	assertListing(2, wantListing(false, first, second))
	assertListing(1, wantListing(true, first))
	writeList(third)
	assertListing(10, wantListing(false, third))
	writeList("")
	assertListing(10, wantListing(false))
}

func TestListFoldersWithoutBrowseRootsFileUsesMountInfo(t *testing.T) {
	t.Setenv("MUSICOPS_BROWSE_ROOTS_FILE", "")
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Skipf("无法读取 Linux mountinfo：%v", err)
	}
	boundary, err := libraryPathBoundary(nil)
	if err != nil {
		t.Fatal(err)
	}
	want, err := listFoldersAt("/", 10, boundary, mountedTopDirectories(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ListFolders("/", nil, 10)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("未设置浏览根时列表 = %#v，错误 = %v，预期 mountinfo 列表 %#v", got, err, want)
	}
}

func TestMountedTopDirectoriesUsesRealMounts(t *testing.T) {
	const mountInfo = `20 1 8:1 / / rw - ext4 /dev/sda1 rw
21 20 0:20 / /proc rw - proc proc rw
22 20 0:21 / /scratch/volatile rw - tmpfs tmpfs rw
23 20 0:22 / /layers rw - overlay overlay rw
24 20 8:2 / /mnt/recordings rw - ext4 /dev/sda2 rw
25 20 8:3 / /mnt/backup rw - ext4 /dev/sda3 rw
26 20 0:23 / /Music\040Share/box rw shared:1 - nfs server:/box rw
27 20 8:4 / /tab\011name rw - ext4 /dev/sda4 rw
28 20 8:5 / /line\012name rw - ext4 /dev/sda5 rw
29 20 8:6 / /slash\134040 rw - ext4 /dev/sda6 rw
not a mount record
`
	want := map[string]bool{"mnt": true, "Music Share": true, "tab\tname": true, "line\nname": true, `slash\040`: true}
	if got := mountedTopDirectories(mountInfo); !reflect.DeepEqual(got, want) {
		t.Fatalf("mounted directories = %#v, want %#v", got, want)
	}
}

func TestListFoldersAtFilesystemRootFiltersMounts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux /proc/self/mountinfo 挂载点过滤仅适用于 Linux 根目录")
	}
	tempPath := realTestPath(t, t.TempDir())
	top, _, _ := strings.Cut(strings.TrimPrefix(tempPath, "/"), "/")
	boundary, err := libraryPathBoundary(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := listFoldersAt("/", 10, boundary, map[string]bool{top: true, "proc": true, "etc": true})
	if err != nil {
		t.Fatal(err)
	}
	want := FolderListing{Path: "/", Items: []FolderItem{{Name: top, Path: "/" + top, Selectable: true}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("root listing = %#v, want %#v", got, want)
	}
}

func TestListFoldersHidesReservedDirectories(t *testing.T) {
	base := realTestPath(t, t.TempDir())
	data := filepath.Join(base, "data")
	backup := filepath.Join(base, "archive", "backup")
	music := filepath.Join(base, "data-music")
	for _, path := range []string{data, backup, music} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reserved := []string{data, backup}
	boundary, err := libraryPathBoundary(reserved)
	if err != nil {
		t.Fatal(err)
	}
	got, err := listFoldersAt(base, 10, boundary, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []FolderItem{{Name: "data-music", Path: music, Selectable: true}}
	if !reflect.DeepEqual(got.Items, want) {
		t.Errorf("listing items = %#v, want %#v", got.Items, want)
	}
	if _, err := ListFolders(base, reserved, 10); err == nil {
		t.Error("ListFolders accepted an ancestor of reserved directories")
	}
	if got, err := ListFolders(music, reserved, 10); err != nil || !got.Selectable {
		t.Errorf("ListFolders(%q) = %#v, %v, want a selectable sibling", music, got, err)
	}
}

func TestListFoldersWithinKeepsRegisteredRootBoundary(t *testing.T) {
	base := realTestPath(t, t.TempDir())
	root := filepath.Join(base, "library")
	child := filepath.Join(root, "album")
	outside := filepath.Join(base, "library-other")
	for _, path := range []string{child, outside} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	listing, err := ListFoldersWithin("", root, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := FolderListing{Path: root, Items: []FolderItem{{Name: "album", Path: child, Selectable: true}}}
	if !reflect.DeepEqual(listing, want) {
		t.Errorf("registered root listing = %#v, want %#v", listing, want)
	}
	listing, err = ListFoldersWithin(child, root, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	want = FolderListing{Path: child, Parent: &root, CanGoUp: true, Selectable: true, Items: []FolderItem{}}
	if !reflect.DeepEqual(listing, want) {
		t.Errorf("child listing = %#v, want %#v", listing, want)
	}
	if _, err := ListFoldersWithin(outside, root, nil, 10); err == nil {
		t.Error("ListFoldersWithin accepted a sibling with the same path prefix")
	}
}

func realTestPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestListFoldersPermissionError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不通过 POSIX 权限位拒绝目录读取")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 可以绕过目录权限位，无法用 chmod 000 触发读取权限错误")
	}
	root := realTestPath(t, t.TempDir())
	child := filepath.Join(root, "unreadable")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(child, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(child, 0o755); err != nil {
			t.Errorf("恢复合成目录权限：%v", err)
		}
	})

	uid, gid := os.Geteuid(), os.Getegid()
	for _, test := range []struct {
		name string
		list func() (FolderListing, error)
	}{
		{name: "普通模式", list: func() (FolderListing, error) {
			return ListFolders(child, nil, 2000)
		}},
		{name: "目录内模式", list: func() (FolderListing, error) {
			return ListFoldersWithin(child, root, nil, 2000)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, deployment := range []struct{ file, want string }{
				{file: "", want: ""},
				{file: filepath.Join(root, "browse_roots"), want: "fnos"},
			} {
				t.Setenv("MUSICOPS_BROWSE_ROOTS_FILE", deployment.file)
				_, err := test.list()
				var permissionError *FolderPermissionError
				if !errors.As(err, &permissionError) {
					t.Fatalf("错误 = %T (%v)，预期 *FolderPermissionError", err, err)
				}
				if permissionError.UID != uid || permissionError.GID != gid {
					t.Errorf("UID/GID = %d/%d，预期 %d/%d", permissionError.UID, permissionError.GID, uid, gid)
				}
				if permissionError.Deployment != deployment.want {
					t.Errorf("部署方式 = %q，预期 %q", permissionError.Deployment, deployment.want)
				}
				if !errors.Is(err, fs.ErrPermission) {
					t.Errorf("错误链应包含 fs.ErrPermission，实际为 %v", err)
				}
			}
		})
	}
}

func TestListFoldersMissingPathError(t *testing.T) {
	root := realTestPath(t, t.TempDir())
	missing := filepath.Join(root, "missing")
	for _, test := range []struct {
		name string
		list func() (FolderListing, error)
	}{
		{name: "普通模式", list: func() (FolderListing, error) {
			return ListFolders(missing, nil, 2000)
		}},
		{name: "目录内模式", list: func() (FolderListing, error) {
			return ListFoldersWithin(missing, root, nil, 2000)
		}},
		{name: "读取目录时发现路径不存在", list: func() (FolderListing, error) {
			return listFoldersAt(missing, 2000, pathBoundary{}, nil)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.list()
			if err == nil {
				t.Fatal("不存在的路径应返回错误")
			}
			var permissionError *FolderPermissionError
			if errors.As(err, &permissionError) {
				t.Errorf("不存在的路径返回了权限错误：%v", err)
			}
		})
	}
}
