package ingest

import (
	"fmt"
	"maps"
	"testing"
)

func TestOrganizeLocalMediumTitles(t *testing.T) {
	for _, tc := range []struct {
		name, folder string
		titles       [2]string
		want         map[int]string
	}{
		{"碟目录优先", "Disc 1 - Folder Title", [2]string{"Tag Title", "Tag Title"}, map[int]string{1: "Folder Title"}},
		{"同碟标签一致", "CD1", [2]string{"Tag Title", "Tag Title"}, map[int]string{1: "Tag Title"}},
		{"同碟标签冲突", "CD1", [2]string{"Tag Title", "Different Title"}, nil},
		{"部分曲目缺少标签", "CD1", [2]string{"Tag Title", ""}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := "Album/" + tc.folder
			observations := []SourceObservation{
				{RelativePath: "Album/CD2/01.flac", Directory: "Album/CD2", DiscNumber: 2, TrackNumber: 1, Album: "Local Album", Artist: "Local Artist"},
			}
			for i, title := range tc.titles {
				observations = append(observations, SourceObservation{
					RelativePath: fmt.Sprintf("%s/%02d.flac", directory, i+1), Directory: directory,
					Album: "Local Album", Artist: "Local Artist", DiscNumber: 1, TrackNumber: i + 1, MediumTitle: title,
				})
			}
			got := OrganizeObservations(observations)
			if len(got) != 1 || len(got[0].Mediums[1]) != 2 {
				t.Fatalf("期望同一发行的第一碟包含两首曲目，实际候选 %+v", got)
			}
			if !maps.Equal(got[0].MediumTitles, tc.want) {
				t.Errorf("介质标题 = %v，期望 %v", got[0].MediumTitles, tc.want)
			}
		})
	}
}
