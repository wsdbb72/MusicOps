package ingest

import (
	"bytes"
	"image"
	"image/png"
	"path"
	"testing"
)

func artworkPriorityObservation(t *testing.T, relativePath, album string, width int, deferred bool) SourceObservation {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, width, 1))); err != nil {
		t.Fatalf("生成合成封面：%v", err)
	}
	observation := SourceObservation{
		RelativePath: relativePath, Directory: path.Dir(relativePath), Album: album,
		Title: relativePath, Artist: "测试艺人", SourceKind: "flac_vorbis_comment",
		Artwork: data.Bytes(), ArtworkMIME: "image/png", ArtworkRelativePath: relativePath,
		ArtworkDeferred: deferred,
	}
	if deferred {
		observation.Artwork = nil
	}
	return observation
}

func organizeSingleCandidate(t *testing.T, observations ...SourceObservation) OrganizedCandidate {
	t.Helper()
	candidates := OrganizeObservations(observations)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1: %#v", len(candidates), candidates)
	}
	return candidates[0]
}

func observation(path, title string, position int) SourceObservation {
	return SourceObservation{RelativePath: path, Directory: "album", Album: "Album", Artist: "Artist", Title: title, TrackNumber: position, DiscNumber: 1, SourceKind: "physical"}
}
