package app

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

// isCompilationRelease 判断文件夹/发行是否属于多艺人合辑。合辑目录若没有
// 统一目录封面，Plex/Navidrome 会把某首单曲的内嵌封面当成整张专辑封面。
func isCompilationRelease(albumArtist, album string) bool {
	if isHotSlowCompilationAlbum(album) {
		return true
	}
	if isCompilationArtistLabel(albumArtist) {
		return true
	}
	for _, part := range splitPlaylistArtists(albumArtist) {
		if isCompilationArtistLabel(part) {
			return true
		}
	}
	return false
}

// pathIsCompilationRelease 同时检查发布路径的艺人目录与 FLAC 标签，
// 覆盖合辑曲目被放在群星/Various Artists 目录或携带合辑 ALBUMARTIST 的情况。
func pathIsCompilationRelease(path string, tags *flactags.Tags) bool {
	pathArtist, _, _ := trackPathOf(path)
	for _, part := range splitPlaylistArtists(pathArtist) {
		if isCompilationArtistLabel(part) {
			return true
		}
	}
	if tags == nil {
		return false
	}
	return isCompilationRelease(tags.AlbumArtist, tags.Album)
}

// ensureCompilationFolderCover 为缺少目录级封面的合辑写入统一的 cover.jpg，
// 已有合法目录封面时绝不覆盖。封面优先取调用方提供的图片，否则按文件名
// 顺序读取第一张带有效前封面的 FLAC，保证整张合辑封面稳定且可复现。
func ensureCompilationFolderCover(dir string, fallback []byte) error {
	dir = strings.TrimSpace(dir)
	if dir == "" || folderHasValidCover(dir) {
		return nil
	}
	cover := fallback
	if !validCoverBytes(cover) {
		cover = nil
	}
	if cover == nil {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".flac") {
				continue
			}
			names = append(names, entry.Name())
		}
		sort.Strings(names)
		for _, name := range names {
			picture, err := flactags.ReadFrontCover(filepath.Join(dir, name))
			if err == nil && validCoverBytes(picture) {
				cover = picture
				break
			}
		}
	}
	if cover == nil {
		return nil
	}
	name := "cover.jpg"
	if len(cover) >= 8 && string(cover[:8]) == "\x89PNG\r\n\x1a\n" {
		name = "cover.png"
	}
	return writeAutomationSidecar(filepath.Join(dir, name), cover)
}

func (a *App) ensureCompilationCoverForPath(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	tags, err := flactags.ReadMetadata(path)
	if err != nil {
		log.Printf("合辑封面检查跳过 %s: %v", filepath.Base(path), err)
		return
	}
	if !pathIsCompilationRelease(path, tags) {
		return
	}
	if err := ensureCompilationFolderCover(filepath.Dir(path), nil); err != nil {
		log.Printf("写入合辑目录封面失败 %s: %v", filepath.Base(filepath.Dir(path)), err)
	}
}

// ensureLibraryCompilationCovers 在自动化扫描中为已有合辑目录补齐统一封面。
// 仅在目录确实缺少合法封面时才读取标签和首个封面，不打扰已修复目录。
func (a *App) ensureLibraryCompilationCovers(ctx context.Context, byDir map[string][]string) {
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if ctx.Err() != nil {
			return
		}
		if folderHasValidCover(dir) {
			continue
		}
		for _, path := range byDir[dir] {
			if ctx.Err() != nil {
				return
			}
			tags, err := flactags.ReadMetadata(path)
			if err != nil {
				continue
			}
			// 同目录曲目共享专辑艺人；首个可读文件的标签即可判定整目录。
			if !pathIsCompilationRelease(path, tags) {
				break
			}
			if err := ensureCompilationFolderCover(dir, nil); err != nil {
				log.Printf("写入合辑目录封面失败 %s: %v", filepath.Base(dir), err)
			}
			break
		}
	}
}
