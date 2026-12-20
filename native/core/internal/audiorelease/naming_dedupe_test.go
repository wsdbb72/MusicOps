package audiorelease

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestTrackNameDropsTrackPrefix(t *testing.T) {
	if got := trackName(1, "Title", "flac"); got != "Title.flac" {
		t.Fatalf("trackName = %q, want %q", got, "Title.flac")
	}
	if got := trackName(12, "Another", "mp3"); got != "Another.mp3" {
		t.Fatalf("trackName = %q, want %q", got, "Another.mp3")
	}
	if got := duplicateTrackName("Title", "flac", 2); got != "Title (2).flac" {
		t.Fatalf("duplicateTrackName = %q", got)
	}
}

func TestReleaseDropsTrackPrefixAndSuffixesDuplicateTitlesDeterministically(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "first.wav", wav(16))
	writeSource(t, incoming, "second.wav", wav(32))
	writeSource(t, incoming, "third.wav", wav(48))
	firstReq := Request{
		RequestID: "rel-dup-1", RootID: "root-dup", Artist: "Artist", Album: "Album", Title: "Shared", Track: 1,
		SourceName: "first.wav", Incoming: incoming, Library: library,
	}
	secondReq := firstReq
	secondReq.RequestID, secondReq.Track, secondReq.SourceName = "rel-dup-2", 2, "second.wav"
	thirdReq := firstReq
	thirdReq.RequestID, thirdReq.Track, thirdReq.SourceName = "rel-dup-3", 3, "third.wav"

	first, err := Release(context.Background(), engine, firstReq)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Release(context.Background(), engine, secondReq)
	if err != nil {
		t.Fatal(err)
	}
	third, err := Release(context.Background(), engine, thirdReq)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(library, "Artist", "Album")
	want := []string{"Shared.wav", "Shared (2).wav", "Shared (3).wav"}
	_ = first
	_ = second
	_ = third
	requests := []Request{firstReq, secondReq, thirdReq}
	bodies := [][]byte{wav(16), wav(32), wav(48)}
	for i, name := range want {
		path := filepath.Join(folder, name)
		gotPath, found, err := PathFor(engine, requests[i].RequestID)
		if err != nil || !found || gotPath != path {
			t.Fatalf("release %d PathFor = %q found=%v err=%v, want %q", i+1, gotPath, found, err, path)
		}
		body, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(body, bodies[i]) {
			t.Fatalf("release %d bytes at %s = %d err=%v", i+1, path, len(body), err)
		}
		again, err := Release(context.Background(), engine, requests[i])
		if err != nil || !again.Replayed {
			t.Fatalf("release %d replay = %+v err=%v", i+1, again, err)
		}
		againPath, found, err := PathFor(engine, requests[i].RequestID)
		if err != nil || !found || againPath != path {
			t.Fatalf("release %d replay PathFor = %q found=%v err=%v, want %q", i+1, againPath, found, err, path)
		}
	}
}

func TestReleaseDuplicateTitleSuffixStableWithoutReceipt(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "first.wav", wav(16))
	writeSource(t, incoming, "second.wav", wav(32))
	firstReq := Request{
		RequestID: "rel-stable-1", RootID: "root-stable", Artist: "Artist", Album: "Album", Title: "Same", Track: 1,
		SourceName: "first.wav", Incoming: incoming, Library: library,
	}
	secondReq := firstReq
	secondReq.RequestID, secondReq.Track, secondReq.SourceName = "rel-stable-2", 2, "second.wav"
	if _, err := Release(context.Background(), engine, firstReq); err != nil {
		t.Fatal(err)
	}
	second, err := Release(context.Background(), engine, secondReq)
	if err != nil {
		t.Fatalf("second release = %+v err=%v", second, err)
	}
	secondPath, found, err := PathFor(engine, secondReq.RequestID)
	if err != nil || !found || filepath.Base(secondPath) != "Same (2).wav" {
		t.Fatalf("second path = %q found=%v err=%v", secondPath, found, err)
	}
	// 即使重新发布前丢失了第二条记录（文件仍在），同一音轨再次发布也必须
	// 命中同一个重名后缀路径，而不是抢占干净文件名。
	if err := RemoveIndexed(engine, secondReq.RequestID, secondReq.RootID, secondReq.Track); err != nil {
		t.Fatal(err)
	}
	again, err := Release(context.Background(), engine, secondReq)
	if err != nil {
		t.Fatalf("republish = %+v err=%v", again, err)
	}
	againPath, found, err := PathFor(engine, secondReq.RequestID)
	if err != nil || !found || againPath != secondPath {
		t.Fatalf("republished path = %q, want %q (found=%v err=%v)", againPath, secondPath, found, err)
	}
	cleanPath := filepath.Join(library, "Artist", "Album", "Same.wav")
	cleanBody, err := os.ReadFile(cleanPath)
	if err != nil || !bytes.Equal(cleanBody, wav(16)) {
		t.Fatalf("clean path was overwritten: bytes=%d err=%v", len(cleanBody), err)
	}
}

func TestRecordPublishedAcceptsDuplicateTitleSuffix(t *testing.T) {
	engine, _, library := openRelease(t)
	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	placed := filepath.Join(folder, "Title (2).wav")
	if err := os.WriteFile(placed, wav(40), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := RecordPublished(context.Background(), engine, PublishedInput{
		RequestID: "pub-dup-2", RootID: "root-1", Artist: "Artist", Album: "Album", Title: "Title", Track: 2,
		Path: placed, Library: library,
	})
	if err != nil || !got.LibraryPublished {
		t.Fatalf("suffixed RecordPublished = %+v err=%v", got, err)
	}
	if gotPath, found, err := PathFor(engine, "pub-dup-2"); err != nil || !found || gotPath != placed {
		t.Fatalf("suffixed RecordPublished path = %q found=%v err=%v", gotPath, found, err)
	}
	legacy := filepath.Join(folder, "02 Title.wav")
	if err := os.WriteFile(legacy, wav(44), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordPublished(context.Background(), engine, PublishedInput{
		RequestID: "pub-legacy", RootID: "root-2", Artist: "Artist", Album: "Album", Title: "Title", Track: 2,
		Path: legacy, Library: library,
	}); err == nil {
		t.Fatal("legacy prefixed filename was accepted for a new publication")
	}
	invalid := filepath.Join(folder, "Title (1).wav")
	if err := os.WriteFile(invalid, wav(48), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordPublished(context.Background(), engine, PublishedInput{
		RequestID: "pub-invalid", RootID: "root-3", Artist: "Artist", Album: "Album", Title: "Title", Track: 2,
		Path: invalid, Library: library,
	}); err == nil {
		t.Fatal("invalid duplicate suffix was accepted")
	}
}

func TestRecoveryHintMatchesLegacyAndCleanNames(t *testing.T) {
	cases := []struct {
		name, hint string
		track      int
		want       bool
	}{
		{"01 Title.wav", "01 Title.wav", 1, true},
		{"03 Title.wav", "Title.wav", 3, true},
		{"Title.wav", "03 Title.wav", 3, true},
		{"Title.wav", "Title.wav", 3, true},
		{"Other.wav", "Title.wav", 3, false},
	}
	for _, tc := range cases {
		if got := recoveryHintMatches(tc.name, tc.hint, fmt.Sprintf("%02d ", tc.track)); got != tc.want {
			t.Fatalf("recoveryHintMatches(%q, %q, track=%d)=%v, want %v", tc.name, tc.hint, tc.track, got, tc.want)
		}
	}
}

func TestRecoverPublishedMatchesCleanAndLegacyHintForms(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fileName   string
		sourceName string
		track      int
	}{
		{"clean file with legacy prefixed hint", "Clean Song.wav", "01 Clean Song.wav", 1},
		{"clean file with clean hint", "Clean Song.wav", "Clean Song.wav", 1},
		{"legacy file with clean hint", "03 Legacy Song.wav", "Legacy Song.wav", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, library := openRelease(t)
			body := wav(24)
			path := filepath.Join(library, "Artist", "Album", tc.fileName)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			recovered, err := RecoverPublished(context.Background(), engine, RecoverInput{
				RequestID: "recover-hint", RootID: "root-hint", Track: tc.track,
				SHA256: hex.EncodeToString(sum[:]), Format: "wav", SourceName: tc.sourceName, Library: library,
			})
			if err != nil {
				t.Fatalf("RecoverPublished failed: %v", err)
			}
			gotPath, found, err := PathFor(engine, "recover-hint")
			if err != nil || !found || gotPath != path {
				t.Fatalf("recovered path = %q found=%v err=%v, want %q", gotPath, found, err, path)
			}
			if recovered.SHA256 != hex.EncodeToString(sum[:]) {
				t.Fatalf("recovered digest mismatch: %+v", recovered)
			}
		})
	}
}
