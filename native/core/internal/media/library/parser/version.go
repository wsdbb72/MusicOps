package parser

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

// CommonVersion 在观察结构或共用解析规则改变时递增，使所有格式的缓存失效。
const CommonVersion = 11

// 只改变某一格式的读取规则时递增对应版本；新增格式从 1 开始。
var formatVersions = map[string]int{
	".ape":  1,
	".wv":   1,
	".aif":  2,
	".aiff": 2,
	".flac": 1,
	".mp3":  2,
	".ogg":  1,
	".opus": 1,
	".wav":  2,
	".m4a":  3,
	".dsf":  2,
	".dff":  3,
}

// CacheVersion 返回支持格式的解析版本，未知扩展名返回空串。
func CacheVersion(extension string, keys ...string) string {
	version, ok := formatVersions[strings.ToLower(extension)]
	if !ok {
		return ""
	}
	base := fmt.Sprintf("c%d.f%d", CommonVersion, version)
	if len(keys) == 0 {
		return base
	}
	keys = slices.Clone(keys)
	slices.Sort(keys)
	return fmt.Sprintf("%s.ids-%x", base, sha256.Sum256([]byte(strings.Join(slices.Compact(keys), "\x00"))))
}

// CacheVersions 返回当前各格式的有效缓存版本，供整根扫描判定是否需要重读。
func CacheVersions(keys map[string][]string) map[string]string {
	versions := make(map[string]string, len(formatVersions))
	for format := range formatVersions {
		versions[format] = CacheVersion(format, keys[format]...)
	}
	return versions
}
