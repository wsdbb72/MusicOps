package applemusicwrapper

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// WrapperV2AssetsDir returns the directory holding the pinned wrapper-v2
// binaries, profiles and public Android system files bundled by MusicOps.
func WrapperV2AssetsDir() string {
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_V2_DIR")); raw != "" {
		return raw
	}
	return "/opt/musicops/wrapper-v2"
}

// WrapperV2RootFSDir derives the controlled rootfs path next to the uploaded
// APK unless an explicit override is configured.
func WrapperV2RootFSDir(apkPath string) string {
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_ROOTFS")); raw != "" {
		return raw
	}
	return filepath.Join(filepath.Dir(strings.TrimSpace(apkPath)), "rootfs")
}

// WrapperV2Profile mirrors profiles/apple-music-1109-x86_64.json from the
// pinned glomatico/wrapper-v2 1.0.1 source. Only the allowlisted paths and
// hashes are consumed; no proprietary file is ever sourced from the repo.
type WrapperV2Profile struct {
	Architecture        string            `json:"architecture"`
	Profile             string            `json:"profile"`
	ContextProfile      string            `json:"context_profile"`
	ContextSupported    bool              `json:"context_supported"`
	ELFMachine          uint16            `json:"elf_machine"`
	APKSplit            string            `json:"apk_split"`
	BaseManifestSHA256  string            `json:"base_manifest_sha256"`
	SplitManifestSHA256 string            `json:"split_manifest_sha256"`
	AppleLibraries      map[string]string `json:"apple_libraries"`
	AndroidSystem       map[string]string `json:"android_system"`
}

func loadWrapperV2Profile(assetsDir string) (WrapperV2Profile, error) {
	arch := "x86_64"
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_V2_ARCH")); raw != "" {
		arch = raw
	}
	path := filepath.Join(assetsDir, "profiles", "apple-music-1109-"+arch+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return WrapperV2Profile{}, errors.New("wrapper-v2 profile 缺失")
	}
	var profile WrapperV2Profile
	if err := json.Unmarshal(raw, &profile); err != nil || profile.Architecture == "" || len(profile.AppleLibraries) == 0 {
		return WrapperV2Profile{}, errors.New("wrapper-v2 profile 无效")
	}
	return profile, nil
}

// WrapperV2RuntimeReady reports whether the packaged wrapper-v2 binaries and
// profile are present. It does not imply the user-supplied APK is ready.
func WrapperV2RuntimeReady(assetsDir string) bool {
	for _, name := range []string{"wrapperd", "worker-launch", "apple-music-worker"} {
		info, err := os.Stat(filepath.Join(assetsDir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	_, err := loadWrapperV2Profile(assetsDir)
	return err == nil
}

// WrapperV2Ready reports that both the real runtime and a user-supplied APK
// (with its staged rootfs) are available.
func WrapperV2Ready(apkPath, rootfs, assetsDir string) bool {
	if !WrapperV2RuntimeReady(assetsDir) || !regularNonEmpty(apkPath) {
		return false
	}
	profile, err := loadWrapperV2Profile(assetsDir)
	if err != nil {
		return false
	}
	return rootfsMatches(rootfs, profile, apkPath)
}

func regularNonEmpty(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func rootfsMatches(rootfs string, profile WrapperV2Profile, apkPath string) bool {
	if !regularNonEmpty(apkPath) {
		return false
	}
	marker, err := os.ReadFile(filepath.Join(rootfs, ".apk-sha256"))
	if err != nil {
		return false
	}
	digest, err := sha256File(apkPath)
	if err != nil || strings.TrimSpace(string(marker)) != digest {
		return false
	}
	metaRaw, err := os.ReadFile(filepath.Join(rootfs, "worker-profile.json"))
	if err != nil {
		return false
	}
	var meta struct {
		Architecture     string `json:"architecture"`
		Profile          string `json:"profile"`
		ContextProfile   string `json:"context_profile"`
		ContextSupported bool   `json:"context_supported"`
	}
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return false
	}
	if meta.Architecture != profile.Architecture || meta.Profile != profile.Profile ||
		meta.ContextProfile != profile.ContextProfile || meta.ContextSupported != profile.ContextSupported {
		return false
	}
	for _, rel := range []string{
		"system/bin/apple-music-worker",
		"system/lib64/libc++_shared.so",
		"worker-profile.json",
		"data/data/com.apple.android.music/files",
	} {
		if _, err := os.Stat(filepath.Join(rootfs, filepath.FromSlash(rel))); err != nil {
			return false
		}
	}
	return true
}

// StageWrapperV2RootFS verifies the uploaded Apple Music package against the
// pinned wrapper-v2 profile and stages a private rootfs without placing the
// APK or extracted Apple libraries in Git or the image. Existing session and
// device-identity state under rootfs/data is preserved across APK updates.
func StageWrapperV2RootFS(apkPath, rootfs, assetsDir string) error {
	if !WrapperV2RuntimeReady(assetsDir) {
		return errors.New("wrapper-v2 运行时未打包完整")
	}
	if !regularNonEmpty(apkPath) {
		return errors.New("缺少 Apple Music APK")
	}
	profile, err := loadWrapperV2Profile(assetsDir)
	if err != nil {
		return err
	}
	apkDigest, err := sha256File(apkPath)
	if err != nil {
		return errors.New("APK 读取失败")
	}
	if rootfsMatches(rootfs, profile, apkPath) {
		// Repair resolution configuration for already-staged rootfs trees
		// without touching session data or the APK marker.
		return copyResolutionFiles("/etc", filepath.Join(rootfs, "etc"))
	}

	libraries, err := extractVerifiedLibraries(apkPath, profile)
	if err != nil {
		return err
	}
	if err := verifyELF(libraries["libc++_shared.so"], profile.ELFMachine); err != nil {
		return err
	}

	workerPath := filepath.Join(assetsDir, "apple-music-worker")
	workerInfo, err := os.Stat(workerPath)
	if err != nil || !workerInfo.Mode().IsRegular() {
		return errors.New("wrapper-v2 worker 缺失")
	}
	workerHeader, err := readHeader(workerPath)
	if err != nil {
		return errors.New("wrapper-v2 worker 读取失败")
	}
	if err := verifyELF(workerHeader, profile.ELFMachine); err != nil {
		return err
	}

	caBundle, err := loadCABundle(assetsDir)
	if err != nil {
		return err
	}

	parent := filepath.Dir(rootfs)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return errors.New("wrapper 状态目录不可写")
	}
	temp, err := os.MkdirTemp(parent, ".rootfs-stage-*")
	if err != nil {
		return errors.New("wrapper rootfs 暂存目录创建失败")
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(temp)
		}
	}()

	for rel := range profile.AndroidSystem {
		// Keys are validated below against the profile hash map; never trust
		// a path that escapes the rootfs or vendor directory.
		if !safeRelativePath(rel) {
			return errors.New("wrapper-v2 profile 路径无效")
		}
	}
	for name := range profile.AppleLibraries {
		if name == "" || strings.ContainsAny(name, `/\\`) || name == "." || name == ".." {
			return errors.New("wrapper-v2 profile 库名无效")
		}
	}

	for rel, expected := range profile.AndroidSystem {
		src := filepath.Join(assetsDir, "vendor", "android-system", profile.Architecture, filepath.FromSlash(rel))
		if !safeUnder(src, filepath.Join(assetsDir, "vendor")) {
			return errors.New("wrapper-v2 系统文件路径无效")
		}
		info, statErr := os.Lstat(src)
		if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("wrapper-v2 系统文件缺失: %s", rel)
		}
		if digest, hashErr := sha256File(src); hashErr != nil || digest != expected {
			return fmt.Errorf("wrapper-v2 系统文件校验失败: %s", rel)
		}
		dest := filepath.Join(temp, "system", filepath.FromSlash(rel))
		if !safeUnder(dest, filepath.Join(temp, "system")) {
			return errors.New("wrapper-v2 系统文件目标无效")
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(rel, "bin/") || strings.HasPrefix(rel, "lib64/") {
			mode = 0o755
		}
		if err := copyFile(src, dest, mode); err != nil {
			return errors.New("wrapper-v2 系统文件写入失败")
		}
	}

	libDir := filepath.Join(temp, "system", "lib64")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		return errors.New("wrapper rootfs 目录创建失败")
	}
	for name, expected := range profile.AppleLibraries {
		data, ok := libraries[name]
		if !ok || sha256Hex(data) != expected {
			return fmt.Errorf("Apple 原生库校验失败: %s", name)
		}
		if err := verifyELF(data, profile.ELFMachine); err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(libDir, name), data, 0o644); err != nil {
			return errors.New("Apple 原生库写入失败")
		}
	}

	workerDest := filepath.Join(temp, "system", "bin", "apple-music-worker")
	if err := copyFile(workerPath, workerDest, 0o755); err != nil {
		return errors.New("wrapper-v2 worker 写入失败")
	}
	for _, rel := range []string{
		"proc", "dev", "tmp",
		"data/data/com.apple.android.music/files",
		"etc/ssl/certs",
	} {
		if err := os.MkdirAll(filepath.Join(temp, filepath.FromSlash(rel)), 0o755); err != nil {
			return errors.New("wrapper rootfs 目录创建失败")
		}
	}
	if err := os.Chmod(filepath.Join(temp, "tmp"), os.ModeSticky|0o777); err != nil {
		return errors.New("wrapper rootfs tmp 权限设置失败")
	}
	if err := os.Chmod(filepath.Join(temp, "data", "data", "com.apple.android.music", "files"), 0o700); err != nil {
		return errors.New("wrapper rootfs data 权限设置失败")
	}
	if err := writeFileAtomic(filepath.Join(temp, "etc", "ssl", "certs", "ca-certificates.crt"), caBundle, 0o644); err != nil {
		return errors.New("wrapper rootfs CA 写入失败")
	}
	if err := copyResolutionFiles("/etc", filepath.Join(temp, "etc")); err != nil {
		return err
	}

	metadata := map[string]any{
		"architecture":      profile.Architecture,
		"profile":           profile.Profile,
		"context_profile":   profile.ContextProfile,
		"context_supported": profile.ContextSupported,
	}
	metaRaw, _ := json.Marshal(metadata)
	if err := writeFileAtomic(filepath.Join(temp, "worker-profile.json"), append(metaRaw, '\n'), 0o600); err != nil {
		return errors.New("wrapper rootfs profile 写入失败")
	}

	oldData := filepath.Join(rootfs, "data")
	if info, statErr := os.Stat(oldData); statErr == nil && info.IsDir() {
		if err := copyDir(oldData, filepath.Join(temp, "data")); err != nil {
			return errors.New("保留 wrapper 会话数据失败")
		}
	}
	if err := writeFileAtomic(filepath.Join(temp, ".apk-sha256"), []byte(apkDigest+"\n"), 0o600); err != nil {
		return errors.New("wrapper rootfs 标记写入失败")
	}

	backup := rootfs + ".previous-" + time.Now().Format("20060102150405")
	hadOld := false
	if _, statErr := os.Lstat(rootfs); statErr == nil {
		hadOld = true
		if err := os.Rename(rootfs, backup); err != nil {
			return errors.New("wrapper rootfs 切换失败")
		}
	}
	if err := os.Rename(temp, rootfs); err != nil {
		if hadOld {
			_ = os.Rename(backup, rootfs)
		}
		return errors.New("wrapper rootfs 切换失败")
	}
	cleanup = false
	if hadOld {
		_ = os.RemoveAll(backup)
	}
	return nil
}

// copyResolutionFiles copies non-empty regular /etc/resolv.conf and /etc/hosts
// files into the staged rootfs so the isolated worker can resolve DNS. Missing,
// empty, symlinked or oversized files are ignored.
func copyResolutionFiles(srcEtc, destEtc string) error {
	for _, name := range []string{"resolv.conf", "hosts"} {
		src := filepath.Join(srcEtc, name)
		info, err := os.Lstat(src)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return errors.New("wrapper rootfs DNS 配置读取失败")
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<20 {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return errors.New("wrapper rootfs DNS 配置读取失败")
		}
		if len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		if err := writeFileAtomic(filepath.Join(destEtc, name), data, 0o644); err != nil {
			return errors.New("wrapper rootfs DNS 配置写入失败")
		}
	}
	return nil
}

func extractVerifiedLibraries(apkPath string, profile WrapperV2Profile) (map[string][]byte, error) {
	outer, err := zip.OpenReader(apkPath)
	if err != nil {
		return nil, errors.New("APK 不是有效的 ZIP 文件")
	}
	defer outer.Close()
	files := make(map[string][]*zip.File, len(outer.File))
	for _, file := range outer.File {
		files[file.Name] = append(files[file.Name], file)
	}
	var archive map[string][]*zip.File
	if entries, ok := files[profile.APKSplit]; ok && len(entries) == 1 {
		baseEntries, baseOK := files["base.apk"]
		if !baseOK || len(baseEntries) != 1 {
			return nil, errors.New("APKM 缺少 base.apk")
		}
		baseRaw, err := readZipEntry(baseEntries[0], 128<<20)
		if err != nil {
			return nil, errors.New("base.apk 读取失败")
		}
		baseZip, err := zip.NewReader(bytes.NewReader(baseRaw), int64(len(baseRaw)))
		if err != nil {
			return nil, errors.New("base.apk 无效")
		}
		if err := verifyManifest(baseZip.File, profile.BaseManifestSHA256); err != nil {
			return nil, err
		}
		splitRaw, err := readZipEntry(entries[0], 128<<20)
		if err != nil {
			return nil, errors.New("APK split 读取失败")
		}
		splitZip, err := zip.NewReader(bytes.NewReader(splitRaw), int64(len(splitRaw)))
		if err != nil {
			return nil, errors.New("APK split 无效")
		}
		if err := verifyManifest(splitZip.File, profile.SplitManifestSHA256); err != nil {
			return nil, err
		}
		archive = make(map[string][]*zip.File, len(splitZip.File))
		for _, file := range splitZip.File {
			archive[file.Name] = append(archive[file.Name], file)
		}
	} else {
		archive = files
		// A standalone APK may carry either the base manifest or the pinned
		// architecture split manifest.
		if err := verifyManifestAny(outer.File, profile.BaseManifestSHA256, profile.SplitManifestSHA256); err != nil {
			return nil, err
		}
	}

	libraries := make(map[string][]byte, len(profile.AppleLibraries))
	for name, expected := range profile.AppleLibraries {
		path := "lib/" + profile.Architecture + "/" + name
		entries := archive[path]
		if len(entries) != 1 {
			return nil, fmt.Errorf("APK 缺少或重复的原生库: %s", name)
		}
		if entries[0].UncompressedSize64 > 128<<20 {
			return nil, fmt.Errorf("APK 原生库过大: %s", name)
		}
		data, err := readZipEntry(entries[0], 128<<20)
		if err != nil {
			return nil, fmt.Errorf("APK 原生库读取失败: %s", name)
		}
		if sha256Hex(data) != expected {
			return nil, fmt.Errorf("Apple 原生库版本不匹配: %s", name)
		}
		if err := verifyELF(data, profile.ELFMachine); err != nil {
			return nil, err
		}
		libraries[name] = data
	}
	return libraries, nil
}

func verifyManifestAny(files []*zip.File, expected ...string) error {
	lookup := make(map[string][]*zip.File, len(files))
	for _, file := range files {
		lookup[file.Name] = append(lookup[file.Name], file)
	}
	entries := lookup["AndroidManifest.xml"]
	if len(entries) != 1 {
		return errors.New("APK 缺少 AndroidManifest.xml")
	}
	data, err := readZipEntry(entries[0], 4<<20)
	if err != nil {
		return errors.New("APK manifest 读取失败")
	}
	digest := sha256Hex(data)
	for _, want := range expected {
		if digest == want {
			return nil
		}
	}
	return errors.New("APK 版本或架构与 wrapper-v2 profile 不匹配")
}

func verifyManifest(files []*zip.File, expected string) error {
	return verifyManifestAny(files, expected)
}

var _ = bytes.NewReader

func readZipEntry(file *zip.File, limit int64) ([]byte, error) {
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("entry too large")
	}
	return data, nil
}

func verifyELF(data []byte, machine uint16) error {
	if len(data) < 20 || string(data[:6]) != "\x7fELF\x02\x01" {
		return errors.New("ELF 校验失败")
	}
	got := uint16(data[18]) | uint16(data[19])<<8
	if got != machine {
		return errors.New("ELF 架构与 wrapper-v2 profile 不匹配")
	}
	return nil
}

func readHeader(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buf := make([]byte, 64)
	n, err := io.ReadFull(file, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	return buf[:n], nil
}

func loadCABundle(assetsDir string) ([]byte, error) {
	candidates := []string{
		"/etc/ssl/certs/ca-certificates.crt",
		filepath.Join(assetsDir, "ca-certificates.crt"),
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte("-----BEGIN CERTIFICATE-----")) {
			return data, nil
		}
	}
	return nil, errors.New("CA 证书包缺失")
}

func safeRelativePath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	return clean == rel && !strings.HasPrefix(clean, "../") && clean != ".."
}

func safeUnder(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func copyFile(src, dest string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dest, mode)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func copyDir(src, dest string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unexpected symlink in wrapper data")
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		return copyFile(path, target, info.Mode().Perm())
	})
}
