package parser

import (
	"bytes"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio/dst/dsttest"
)

func TestDFFDSTObservationAndFingerprint(t *testing.T) {
	f := dsttest.Format{Channels: 2, SampleRate: 44100 * 128}
	const count = 3
	dsd, err := dsttest.SineDSD(f, count)
	if err != nil {
		t.Fatal(err)
	}
	tags := dsttest.Tags{Title: "原始标题", Artist: "原始艺人", ID3: dsdTestID3("ID3 标题", "")}
	compressed, err := dsttest.DSTDFF(f, dsd, dsttest.DFFOptions{Tags: tags, Index: true, CRC: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := dsttest.RawDFF(f, dsd, tags)
	if err != nil {
		t.Fatal(err)
	}
	const duration = float64(count) / 75
	from, to := bytes.Index(compressed, []byte("FRTE")), bytes.Index(compressed, []byte("DSTI"))
	if from < 0 || to <= from {
		t.Fatal("夹具缺少完整 DST 音频块")
	}
	for _, tc := range []struct {
		name, kind    string
		file, payload []byte
		bitrate       int
	}{
		{"DST", "dff-dst-v1", compressed, compressed[from:to], estimatedBitrateKbps(int64(len(compressed)), duration)},
		{"DSD", "dff-dsd-v1", raw, dsd, f.SampleRate * f.Channels / 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeFingerprintFixture(t, "track.dff", tc.file)
			obs, err := ParseAudioFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if obs.Codec != "dff" || obs.DurationSeconds != duration || obs.Channels != f.Channels || obs.SampleRate != f.SampleRate || obs.BitDepth != 1 || obs.Bitrate != tc.bitrate {
				t.Fatalf("DFF 音频参数不符：%+v", obs)
			}
			if obs.Title != "ID3 标题" || obs.Artist != "原始艺人" {
				t.Fatalf("DFF 标签：%q / %q", obs.Title, obs.Artist)
			}
			if want, got := tc.kind+":"+sha256Hex(tc.payload), fingerprintOf(t, path); got != want {
				t.Fatalf("指纹 %q，期望 %q", got, want)
			}
		})
	}
}
