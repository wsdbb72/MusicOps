package ingest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// OrganizationScope 返回观察所属的整理范围：暂存表按它分组，同一范围内的观察一起交给 OrganizeObservations。
func OrganizationScope(observation SourceObservation) string {
	location := locateObservation(observation)
	if location.isDiscDir {
		return "disc-parent:" + location.parent
	}
	if location.dir == "" {
		if album := albumEvidence(observation); album != "" {
			digest := sha256.Sum256([]byte(album))
			return fmt.Sprintf("root-album:%x", digest[:12])
		}
		return "root-source:" + NormalizedPath(observation.RelativePath)
	}
	return "directory:" + location.dir
}

// artworkScope 按目录、专辑与格式保留内嵌封面。可能独立成曲的文件按路径保留。
// JSON 字符串编码保留键的边界，同时避免把 NUL 写入 PostgreSQL jsonb。
func artworkScope(observation SourceObservation) string {
	location := locateObservation(observation)
	album := albumEvidence(observation)
	key := "dir:" + location.dir + "\x00" + album + "\x00" + observationFormat(observation)
	if album == "" && (location.dir == "" || hasTaggedTitleAndArtist(observation)) {
		key = "path:" + NormalizedPath(observation.RelativePath)
	}
	encoded, _ := json.Marshal(key)
	return string(encoded)
}

// IsDiscDirectory 供局部扫描和归组共用碟目录名规则。
func IsDiscDirectory(name string) bool {
	_, ok := parseDiscMarker(name)
	return ok || standaloneBonusDir(name)
}

// TrackDirectorySQL 取 tracks 别名 t 的扫描目录：虚拟轨由 sheet 枚举，物理轨由音频目录枚举。
const TrackDirectorySQL = `scan_track_directory(t.source_kind,t.cue_sheet_path,t.relative_path)`

// 扫描覆盖按根记录：整个参数为空表示全库整树，根的值为 JSON null 表示该根整树。
func directoryCoveredSQL(parameter, root, directory string) string {
	coverage := parameter + "::jsonb"
	dirs := "(" + coverage + "->" + root + "::text)"
	return "(" + coverage + " IS NULL OR " + dirs + "='null'::jsonb OR " + dirs + " ? (" + directory + "))"
}

// 将整根和直属目录拆开，供缺失判定和替代来源清理使用同一覆盖集合。
type scanTrackScope struct {
	wholeRoots, roots, directories []string
}

func scanTracksInScope(rootIDs []string, raw []byte) (scanTrackScope, error) {
	if raw == nil {
		return scanTrackScope{wholeRoots: rootIDs}, nil
	}
	var covered map[string][]string
	if err := json.Unmarshal(raw, &covered); err != nil {
		return scanTrackScope{}, err
	}
	var scope scanTrackScope
	for _, root := range rootIDs {
		dirs, ok := covered[root]
		if !ok {
			continue
		}
		if dirs == nil {
			scope.wholeRoots = append(scope.wholeRoots, root)
		}
		for _, dir := range dirs {
			scope.roots = append(scope.roots, root)
			scope.directories = append(scope.directories, dir)
		}
	}
	return scope, nil
}

// candidates 提供 source_root_id 和 directory。两种范围互斥，目录输入按键去重。
const scopedTrackRowsSQL = `
	SELECT c.* FROM candidates c WHERE c.source_root_id=ANY($1::uuid[])
	UNION ALL
	SELECT c.* FROM (SELECT DISTINCT root_id,directory FROM unnest($2::uuid[],$3::text[]) d(root_id,directory)) d
	JOIN candidates c ON c.source_root_id=d.root_id AND scan_same_directory(c.directory,d.directory)`
