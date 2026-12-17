package ingest

import (
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/textnorm"
)

// 两个专辑名中，只出现在某张碟、且该碟每首曲目都明确采用的名字可作碟标题。
func separateDiscAlbumTitle(observations []SourceObservation, album FieldDecision) (FieldDecision, map[int]string) {
	titles := map[int]string{}
	discTracks := map[int]int{}
	type occurrence struct {
		title       string
		disc, count int
	}
	byTitle := map[string]occurrence{}
	for _, o := range observations {
		if o.SourceKind == "folder" {
			continue
		}
		disc := observationDiscNumber(o)
		discTracks[disc]++
		if o.InferredFields["album"] {
			continue
		}
		title := metadata.NormalizeValue(albumWithoutDiscMarker(o))
		key := textnorm.MergeKey(title)
		found := byTitle[key]
		if found.count == 0 {
			found.disc, found.title = disc, title
		} else if found.disc != disc || found.title != title {
			found.disc = 0
		}
		found.count++
		byTitle[key] = found
	}
	selectedDisc := 0
	var selectedTitle string
	for _, title := range album.Candidates {
		key := textnorm.MergeKey(title)
		found := byTitle[key]
		if key == "" || found.disc == 0 || found.count != discTracks[found.disc] {
			continue
		}
		// 两张碟都可能是例外时，以已有投票认定专辑名；平票无法区分。
		if selectedDisc != 0 && album.Value == "" {
			return album, titles
		}
		if selectedDisc == 0 || selectedTitle == album.Value {
			selectedDisc, selectedTitle = found.disc, title
		}
	}
	if selectedDisc == 0 {
		return album, titles
	}
	remaining := make([]SourceObservation, 0, len(observations)-discTracks[selectedDisc])
	for _, o := range observations {
		if o.SourceKind == "folder" || observationDiscNumber(o) != selectedDisc {
			remaining = append(remaining, o)
		}
	}
	titles[selectedDisc] = selectedTitle
	return chooseValue(remaining, "title", albumWithoutDiscMarker), titles
}

const perDiscMCNRule = "per_disc_mcn_v1"

func chooseBarcode(observations, tracks []SourceObservation, strictMultidisc bool) FieldDecision {
	get := func(o SourceObservation) string { return o.Barcode }
	if !strictMultidisc || !hasPerDiscMCN(tracks) {
		return chooseValue(observations, "barcode", get)
	}
	// 已逐碟核实的编号全部交给识别，包括平票与超过普通冲突候选上限的套装。
	decision := chooseValueWithLimit(observations, "barcode", get, len(observations))
	decision.Confidence, decision.Action, decision.Reason = "high", "auto_apply", ""
	decision.RuleID = perDiscMCNRule
	return decision
}

func hasPerDiscMCN(tracks []SourceObservation) bool {
	barcodes := map[int]string{}
	for _, o := range tracks {
		value := metadata.NormalizeValue(o.Barcode)
		if value != "" && (o.FieldSources["barcode"] != "cue_sheet" || o.InferredFields["barcode"]) {
			return false
		}
		disc := observationDiscNumber(o)
		if previous, seen := barcodes[disc]; seen && previous != value {
			return false
		}
		barcodes[disc] = value
	}
	var first string
	for _, value := range barcodes {
		if value == "" {
			continue
		}
		if first != "" && value != first {
			return true
		}
		first = value
	}
	return false
}

func corroborateYear(decision *FieldDecision, parentYear int) {
	if parentYear > 0 && decision.Reason == "inconsistent_candidates" && strings.HasPrefix(decision.Value, strconv.Itoa(parentYear)) {
		decision.Confidence, decision.Action, decision.Reason = "high", "auto_apply", ""
	}
}
