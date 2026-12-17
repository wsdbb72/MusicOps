package metadata

import "strings"

// 顺序与 MusicBrainz 的发行组类型表一致。
var primaryAlbumTypes = [...]string{"Album", "Single", "EP", "Broadcast", "Other"}
var secondaryAlbumTypes = [...]string{"Compilation", "Soundtrack", "Spokenword", "Interview", "Audiobook", "Audio drama", "Live", "Remix", "DJ-mix", "Mixtape/Street", "Demo", "Field recording"}

// NormalizeAlbumTypes 返回首个主类型和有序的副类型。遇到未知词或相冲突的主类型时，valid 为 false。
func NormalizeAlbumTypes(values []string) (types []string, valid bool) {
	valid = true
	primary := ""
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		found := false
		for _, name := range primaryAlbumTypes {
			if strings.EqualFold(value, name) {
				found = true
				if primary == "" {
					primary = name
				} else if primary != name {
					valid = false
				}
				break
			}
		}
		if found {
			continue
		}
		for _, name := range secondaryAlbumTypes {
			if strings.EqualFold(value, name) {
				seen[name] = true
				found = true
				break
			}
		}
		if !found {
			valid = false
		}
	}
	if primary != "" {
		types = append(types, primary)
	}
	for _, name := range secondaryAlbumTypes {
		if seen[name] {
			types = append(types, name)
		}
	}
	return types, valid
}

// AlbumTypeSynonym 把引文里的类型词映射到发行组类型表。
func AlbumTypeSynonym(value string) (string, bool) {
	switch key := GenreKey(value); key {
	case "原声", "原声带", "电影原声", "サウンドトラック", "ost":
		return "Soundtrack", true
	case "现场", "现场版", "演唱会", "ライブ":
		return "Live", true
	case "精选", "精选集", "合辑", "ベスト", "best of", "greatest hits":
		return "Compilation", true
	case "混音", "リミックス":
		return "Remix", true
	case "单曲", "シングル":
		return "Single", true
	case "迷你专辑":
		return "EP", true
	case "录音室专辑":
		return "Album", true
	default:
		if types, ok := NormalizeAlbumTypes([]string{key}); ok {
			return types[0], true
		}
	}
	return "", false
}
