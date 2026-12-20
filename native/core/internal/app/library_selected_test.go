package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
	"github.com/wsdbb72/MusicOps/native/core/internal/qbittorrent"
	"github.com/wsdbb72/MusicOps/native/core/internal/reviewmatch"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestUpgradeSelectsOnlyMatchingRealFLAC(t *testing.T) {
	plan := downloadPlan{UpgradeTracks: []localWorkflowTrack{{Title: "Song", Artist: "Artist", Album: "Album", Codec: "mp3"}}}
	dir := t.TempDir()
	raw, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Title: "Song", Artist: "Artist", Album: "Album"})
	if err != nil {
		t.Fatal(err)
	}
	tags, err := flactags.ReadBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	plan.UpgradeTracks[0].Duration = float64(tags.StreamInfo.TotalSamples) / float64(tags.StreamInfo.SampleRate)
	if err = os.WriteFile(filepath.Join(dir, "song.flac"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	set := qbittorrent.Metainfo{Files: []qbittorrent.MetainfoFile{{Path: "song.flac"}, {Path: "other.mp3"}}}
	got, err := selectUpgradeTracks(plan, set, dir)
	if err != nil || len(got) != 1 || !got["song.flac"] {
		t.Fatal(got, err)
	}
	plan.UpgradeTracks[0].Duration += 30
	if _, err := selectUpgradeTracks(plan, set, dir); err == nil {
		t.Fatal("a different recording was accepted")
	}
	plan.UpgradeTracks[0].Codec = "invalid"
	plan.UpgradeTracks[0].Duration = 0
	got, err = selectUpgradeTracks(plan, set, dir)
	if err != nil || len(got) != 1 || !got["song.flac"] {
		t.Fatalf("corrupt source without duration did not select the exact FLAC: %v %v", got, err)
	}
}

func TestUpgradeDoesNotTreatContainerChangeAsImprovement(t *testing.T) {
	plan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{{Codec: "flac"}}}
	if localUpgradeAdmits(plan, reviewmatch.Hit{Format: "FLAC"}) {
		t.Fatal("unproven upgrade")
	}
	plan.LibraryTracks[0].Codec = "mp3"
	if localUpgradeAdmits(plan, reviewmatch.Hit{Format: "MP3"}) || !localUpgradeAdmits(plan, reviewmatch.Hit{Format: "FLAC"}) {
		t.Fatal("format gate failed")
	}
	plan.LibraryTracks[0].Codec = "invalid"
	if !localUpgradeAdmits(plan, reviewmatch.Hit{Format: "FLAC"}) {
		t.Fatal("corrupt source was not eligible for exact replacement")
	}
}

func TestLossyFLACProvenanceAlsoRecognizesLegacyMarker(t *testing.T) {
	if !isLossyFLACProvenance("Lossy source: Gequbao/Kuwo MP3 128 kbps; stored at 30 kHz") {
		t.Fatal("legacy lossy marker was not recognized")
	}
	if isLossyFLACProvenance("MusicOps source=joox-lossless") {
		t.Fatal("lossless provenance was marked lossy")
	}
}

func TestAppendMusicOpsSourceCommentPlacesMarkerAtBottom(t *testing.T) {
	got := appendMusicOpsSourceComment(nil, "MusicOps source=netease-lossy")
	if len(got) != 1 || got[0] != "MusicOps source=netease-lossy" {
		t.Fatalf("empty existing = %#v", got)
	}
	got = appendMusicOpsSourceComment(
		[]string{"专辑制作背景：2024 年发行\nMusicOps source=old-lossy", "附注：母带版本"},
		"MusicOps source=qobuz format=27",
	)
	want := "专辑制作背景：2024 年发行\n附注：母带版本\nMusicOps source=qobuz format=27"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %#v, want %q", got, want)
	}
	lossy := appendMusicOpsSourceComment([]string{"原有简介"}, "MusicOps source=netease-lossy")
	if !isLossyFLACProvenance(lossy[0]) {
		t.Fatalf("appended lossy comment not recognized: %q", lossy[0])
	}
}

func TestLossyNeteaseFLACContainerRemainsUpgradeEligible(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	path := filepath.Join(t.TempDir(), "song.flac")
	command := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-metadata", "artist=Artist", "-metadata", "album=Album", "-metadata", "title=Song", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate FLAC: %v %s", err, output)
	}
	tags, err := flactags.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tags.Raw["COMMENT"] = []string{"MusicOps source=netease-lossy"}
	if err := flactags.Write(path, *tags); err != nil {
		t.Fatal(err)
	}
	track, err := probeLocalWorkflowTrack(context.Background(), path)
	if err != nil || track.Codec != "flac-lossy" || !isLossyUpgradeSource(track.Codec) {
		t.Fatal(track, err)
	}
}

func TestLocalWorkflowIdentityFromPathRecoversRepairCandidates(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		artist, album string
		title         string
	}{
		{
			name: "flat artist album folder", path: filepath.Join("library", "Katy Perry - Prism", "09 Ghost.flac"),
			artist: "Katy Perry", album: "Prism", title: "Ghost",
		},
		{
			name: "nested artist album folder", path: filepath.Join("library", "周慧敏", "离开忧郁的习惯", "周慧敏 - 陪在你身边.flac"),
			artist: "周慧敏", album: "离开忧郁的习惯", title: "陪在你身边",
		},
		{
			name: "compilation album folder", path: filepath.Join("library", "Various Artists - One Day OST", "06. Rocks.flac"),
			artist: "Various Artists", album: "One Day OST", title: "Rocks",
		},
		{
			name: "track number without separating space", path: filepath.Join("library", "苏打绿 - 十年一刻", "16.I Don't Care (苏打绿版).flac"),
			artist: "苏打绿", album: "十年一刻", title: "I Don't Care (苏打绿版)",
		},
		{
			name: "per-track artist in compilation name", path: filepath.Join("library", "Various - Kamen Rider", "01. Artist - Song.flac"),
			artist: "Artist", album: "Kamen Rider", title: "Song",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			artist, album, title, ok := localWorkflowIdentityFromPath(test.path)
			if !ok || artist != test.artist || album != test.album || title != test.title {
				t.Fatalf("identity=(%q,%q,%q,%v)", artist, album, title, ok)
			}
		})
	}
}

func TestCorruptFLACPathStillCreatesUpgradeIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Artist - Album")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "03 Song.flac")
	if err := os.WriteFile(path, make([]byte, 128), 0o600); err != nil {
		t.Fatal(err)
	}
	track, err := localWorkflowTrackFromPath(path, "invalid", 0)
	if err != nil || track.Artist != "Artist" || track.Album != "Album" || track.Title != "Song" || track.Codec != "invalid" {
		t.Fatalf("track=%+v err=%v", track, err)
	}
	if !isLossyUpgradeSource(track.Codec) {
		t.Fatal("corrupt FLAC was not eligible for replacement")
	}
}

func TestCorruptFLACIdentityErrorNamesExactPath(t *testing.T) {
	path := filepath.Join("broken.flac")
	_, err := localWorkflowTrackFromPath(path, "invalid", 0)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("identity error must identify %q: %v", path, err)
	}
}

func TestTransientProbeFailureIsNotTreatedAsCorruption(t *testing.T) {
	for _, message := range []string{"Access is denied.", "sharing violation", "The process cannot access the file because it is being used by another process."} {
		if !transientAudioProbeFailure(errors.New(message)) {
			t.Fatalf("transient failure was treated as corruption: %q", message)
		}
	}
	if transientAudioProbeFailure(errors.New("invalid data found when processing input")) {
		t.Fatal("a genuine decode failure was treated as transient")
	}
}

func TestLibrarySelectionBuildsDurableSnapshotPlan(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	music := httptest.NewServer(http.NotFoundHandler())
	defer music.Close()
	client := musicbrainz.NewClient()
	client.BaseURL = music.URL
	withCatalogClient(t, client)
	application := newApp(t)
	library := t.TempDir()
	path := filepath.Join(library, "song.flac")
	if out, err := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-metadata", "artist=Example Artist", "-metadata", "album=Example Album", "-metadata", "title=Example Song", path).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	r := post(t, application, "/v1/library/workflow", map[string]any{"scene": "expand", "path": path, "confirmed": true})
	id, _ := r["job_id"].(string)
	if id == "" || r["started"] != true || r["downloaded"] != false {
		t.Fatal(r)
	}
	deadline := time.Now().Add(20 * time.Second)
	var job *workflow.Job
	for time.Now().Before(deadline) {
		job, _ = application.flows.Job(id)
		if job != nil && job.SearchJobID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job == nil || job.SearchJobID == "" {
		t.Fatalf("local identity did not advance to search: %+v", job)
	}
	raw, found, err := application.tasks.Data(job.SearchJobID, "arguments", 0)
	var plan SearchPlan
	if err != nil || !found || json.Unmarshal(raw, &plan) != nil || len(plan.LibraryTracks) != 1 || plan.ExpectedTitle != "Example Album" {
		t.Fatal(plan, found, err)
	}
	if !plan.Identity.IdentityConfirmed || plan.Identity.Source != "local-library" || !plan.StreamingEnabled {
		t.Fatalf("local identity plan=%+v", plan.Identity)
	}
}

func TestLosslessSourcesAreNotBlindlyReplacedByLowerResolutionFLAC(t *testing.T) {
	for _, codec := range []string{"ape", "wav", "alac", "pcm_s16le", "pcm_s24le", "pcm_s32le"} {
		if isLossyUpgradeSource(codec) {
			t.Fatalf("lossless source %q was treated as a blind downgrade candidate", codec)
		}
	}
	for _, codec := range []string{"invalid", "mp3", "aac", "flac-lossy"} {
		if !isLossyUpgradeSource(codec) {
			t.Fatalf("lossy source %q was not eligible for replacement", codec)
		}
	}
}

func TestLibraryWorkflowExpandAcceptsMultiArtistAlbum(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	folder := filepath.Join(library, "Various Artists", "Shared Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	artists := []string{"Artist One", "Artist Two"}
	paths := make([]string, 0, len(artists))
	for i, artist := range artists {
		path := filepath.Join(folder, fmt.Sprintf("%02d Song.mp3", i+1))
		command := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
			"-metadata", "artist="+artist, "-metadata", "album_artist=Various Artists", "-metadata", "album=Shared Album", "-metadata", fmt.Sprintf("title=Song %d", i+1), path)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatal(err, string(output))
		}
		paths = append(paths, path)
	}
	result := post(t, application, "/v1/library/workflow", map[string]any{"scene": "expand", "paths": paths, "confirmed": true, "key": "multi-artist-expand"})
	id, _ := result["job_id"].(string)
	if id == "" || result["started"] != true {
		t.Fatal(result)
	}
	deadline := time.Now().Add(60 * time.Second)
	var job *workflow.Job
	for time.Now().Before(deadline) {
		job, _ = application.flows.Job(id)
		if job != nil && job.SearchJobID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job == nil || job.SearchJobID == "" {
		t.Fatalf("multi-artist album did not advance to search: %+v", job)
	}
	raw, found, err := application.tasks.Data(job.SearchJobID, "arguments", 0)
	var plan SearchPlan
	if err != nil || !found || json.Unmarshal(raw, &plan) != nil {
		t.Fatal(found, err)
	}
	if plan.ExpectedArtist != "Various Artists" || plan.AlbumArtist != "Various Artists" || len(plan.LibraryTracks) != 2 || plan.LibraryTracks[0].Artist == plan.LibraryTracks[1].Artist {
		t.Fatalf("multi-artist plan = %+v", plan)
	}
}

// 16bit/44.1kHz 无损 FLAC 在开启 16-bit 追升 Hi-Res 时进入升级池，
// 24bit/96kHz 已是 Hi-Res 不再重复升级；关闭开关时无损不进入升级池。
func TestLocalTrackHiResUpgradeEligibility(t *testing.T) {
	dir := t.TempDir()
	cdPath := filepath.Join(dir, "cd.flac")
	if err := os.WriteFile(cdPath, flacWithDuration(t, 60), 0o600); err != nil {
		t.Fatal(err)
	}
	hiResPath := filepath.Join(dir, "hires.flac")
	raw := flacWithDuration(t, 60)
	// streaminfo 打包在字节 8+10..8+18；样本率 96kHz、位深 24bit。
	if err := os.WriteFile(hiResPath, hiResFLACBytes(t, raw, 96000, 24), 0o600); err != nil {
		t.Fatal(err)
	}
	cd := localWorkflowTrack{Path: cdPath, Codec: "flac"}
	hires := localWorkflowTrack{Path: hiResPath, Codec: "flac"}
	lossy := localWorkflowTrack{Path: cdPath, Codec: "mp3"}
	if !localTrackNeedsHiResUpgrade(cd) || localTrackNeedsHiResUpgrade(hires) {
		t.Fatalf("needsHiRes: cd=%v hires=%v", localTrackNeedsHiResUpgrade(cd), localTrackNeedsHiResUpgrade(hires))
	}
	if !localTrackUpgradeEligible(cd, true) || localTrackUpgradeEligible(cd, false) {
		t.Fatal("hi-res toggle did not gate FLAC16 upgrade eligibility")
	}
	if localTrackUpgradeEligible(hires, true) || !localTrackUpgradeEligible(lossy, false) {
		t.Fatal("already-hires or lossy eligibility wrong")
	}
	plan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{cd}}
	if !localUpgradeAdmits(plan, reviewmatch.Hit{Format: "FLAC"}) {
		t.Fatal("FLAC16 track should admit FLAC upgrade when hi-res upgrade enabled")
	}
	disabled := false
	plan.UpgradeHiRes = &disabled
	if localUpgradeAdmits(plan, reviewmatch.Hit{Format: "FLAC"}) {
		t.Fatal("FLAC16 upgrade must be refused when hi-res upgrade disabled")
	}
}

func hiResFLACBytes(t *testing.T, raw []byte, sampleRate uint32, bits int) []byte {
	t.Helper()
	out := append([]byte(nil), raw...)
	// fLaC(4) + block header(4) + info(34)；采样率/声道/位深/总样本打包在 info 第 10..18 字节。
	start := 8 + 10
	if len(out) < start+8 {
		t.Fatal("fixture too short")
	}
	packed := binary.BigEndian.Uint64(out[start : start+8])
	total := packed & ((1 << 36) - 1)
	value := uint64(sampleRate)<<44 | uint64(1)<<41 | uint64(bits-1)<<36 | total
	binary.BigEndian.PutUint64(out[start:start+8], value)
	return out
}

func TestSelectUpgradeTracksAllowsFLAC16ToHiResOnlyWithRealHiRes(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.flac")
	if err := os.WriteFile(oldPath, flacWithDuration(t, 60), 0o600); err != nil {
		t.Fatal(err)
	}
	old := localWorkflowTrack{Path: oldPath, Artist: "Artist", Album: "Album", Title: "Song", Codec: "flac"}
	seed, err := os.MkdirTemp(dir, "seed-")
	if err != nil {
		t.Fatal(err)
	}
	raw := hiResFLACBytes(t, flacWithDuration(t, 60), 96000, 24)
	candidate, err := flactags.WriteBytes(raw, flactags.Tags{Title: "Song", Artist: "Artist", Album: "Album"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "song.flac"), candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	set := qbittorrent.Metainfo{Files: []qbittorrent.MetainfoFile{{Path: "song.flac"}}}
	plan := downloadPlan{UpgradeTracks: []localWorkflowTrack{old}}
	got, err := selectUpgradeTracks(plan, set, seed)
	if err != nil || !got["song.flac"] {
		t.Fatalf("FLAC16→Hi-Res upgrade rejected: %v %v", got, err)
	}
	// 16-bit 候选不构成 Hi-Res 升级。
	cdRaw, err := flactags.WriteBytes(flacWithDuration(t, 60), flactags.Tags{Title: "Song", Artist: "Artist", Album: "Album"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "song.flac"), cdRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := selectUpgradeTracks(plan, set, seed); err == nil {
		t.Fatal("16-bit candidate accepted as Hi-Res upgrade")
	}
	// 关闭 upgrade_hires 后不得升级无损文件。
	if err := os.WriteFile(filepath.Join(seed, "song.flac"), candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	disabled := false
	plan.UpgradeHiRes = &disabled
	if _, err := selectUpgradeTracks(plan, set, seed); err == nil {
		t.Fatal("FLAC16→Hi-Res upgrade accepted with upgrade_hires disabled")
	}
}
