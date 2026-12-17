package ingest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func TestOrganizeStrictMultidiscUsesDiscAlbumTitle(t *testing.T) {
	for _, tc := range []struct {
		name, thirdDirectory, mediumTag, want string
	}{
		{"只用逐碟专辑标签", "CD3", "", "Live Session"},
		{"碟标题标签优先", "CD3", "Tagged Disc", "Tagged Disc"},
		{"碟目录标题优先", "CD3 - Named Disc", "Tagged Disc", "Named Disc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations []SourceObservation
			for i, name := range []string{"CD1", "CD2", tc.thirdDirectory} {
				dir := "Box/" + name
				album, medium := "Studio Album", ""
				if i == 2 {
					album, medium = "Live Session", tc.mediumTag
				}
				for track := 1; track <= 2; track++ {
					observations = append(observations, SourceObservation{
						RelativePath: fmt.Sprintf("%s/%02d.flac", dir, track), Directory: dir,
						DiscNumber: i + 1, TrackNumber: track, Artist: "Artist", Album: album, MediumTitle: medium,
					})
				}
			}
			c := organizeSingleCandidate(t, observations...)
			if c.Anchor.Kind != CandidateMultiDisc || c.Title != "Studio Album" || len(c.MediumTitles) != 1 || c.MediumTitles[3] != tc.want {
				t.Fatalf("候选类型 = %s，专辑名 = %q，碟标题 = %v，期望第 3 碟的标题为 %q", c.Anchor.Kind, c.Title, c.MediumTitles, tc.want)
			}
			d := requireMultidiscDecision(t, c, "title")
			if d.Action != "auto_apply" || d.Confidence != "high" || d.Reason != "" || !slices.Equal(d.Candidates, []string{"Studio Album"}) {
				t.Errorf("专辑名决定应只有专辑标签：%+v", d)
			}
		})
	}
}

func TestOrganizeStrictMultidiscBarcodeVotes(t *testing.T) {
	barcodes := []string{"0190295000001", "0190295000002"}
	for _, tc := range []struct {
		name, secondSource string
		secondTracks       int
		value, action      string
		reason             string
	}{
		{"逐碟 MCN 多数票", "cue_sheet", 1, barcodes[0], "auto_apply", ""},
		{"逐碟 MCN 平票", "cue_sheet", 2, "", "auto_apply", ""},
		{"普通标签条码冲突", "flac_vorbis_comment", 1, barcodes[0], "uncertain_apply", "inconsistent_candidates"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations []SourceObservation
			for i, count := range []int{2, tc.secondTracks} {
				dir := fmt.Sprintf("Box/CD%d", i+1)
				source := []string{"cue_sheet", tc.secondSource}[i]
				for track := 1; track <= count; track++ {
					observations = append(observations, SourceObservation{
						RelativePath: fmt.Sprintf("%s/%02d.flac", dir, track), Directory: dir,
						DiscNumber: i + 1, TrackNumber: track, Album: "Album", Artist: "Artist",
						Barcode: barcodes[i], FieldSources: map[string]string{"barcode": source},
					})
				}
			}
			c := organizeSingleCandidate(t, observations...)
			d := requireMultidiscDecision(t, c, "barcode")
			candidates := slices.Clone(d.Candidates)
			slices.Sort(candidates)
			if c.Anchor.Kind != CandidateMultiDisc || c.Barcode != tc.value || d.Value != tc.value ||
				d.Action != tc.action || d.Reason != tc.reason || !slices.Equal(candidates, barcodes) {
				t.Fatalf("候选类型 = %s，条码 = %q，决定 = %+v，期望 %q / %s / %q，候选 %v",
					c.Anchor.Kind, c.Barcode, d, tc.value, tc.action, tc.reason, barcodes)
			}
		})
	}
}

func TestOrganizeStrictMultidiscMissingDiscMCN(t *testing.T) {
	const first, second, third = "0190295000001", "0190295000002", "0190295000003"
	for _, tc := range []struct {
		name       string
		discs      [][]string
		fromTags   bool
		rule       string
		action     string
		reason     string
		candidates []string
	}{
		{"一碟完全缺号", [][]string{{first, first}, {second}, {third}, {"", ""}}, false,
			"per_disc_mcn_v1", "auto_apply", "", []string{first, second, third}},
		{"同碟有号也有空", [][]string{{first, first}, {second}, {third, ""}, {"", ""}}, false,
			"majority_v1", "uncertain_apply", "inconsistent_candidates", []string{first, second, third}},
		{"有号的碟共用唯一值", [][]string{{first, first}, {first}, {first}, {"", ""}}, false,
			"majority_v1", "auto_apply", "", []string{first}},
		{"两碟共用编号", [][]string{{first, first}, {second}, {third}, {first, first}}, false,
			"per_disc_mcn_v1", "auto_apply", "", []string{first, second, third}},
		{"编号来自音频标签", [][]string{{first, first}, {second}, {third}, {"", ""}}, true,
			"majority_v1", "uncertain_apply", "inconsistent_candidates", []string{first, second, third}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "cue_sheet"
			if tc.fromTags {
				source = "flac_vorbis_comment"
			}
			var observations []SourceObservation
			for i, barcodes := range tc.discs {
				dir := fmt.Sprintf("Box/CD%d", i+1)
				for j, barcode := range barcodes {
					o := SourceObservation{
						RelativePath: fmt.Sprintf("%s/%02d.flac", dir, j+1), Directory: dir,
						DiscNumber: i + 1, TrackNumber: j + 1, Album: "Album", Artist: "Artist", Barcode: barcode,
					}
					if barcode != "" {
						o.FieldSources = map[string]string{"barcode": source}
					}
					observations = append(observations, o)
				}
			}
			c := organizeSingleCandidate(t, observations...)
			d := requireMultidiscDecision(t, c, "barcode")
			if c.Anchor.Kind != CandidateMultiDisc || c.Barcode != first || d.Value != first ||
				d.RuleID != tc.rule || d.Action != tc.action || d.Reason != tc.reason || !slices.Equal(d.Candidates, tc.candidates) {
				t.Fatalf("多碟条码 = %q，决定 = %+v，期望 %s / %s / %q，候选 %v",
					c.Barcode, d, tc.rule, tc.action, tc.reason, tc.candidates)
			}
		})
	}
}

func TestOrganizeStrictMultidiscFolderCorroboratesYearAndDate(t *testing.T) {
	for _, tc := range []struct {
		name, parent               string
		secondTracks               int
		year, date, action, reason string
	}{
		{"父目录与标签多数票一致", "Artist - Album (1989)", 1, "1989", "1989-06-07", "auto_apply", ""},
		{"父目录与标签多数票不一致", "Artist - Album (1990)", 1, "1989", "1989-06-07", "uncertain_apply", "inconsistent_candidates"},
		{"父目录不打破平票", "Artist - Album (1989)", 2, "", "", "uncertain_apply", "tied_candidates"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations []SourceObservation
			for i, count := range []int{2, tc.secondTracks} {
				year := []int{1989, 2021}[i]
				dir := fmt.Sprintf("%s/CD%d", tc.parent, i+1)
				for track := 1; track <= count; track++ {
					observations = append(observations, SourceObservation{
						RelativePath: fmt.Sprintf("%s/%02d.flac", dir, track), Directory: dir,
						DiscNumber: i + 1, TrackNumber: track, Album: "Album", Artist: "Artist", Year: year,
						ScanTags: &metadata.ScanTags{ReleaseDate: &metadata.ScanDate{Year: year, Month: 6, Day: 7}},
					})
				}
			}
			c := organizeSingleCandidate(t, observations...)
			if c.Anchor.Kind != CandidateMultiDisc {
				t.Fatalf("候选类型 = %s，期望严格多碟", c.Anchor.Kind)
			}
			for _, field := range []struct {
				name, value string
				candidates  []string
			}{
				{"year", tc.year, []string{"1989", "2021"}},
				{"release_date", tc.date, []string{"1989-06-07", "2021-06-07"}},
			} {
				d := requireMultidiscDecision(t, c, field.name)
				candidates := slices.Clone(d.Candidates)
				slices.Sort(candidates)
				if d.Value != field.value || d.Action != tc.action || d.Reason != tc.reason || !slices.Equal(candidates, field.candidates) {
					t.Errorf("%s 决定 = %+v，期望 %q / %s / %q，候选 %v",
						field.name, d, field.value, tc.action, tc.reason, field.candidates)
				}
			}
		})
	}
}

func requireMultidiscDecision(t *testing.T, c OrganizedCandidate, field string) FieldDecision {
	t.Helper()
	i := slices.IndexFunc(c.Decisions, func(d FieldDecision) bool { return d.Field == field })
	if i < 0 {
		t.Fatalf("缺少 %s 的字段决定", field)
	}
	return c.Decisions[i]
}
