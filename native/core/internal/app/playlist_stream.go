package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/scheduler"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func shouldPublishPlaylistStream(plan SearchPlan, validated string) bool {
	return strings.TrimSpace(validated) != "" && strings.TrimSpace(plan.PlaylistTrack) != ""
}
func playlistStreamReplacementPath(plan SearchPlan) string {
	if plan.Scene == "upgrade" && len(plan.LibraryTracks) > 0 {
		return plan.LibraryTracks[0].Path
	}
	return ""
}

func playlistStreamReplacementCodec(plan SearchPlan) string {
	if plan.Scene == "upgrade" && len(plan.LibraryTracks) > 0 {
		return strings.TrimSpace(plan.LibraryTracks[0].Codec)
	}
	return ""
}

// playlistStreamTargetPath keeps the existing filename stem while allowing a
// lossy source to be replaced by the lossless FLAC produced by the streaming
// pipeline. Publishing FLAC bytes to a .mp3 target is invalid and used to park
// every MP3 upgrade on an opaque "invalid data request" review item.
func playlistStreamTargetPath(plan SearchPlan) string {
	path := playlistStreamReplacementPath(plan)
	if path == "" || strings.EqualFold(filepath.Ext(path), ".flac") {
		return path
	}
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".flac"
}

func playlistStreamAuthorizedReplacement(plan SearchPlan) string {
	source := playlistStreamReplacementPath(plan)
	target := playlistStreamTargetPath(plan)
	if source == "" || !sameLibraryPath(source, target) {
		return ""
	}
	return source
}

func sameLibraryPath(left, right string) bool {
	leftAbs, leftErr := filepath.Abs(filepath.Clean(left))
	rightAbs, rightErr := filepath.Abs(filepath.Clean(right))
	if leftErr != nil || rightErr != nil {
		return false
	}
	return strings.EqualFold(leftAbs, rightAbs)
}
func playlistStreamPosition(plan SearchPlan) int {
	if len(plan.LibraryTracks) > 0 {
		return trackNumberFromName(filepath.Base(plan.LibraryTracks[0].Path))
	}
	return 1
}

func (a *App) publishPlaylistStream(ctx context.Context, held taskrepo.Token, job workflow.Job, plan SearchPlan, path string) (scheduler.Outcome, error) {
	item, err := a.ingestPlaylistStream(ctx, job, plan, path, playlistStreamPosition(plan))
	if err != nil {
		return a.finishAcquire(held, job, "candidate", err.Error(), "STREAM_INGEST_FAILED", nil)
	}
	return a.finishPlaylistStreams(held, job, []publishReceipt{item}, "已取到可用音频并执行刮削，等待发布校验")
}

// releasePathFor 是 audiorelease.PathFor 的测试接缝，用于验证 PathFor 失败时的孤儿清理。
var releasePathFor = audiorelease.PathFor

func (a *App) ingestPlaylistStream(ctx context.Context, job workflow.Job, plan SearchPlan, path string, position int) (publishReceipt, error) {
	// 在真正入库前先记录歌单原始位置；即使本次抓取/发布失败，账本也能让后续
	// 重试仍插回原位置。非歌单任务不会匹配到保存歌单，直接返回。
	placementTrack := playlistTrackFromPlan(plan)
	a.ensurePlaylistPlacementForTrack(job, plan, placementTrack)
	root := a.workPath("incoming")
	name, title, scrape, err := a.scrapePlaylistIncoming(ctx, root, filepath.Base(path), plan.ExpectedArtist, plan.AlbumArtist, plan.ExpectedTitle, plan.PlaylistTrack, position)
	if err != nil {
		return publishReceipt{}, fmt.Errorf("流媒体音频刮削失败，尚未入库: %w", err)
	}
	diskTitle := title
	if isHotSlowCompilationAlbum(plan.ExpectedTitle) && plan.NeteaseSongID > 0 {
		// The shared folder can contain different recordings with the same
		// title and position. Use the catalogue ID in the filename only.
		diskTitle = "[" + strconv.FormatInt(plan.NeteaseSongID, 10) + "] " + title
	}
	id := audioRequestID(job.RootID, position)
	targetPath := playlistStreamTargetPath(plan)
	result, err := audiorelease.Release(ctx, a.engine, audiorelease.Request{
		RequestID: id, RootID: job.RootID, Track: position, Artist: publishComponent(primaryAlbumArtistValue(plan.ExpectedArtist)), FolderArtist: func() string {
			if strings.TrimSpace(plan.AlbumArtist) == "" {
				return ""
			}
			return publishComponent(primaryAlbumArtistValue(plan.AlbumArtist))
		}(), Album: publishComponent(plan.ExpectedTitle), Title: publishComponent(diskTitle),
		SourceName: name, Incoming: root, Library: a.libraryDir(), Decoder: audiorelease.SystemDecoder(), InternalDownload: true,
		ReplacePath: playlistStreamAuthorizedReplacement(plan), TargetPath: targetPath,
	})
	if err != nil {
		if errors.Is(err, dataengine.ErrInvalidRequest) {
			err = fmt.Errorf("发布参数无效（track=%d，目标=%q）: %w", position, targetPath, err)
		}
		return publishReceipt{}, playlistReleaseError(err, result)
	}
	a.invalidatePlaylistLibraryCache()
	placed := ""
	wroteLyrics := false
	rollback := func() {
		a.rollbackPublishedStreamRelease(id, job.RootID, position, result, placed, wroteLyrics, root, path, name)
	}
	var found bool
	placed, found, err = releasePathFor(a.engine, id)
	if err != nil || !found {
		rollback()
		return publishReceipt{}, fmt.Errorf("已复制音频，但无法确认发布位置: %w", err)
	}
	if err := a.indexReleasedPath(placed); err != nil {
		rollback()
		return publishReceipt{}, fmt.Errorf("已复制音频，但无法登记本地索引: %w", err)
	}
	if scrape.lyrics != "" {
		if !hasLyricsSidecar(placed) {
			if err := writeLyricsSidecar(placed, scrape.lyrics); err != nil {
				rollback()
				return publishReceipt{}, fmt.Errorf("已复制音频，但歌词写入失败: %w", err)
			}
			wroteLyrics = true
		}
	}
	// 歌词写入成功后才清理旧有损文件；顺序颠倒时歌词失败回滚会把新旧两份都删掉。
	if source := playlistStreamReplacementPath(plan); source != "" && !sameLibraryPath(source, placed) {
		if err := a.removeSupersededLibrarySourceWithCodec(ctx, source, placed, playlistStreamReplacementCodec(plan)); err != nil {
			// 旧文件已不存在时它已被移除或本来缺失，新文件是唯一副本，绝不能回滚删除。
			if _, statErr := os.Lstat(source); os.IsNotExist(statErr) {
				log.Printf("旧有损文件已不在，保留新发布文件并继续: source=%s err=%v", source, err)
			} else {
				rollback()
				return publishReceipt{}, fmt.Errorf("无损文件已入库，但旧有损文件尚未清理: %w", err)
			}
		}
	}
	a.ensureCompilationCoverForPath(placed)
	removePublishedStreamStaging(root, path, name)
	// 只有成功入库并拿到发布回执的曲目才绑定到待回填条目；发布校验完成时
	// 仅按回执 request_id 回填，部分入库时未取得的曲目不会被误移除或插入。
	a.bindPlaylistPlacementRequest(job, plan, placementTrack, id)
	return publishReceipt{TrackID: strconv.Itoa(position), RequestID: id, Path: placed, SHA256: result.SHA256, Format: result.Format, Origin: result.Origin, SourceName: result.SourceName, DecodeState: result.DecodeState, Scrape: scrape}, nil
}

// rollbackPublishedStreamRelease 回滚流媒体发布后失败的当前曲目：删除发布记录、
// 本地索引、本次创建的库文件与歌词侧车，并清理 incoming staging。
func (a *App) rollbackPublishedStreamRelease(id, rootID string, position int, result audiorelease.Result, placed string, wroteLyrics bool, stagingRoot, stagedPath, stagedName string) {
	if placed == "" {
		// PathFor 失败时仍需按 release 记录中的路径清理已发布文件与记录，避免孤儿文件。
		if path, removed, err := audiorelease.RollbackPublished(a.engine, id, rootID, position, result.Created); err != nil {
			log.Printf("回滚发布记录失败 id=%s err=%v", id, err)
		} else if removed && wroteLyrics && path != "" {
			_ = os.Remove(lyricsSidecarPath(path))
		}
		a.invalidatePlaylistLibraryCache()
		removePublishedStreamStaging(stagingRoot, stagedPath, stagedName)
		return
	}
	_ = audiorelease.RemoveIndexed(a.engine, libraryFileID(placed), libraryRootID(filepath.Dir(placed)), trackNumberFromName(filepath.Base(placed)))
	// RollbackPublished 会根据记录删除已发布文件；若成功删除则同步清理本次写入的歌词侧车。
	// 不能在它之后再调用一次 RemoveRolledBackFile：文件已不存在时该调用会返回 false。
	path, removed, err := audiorelease.RollbackPublished(a.engine, id, rootID, position, result.Created)
	if err != nil {
		log.Printf("回滚流媒体发布记录失败 id=%s err=%v", id, err)
	}
	if !removed && result.Created {
		if fallbackRemoved, fallbackErr := audiorelease.RemoveRolledBackFile(a.engine, placed, result.SHA256); fallbackErr == nil && fallbackRemoved {
			removed = true
		}
	}
	if removed && wroteLyrics {
		target := path
		if target == "" {
			target = placed
		}
		_ = os.Remove(lyricsSidecarPath(target))
	}
	a.invalidatePlaylistLibraryCache()
	removePublishedStreamStaging(stagingRoot, stagedPath, stagedName)
}

// sniffAudioContainerCodec 在 ffprobe 不可用或单测环境下，从容器头部识别
// .m4a/.mp4（区分有损 AAC 与无损 ALAC）及 .ogg/.oga（区分 Vorbis/Opus 与无损 FLAC）。
func sniffAudioContainerCodec(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	buf := make([]byte, 64<<10)
	n, readErr := io.ReadFull(file, buf)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return ""
	}
	head := buf[:n]
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	switch ext {
	case "m4a", "mp4":
		// MP4/M4A 中若含 alac sample entry 则为无损 ALAC，绝不能当作有损清理。
		if bytes.Contains(head, []byte("alac")) {
			return "alac"
		}
		if bytes.Contains(head, []byte("mp4a")) {
			return "aac"
		}
	case "ogg", "oga":
		if bytes.Contains(head, []byte("\x7fFLAC")) {
			return "flac"
		}
		if bytes.Contains(head, []byte("OpusHead")) {
			return "opus"
		}
		if bytes.Contains(head, []byte("\x01vorbis")) {
			return "vorbis"
		}
	}
	return ""
}

// resolveSupersededSourceCodec 优先使用已探测并随任务计划保存的真实编解码器，
// 避免把容器扩展名 "m4a"/"ogg" 直接交给只认编解码器名的 isLossyUpgradeSource。
// 未传入编解码器且属于多编码容器（m4a/mp4/ogg/oga）时，实测音频编码后再决定是否放行。
func resolveSupersededSourceCodec(ctx context.Context, sourceAbs, knownCodec string) string {
	if codec := strings.ToLower(strings.TrimSpace(knownCodec)); codec != "" && codec != "m4a" && codec != "mp4" && codec != "ogg" && codec != "oga" {
		return codec
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(sourceAbs)), ".")
	if isLossyUpgradeSource(ext) {
		return ext
	}
	switch ext {
	case "m4a", "mp4", "ogg", "oga":
		if ctx == nil {
			ctx = context.Background()
		}
		if info, err := probeGenericAudio(ctx, sourceAbs); err == nil {
			if codec := strings.ToLower(strings.TrimSpace(info.Codec)); codec != "" {
				return codec
			}
		}
		if sniffed := sniffAudioContainerCodec(sourceAbs); sniffed != "" {
			return sniffed
		}
	}
	return ext
}

// removeSupersededLibrarySource removes the old lossy file only after the new
// FLAC has been decoded, published and indexed. A retry is idempotent: a file
// already removed by an interrupted cleanup is treated as success.
func (a *App) removeSupersededLibrarySource(source, published string) error {
	return a.removeSupersededLibrarySourceWithCodec(context.Background(), source, published, "")
}

func (a *App) removeSupersededLibrarySourceWithCodec(ctx context.Context, source, published, knownCodec string) error {
	if sameLibraryPath(source, published) {
		return nil
	}
	library := a.libraryDir()
	sourceAbs, sourceErr := filepath.Abs(filepath.Clean(source))
	publishedAbs, publishedErr := filepath.Abs(filepath.Clean(published))
	if sourceErr != nil || publishedErr != nil {
		return errors.New("发布路径无效")
	}
	removeIndexed := func() error {
		return audiorelease.RemoveIndexed(a.engine, libraryFileID(sourceAbs), libraryRootID(filepath.Dir(sourceAbs)), trackNumberFromName(filepath.Base(sourceAbs)))
	}
	relSource, err := filepath.Rel(library, sourceAbs)
	if err != nil || relSource == ".." || strings.HasPrefix(relSource, ".."+string(filepath.Separator)) {
		return errors.New("旧音频不在当前音乐库")
	}
	relPublished, err := filepath.Rel(library, publishedAbs)
	if err != nil || relPublished == ".." || strings.HasPrefix(relPublished, ".."+string(filepath.Separator)) {
		return errors.New("新音频不在当前音乐库")
	}
	if !strings.EqualFold(filepath.Ext(publishedAbs), ".flac") {
		return errors.New("替换后的文件不是 FLAC")
	}
	codec := resolveSupersededSourceCodec(ctx, sourceAbs, knownCodec)
	if !isLossyUpgradeSource(codec) {
		return errors.New("旧文件不是可替换的有损音频")
	}
	if info, statErr := os.Lstat(publishedAbs); statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		if statErr != nil {
			return statErr
		}
		return errors.New("新 FLAC 不是有效文件")
	}
	info, err := os.Lstat(sourceAbs)
	if os.IsNotExist(err) {
		// 旧文件本来就不在，新文件是唯一副本：索引清理失败只记录告警，绝不因此回滚新文件。
		if indexErr := removeIndexed(); indexErr != nil {
			log.Printf("旧有损文件已不存在，清理旧索引失败（已保留新文件）: source=%s err=%v", sourceAbs, indexErr)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("旧音频不是普通文件")
	}
	// 先移除旧索引再删旧文件：若索引清理失败，旧文件仍在且可由调用方安全回滚新文件，
	// 不会出现旧文件已删、索引失败导致新文件也被回滚、新旧两份都丢的情况。
	if err := removeIndexed(); err != nil {
		return err
	}
	if err := os.Remove(sourceAbs); err != nil {
		if _, statErr := os.Lstat(sourceAbs); os.IsNotExist(statErr) {
			// 并发或已经删除：旧文件已不在，不影响新文件。
			return nil
		}
		// 删除失败时旧文件仍在，尝试恢复旧索引，便于调用方回滚新文件后可重试。
		if _, _, indexErr := a.indexOldLibraryPath(sourceAbs); indexErr != nil {
			log.Printf("旧有损文件删除失败，恢复旧索引也失败: source=%s err=%v index_err=%v", sourceAbs, err, indexErr)
		}
		return err
	}
	return nil
}

// indexOldLibraryPath 将已存在的旧库文件重新登记到索引（用于删除失败后的恢复）。
func (a *App) indexOldLibraryPath(path string) (audiorelease.Existing, bool, error) {
	root := a.libraryDir()
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return audiorelease.Existing{}, false, errors.New("发布文件不在当前音乐库")
	}
	track := trackNumberFromName(filepath.Base(path))
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	item := audiorelease.Existing{
		RequestID: libraryFileID(path), RootID: libraryRootID(filepath.Dir(path)), Track: track,
		Path: path, Library: root, Format: ext, SourceName: "stream-release", MetadataOnly: true,
	}
	ok, err := audiorelease.IndexExisting(a.engine, item)
	return item, ok, err
}
func (a *App) indexReleasedPath(path string) error {
	root := a.libraryDir()
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("发布文件不在当前音乐库")
	}
	track := trackNumberFromName(filepath.Base(path))
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	_, err = audiorelease.IndexExisting(a.engine, audiorelease.Existing{
		RequestID: libraryFileID(path), RootID: libraryRootID(filepath.Dir(path)), Track: track,
		Path: path, Library: root, Format: ext, SourceName: "stream-release", MetadataOnly: true,
	})
	return err
}

func playlistReleaseError(err error, result audiorelease.Result) error {
	detail := strings.TrimSpace(result.Class)
	if detail == "" {
		switch {
		case errors.Is(err, audiorelease.ErrConflict):
			detail = "library_conflict"
		case errors.Is(err, audiorelease.ErrMissing):
			detail = "audio_missing"
		case errors.Is(err, audiorelease.ErrTool):
			detail = "decoder_missing"
		default:
			detail = "release_failed"
		}
	}
	return fmt.Errorf("流媒体音频未通过发布校验（%s），尚未入库: %w", detail, err)
}

func (a *App) finishPlaylistStreams(held taskrepo.Token, job workflow.Job, items []publishReceipt, message string, missing ...string) (scheduler.Outcome, error) {
	requestID, err := publishReceiptRequestID(job.RootID, items, missing)
	if err != nil {
		return scheduler.Outcome{}, err
	}
	payload, err := json.Marshal(publishPayload{RootID: job.RootID, RequestID: requestID,
		Receipts: items, MissingTracks: missing})
	if err != nil {
		return scheduler.Outcome{}, err
	}
	if _, err := a.flows.Complete(intentID("streaming", held.ID, held.Fence), held, workflow.Complete{
		Edge: workflow.EdgeAdvance, NextStage: "validating", TaskState: "completed", Result: payload, Message: message, NowNS: a.now().UnixNano(),
	}); err != nil {
		return scheduler.Outcome{}, err
	}
	return scheduler.Outcome{State: "completed", Message: message}, nil
}
