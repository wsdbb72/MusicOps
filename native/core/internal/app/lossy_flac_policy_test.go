package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/reviewmatch"
)

// 有损源（*-lossy）转封装 FLAC 必须限制在 16-bit，严禁升位深成 24-bit 假 Hi-Res。
func TestValidateLossySourceTranscodeFLACEnforces16BitCap(t *testing.T) {
	if err := validateLossySourceTranscodeFLAC(syntheticFLAC(t, false)); err != nil {
		t.Fatalf("16-bit FLAC rejected: %v", err)
	}
	hiRes := syntheticFLACAtRate(t, 96000, 24, 96000*2)
	err := validateLossySourceTranscodeFLAC(hiRes)
	if err == nil || !strings.Contains(err.Error(), "24-bit") {
		t.Fatalf("24-bit FLAC error=%v, want rejection", err)
	}
	if err := validateLossySourceTranscodeFLAC([]byte("fLaCbroken")); err == nil {
		t.Fatal("unparseable FLAC accepted")
	}
}

// 有损 MP3 经 ffmpeg 转 FLAC 后必须是 16-bit 且保留原始 44.1kHz 采样率，不得升采样/升位深。
func TestTranscodeEngineAudioKeepsLossySource16BitAndOriginalRate(t *testing.T) {
	application := newApp(t)
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		if tools, bundled := application.bundledTools(); bundled {
			ffmpeg = filepath.Join(tools, "ffmpeg")
		} else {
			t.Skip("ffmpeg unavailable")
		}
	}
	source := filepath.Join(t.TempDir(), "lossy.mp3")
	command := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.5",
		"-ar", "44100", "-c:a", "libmp3lame", "-b:a", "192k", source)
	if output, runErr := command.CombinedOutput(); runErr != nil {
		t.Fatalf("generate mp3: %v %s", runErr, output)
	}
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	converted, err := application.transcodeEngineAudio(context.Background(), body, "netease-lossy", SearchPlan{})
	if err != nil {
		t.Fatalf("transcode lossy source: %v", err)
	}
	tags, err := flactags.ReadBytes(converted)
	if err != nil {
		t.Fatalf("read transcoded FLAC: %v", err)
	}
	if tags.StreamInfo.BitsPerSample != 16 {
		t.Fatalf("lossy source transcoded to %d-bit FLAC, want 16-bit", tags.StreamInfo.BitsPerSample)
	}
	if tags.StreamInfo.SampleRate != 44100 {
		t.Fatalf("lossy source sample rate changed to %d, want original 44100", tags.StreamInfo.SampleRate)
	}
}

// 带 -lossy 来源标记的 24-bit FLAC 仍是有损档，不能被升级逻辑当成无损/Hi-Res 目标。
func TestLossyProvenance24BitFLACNeverCountsAsLosslessOrHiRes(t *testing.T) {
	raw, err := flactags.WriteBytes(syntheticFLACAtRate(t, 96000, 24, 96000*2), flactags.Tags{
		Title: "Song", Raw: map[string][]string{"COMMENT": {"MusicOps source=netease-lossy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fake-hires.flac")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rank := stagedAudioQualityRank(path)
	if rank.qualityTier() != qualityTierLossy {
		t.Fatalf("lossy-provenance 24-bit FLAC must stay lossy tier: %+v", rank)
	}
	plan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{{Codec: "flac", Path: path}}}
	lossyTarget := candidateQualityRank{Lossless: 1, BitDepth: 24, SampleRate: 96000, HiRes: 1, LossySource: 1}
	if upgradeCandidateAdmits(plan, reviewmatch.Hit{Format: "FLAC"}, lossyTarget) {
		t.Fatal("lossy-marked candidate must not be admitted as a lossless/Hi-Res upgrade target")
	}
	lossy := candidateQualityRank{LossySource: 1, BitDepth: 24, SampleRate: 96000}
	if lossy.qualityTier() != qualityTierLossy {
		t.Fatalf("LossySource rank tier=%d, want lossy", lossy.qualityTier())
	}
}
