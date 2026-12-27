package app

// Lyrics sidecars. Roon, Plex and Navidrome all read a "<track>.lrc" next to
// the audio (the audio file's name without its extension); an embedded LYRICS
// tag alone is invisible to players that are configured to prefer files, and
// Roon's tag import has to be enabled by hand. So every path that writes
// lyrics writes both: the tag (for players that read tags) and the sidecar
// (for the ones that read files).

import (
	"errors"
	"os"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

// lyricsSidecarPath is "<track>.lrc" beside the audio file.
func lyricsSidecarPath(audioPath string) string {
	return lrc.SidecarPath(audioPath)
}

// hasLyricsSidecar reports whether a non-empty sidecar already exists, in the
// standard name or the older "<audio>.flac.lrc" spelling. An existing file is
// the user's own lyrics, so the overwrite flag is what decides whether it may
// be replaced.
func hasLyricsSidecar(audioPath string) bool {
	return lyricsSidecarUsable(audioPath)
}

// lyricsSidecarExists reports whether a sidecar file exists in either supported
// spelling, regardless of size or content. Zero-byte/placeholder files still
// occupy the target path and must be repaired with overwrite semantics instead
// of failing a no-overwrite write.
func lyricsSidecarExists(audioPath string) bool {
	for _, path := range []string{lyricsSidecarPath(audioPath), audioPath + ".lrc"} {
		info, err := os.Lstat(path)
		if err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// writeLyricsSidecar writes the sidecar with a trailing newline. UTF-8 without
// BOM: a BOM turns into a stray character in some players, and none of the
// three need it to detect the encoding. The older "<audio>.flac.lrc" name is
// removed so a player cannot pick up a stale copy.
func writeLyricsSidecar(audioPath, lyrics string) error {
	return writeLyricsSidecarWithMode(audioPath, lyrics, true)
}

// writeLyricsSidecarNoOverwrite 仅在目标 .lrc 不存在或内容完全相同时写入，
// 拒绝静默覆盖已有不同歌词文件（生产路径复用 lrc.WriteSidecarRaw 拒覆盖语义）。
func writeLyricsSidecarNoOverwrite(audioPath, lyrics string) error {
	return writeLyricsSidecarWithMode(audioPath, lyrics, false)
}

func writeLyricsSidecarWithMode(audioPath, lyrics string, overwrite bool) error {
	body := trimLyricsBody(lyrics)
	if body == "" {
		return nil
	}
	// MusicOps 写出的每一份非空歌词都以统一署名收尾（幂等，已带署名不重复）；
	// 旧纯音乐/Instrumental 占位在追加时统一规范为固定两行。
	body = lrc.AppendMusicOpsLyricsAttribution(body)
	if !lyricsTextUsable(body) {
		return errors.New("lrc: refusing lyrics with masked word placeholders")
	}
	standard := lrc.SidecarPath(audioPath)
	// 零字节/占位（不可用）的 .lrc 虽已存在，但不是用户有效歌词：no-overwrite
	// 模式下也要允许原子覆盖修复，否则回填任务会永远卡在 already exists。
	replace := overwrite
	if !replace {
		if info, err := os.Lstat(standard); err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() && !lyricsSidecarFileUsable(standard) {
			replace = true
		}
	}
	if replace {
		if err := replaceFileAtomically(standard, []byte(body+"\n"), 0); err != nil {
			return err
		}
	} else {
		if err := lrc.WriteSidecarRaw(audioPath, body+"\n"); err != nil {
			return err
		}
	}
	if legacy := audioPath + ".lrc"; legacy != lrc.SidecarPath(audioPath) {
		if err := os.Remove(legacy); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func trimLyricsBody(lyrics string) string {
	trimmed := lyrics
	for len(trimmed) > 0 && (trimmed[len(trimmed)-1] == '\n' || trimmed[len(trimmed)-1] == '\r') {
		trimmed = trimmed[:len(trimmed)-1]
	}
	for _, r := range trimmed {
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			return trimmed
		}
	}
	return ""
}
