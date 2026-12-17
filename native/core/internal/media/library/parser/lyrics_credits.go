package parser

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

var lyricsCreditHan = regexp.MustCompile(`\p{Han}+`)
var lyricsCreditLatin = regexp.MustCompile(`[\p{Latin}][\p{Latin} -]*`)

// addLyricsCredits 只读取规范化歌词开头的连续署名块，标签署名按角色整体优先。
func addLyricsCredits(observation *AudioObservation) {
	tagRoles := make(map[string]bool)
	for _, credit := range observation.Credits {
		if credit.Source == "" || credit.Source == "tag" {
			tagRoles[credit.Role] = true
		}
	}
	canSkipTitle := observation.Title != ""
	titlePattern := regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(observation.Title) + `(?:$|[\s\p{Z}\x{0085}\v]+[-–—][\s\p{Z}\x{0085}\v]+)`)
	for index, line := range strings.Split(observation.Lyrics, "\n") {
		if index >= 30 {
			break
		}
		line = strings.TrimSpace(line)
		for strings.HasPrefix(line, "[") {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				break
			}
			line = strings.TrimSpace(line[end+1:])
		}
		if line == "" {
			continue
		}
		if canSkipTitle && titlePattern.MatchString(line) {
			canSkipTitle = false
			continue
		}
		colon := strings.IndexAny(line, ":：")
		if colon < 0 || utf8.RuneCountInString(line[:colon]) < 1 || utf8.RuneCountInString(line[:colon]) > 16 {
			break
		}
		_, width := utf8.DecodeRuneInString(line[colon:])
		raw := strings.TrimSpace(line[colon+width:])
		var assignments []metadata.RoleAssignment
		for _, label := range strings.FieldsFunc(line[:colon], func(r rune) bool { return r == '/' || r == '、' || r == '&' }) {
			assignments = append(assignments, lyricsLabelRoles(strings.TrimSpace(label))...)
		}
		if len(assignments) == 0 {
			break
		}
		canSkipTitle = false
		for _, name := range splitCreditNames(raw) {
			name = lyricsCreditName(name)
			if name == "" {
				continue
			}
			for _, assignment := range assignments {
				if !tagRoles[assignment.Role] {
					observation.Credits = append(observation.Credits, metadata.Credit{Role: assignment.Role, Name: name, Detail: assignment.Detail, Source: "lyrics"})
				}
			}
		}
	}
}

var lyricsGroupMember = regexp.MustCompile(`^([^:：]+)[:：]([^:：]+)$`)

func lyricsCreditName(name string) string {
	if parts := lyricsGroupMember.FindStringSubmatch(name); parts != nil && strings.TrimSpace(parts[1]) != "" && strings.TrimSpace(parts[2]) != "" {
		name = strings.TrimSpace(parts[2])
	}
	if person, _, found := strings.Cut(name, "@"); found && strings.TrimSpace(person) != "" {
		name = strings.TrimSpace(person)
	}
	switch strings.ToLower(name) {
	case "无", "暂无", "n/a", "none":
		return ""
	}
	if metadata.FieldAuthenticity("artist", name, "lyrics", false, false) == metadata.Placeholder {
		return ""
	}
	return name
}

func lyricsLabelRoles(label string) []metadata.RoleAssignment {
	if assignments := lyricsExactLabelRoles(label); len(assignments) > 0 {
		return assignments
	}
	for _, pattern := range []*regexp.Regexp{lyricsCreditHan, lyricsCreditLatin} {
		for _, fragment := range pattern.FindAllString(label, -1) {
			if assignments := lyricsExactLabelRoles(strings.TrimSpace(fragment)); len(assignments) > 0 {
				return assignments
			}
		}
	}
	return nil
}

func lyricsExactLabelRoles(label string) []metadata.RoleAssignment {
	assignments := metadata.MapCreditRole(label)
	if len(assignments) == 0 {
		assignments = metadata.MapInstrument(label)
	}
	for i := range assignments {
		if assignments[i].Detail != "" {
			assignments[i].Detail = metadata.BoundedCreditDetail(label)
		}
	}
	return assignments
}
