package fieldresolve

import (
	"encoding/json"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

var scanPlaceholderName = regexp.MustCompile(`(?i)^(unknown([ _-]*(artist|album))?|<unknown>|未知(歌手|艺人|艺术家|专辑|藝人|藝術家|專輯)?|(audio[ _.-]*)?track[ _.#-]*[0-9]+|音[轨軌][ _.#-]*[0-9]+)$`)

func scanNameFallback(row LayerRow, _ Rows) string {
	var name string
	if json.Unmarshal(row.Value, &name) != nil {
		return ""
	}
	if scanPlaceholderName.MatchString(norm.NFKC.String(strings.Trim(name, " "))) {
		return "placeholder"
	}
	// 较早的决定或观察可能仍保留在库中，只采用与当前原文一致的来源。
	observation := struct {
		Source   string          `json:"source"`
		Selected json.RawMessage `json:"selected"`
		Value    json.RawMessage `json:"value"`
	}{Source: row.Source}
	if len(row.Evidence) > 0 && json.Unmarshal(row.Evidence, &observation) != nil {
		return ""
	}
	switch observation.Source {
	case "garbled", "default_fallback", "display_fallback", "compilation":
		original := observation.Selected
		if original == nil {
			original = observation.Value
		}
		if original != nil {
			var observed string
			if json.Unmarshal(original, &observed) != nil || observed != name {
				return ""
			}
		}
		return "low_trust_source"
	}
	return ""
}
