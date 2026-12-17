package sources

import (
	"context"
	"slices"
	"testing"
)

type albumPageFinder struct {
	AlbumFinder
	t       *testing.T
	pages   map[string]AlbumTracksPage
	cursors []string
}

func (f *albumPageFinder) AlbumTracks(_ context.Context, albumID, cursor string) (AlbumTracksPage, error) {
	f.t.Helper()
	page, ok := f.pages[cursor]
	if !ok || albumID != "album-12" {
		f.t.Fatalf("意外的曲表请求：专辑 %q，游标 %q", albumID, cursor)
	}
	f.cursors = append(f.cursors, cursor)
	return page, nil
}

func TestReadAlbumCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name       string
		maxPages   int
		total      int
		discTracks int
		lastDone   bool
		complete   bool
		cursors    []string
		wantTracks int
	}{
		{"读全", 4, 2, 2, true, true, []string{"", "page-2"}, 2},
		{"达到页数上限仍有游标", 1, 2, 2, true, false, []string{""}, 1},
		{"末页无游标且未读全", 4, 2, 2, false, false, []string{"", "page-2"}, 2},
		{"发行曲数与实际行数不符", 4, 3, 2, true, false, []string{"", "page-2"}, 2},
		{"碟片曲数与实际行数不符", 4, 2, 3, true, false, []string{"", "page-2"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finder := &albumPageFinder{t: t, pages: map[string]AlbumTracksPage{
				"": {
					AlbumID: "album-12", SourceURL: "https://fixture.invalid/albums/12", TotalDiscs: 1, TotalTracks: tc.total, NextCursor: "page-2",
					Media: []AlbumMedium{{Position: 1, TrackCount: tc.discTracks, Tracks: []AlbumTrack{{ExternalID: "2", TrackNumber: 2, Title: "第二首"}}}},
				},
				"page-2": {
					AlbumID: "album-12", TotalDiscs: 1, TotalTracks: tc.total, Complete: tc.lastDone,
					Media: []AlbumMedium{{Position: 1, TrackCount: tc.discTracks, Tracks: []AlbumTrack{{ExternalID: "1", TrackNumber: 1, Title: "第一首"}}}},
				},
			}}
			got, err := ReadAlbum(t.Context(), finder, "album-12", tc.maxPages)
			if err != nil || got.Complete != tc.complete || got.ID != "album-12" || got.TotalTracks != tc.total ||
				got.SourceURL != "https://fixture.invalid/albums/12" || len(got.Media) != 1 || len(got.Media[0].Tracks) != tc.wantTracks ||
				!slices.Equal(finder.cursors, tc.cursors) {
				t.Fatalf("分页合并有误，实际 %+v，游标 %q，错误 %v", got, finder.cursors, err)
			}
			if tc.wantTracks == 2 && (got.Media[0].Tracks[0].ID != "1" || got.Media[0].Tracks[1].ID != "2") {
				t.Errorf("同碟跨页的曲目应按位置排序，实际 %+v", got.Media[0].Tracks)
			}
		})
	}
}
