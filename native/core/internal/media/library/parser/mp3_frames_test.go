package parser

import (
	"bytes"
	"errors"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser/parsertest"
)

func TestMP3首帧重定位保留标签时长与指纹(t *testing.T) {
	const title = "MP3 标签标题"
	const filename = "无标签标题"
	id3 := repairMP3BinaryFrame("TIT2", append([]byte{3}, title...))
	otherID3 := repairMP3BinaryFrame("TIT2", []byte("\x00Second Title"))
	// 第二个标签填充至超过搜索窗口，验证定位前会跳过整段标签。
	secondID3 := parsertest.ID3v23(append(otherID3[10:], make([]byte, maxMP3FrameSearchBytes)...))
	// 标签实际还含一个完整帧，但声明长度只够容纳 TIT2。
	strandedTagFrame := repairMP3BinaryFrame("TALB", []byte("\x00Album"))[10:]
	shortID3 := parsertest.ID3v23(bytes.Join([][]byte{id3[10:], strandedTagFrame}, nil))
	copy(shortID3[6:10], id3[6:10])
	zeroPadding := make([]byte, 512)
	junk := bytes.Repeat([]byte{0x5a, 0xa5}, 128)
	audio := testMP3Frames(make([]byte, 1000))
	baseline, err := ParseAudioFile(writeFingerprintFixture(t, "基准.mp3", audio))
	if err != nil || baseline.Format != ".mp3" || baseline.DurationSeconds <= 0 {
		t.Fatalf("无杂字节基准解析失败：格式 %q，时长 %f 秒，错误 %v", baseline.Format, baseline.DurationSeconds, err)
	}

	for _, tc := range []struct {
		name, title string
		prefix      []byte
		hashedBytes []byte
	}{
		{"ID3v2 后接零填充", title, bytes.Join([][]byte{id3, zeroPadding}, nil), zeroPadding},
		{"ID3v2 后接非零杂字节", title, bytes.Join([][]byte{id3, junk}, nil), junk},
		{"ID3v2 声明长度过小", title, shortID3, strandedTagFrame},
		{"连续两个 ID3v2 标签", title, bytes.Join([][]byte{id3, secondID3}, nil), nil},
		{"无标签且开头有杂字节", filename, junk, junk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Join([][]byte{tc.prefix, audio}, nil)
			path := writeFingerprintFixture(t, filename+".mp3", data)
			got, err := ParseAudioFile(path)
			if err != nil {
				t.Fatalf("解析 MP3 样本失败：%v", err)
			}
			if got.Format != ".mp3" || got.Title != tc.title || got.InferredFields["title"] != (tc.title == filename) {
				t.Errorf("格式 %q、标题 %q、推断标题 %t，期望 MP3、标题 %q、推断标题 %t",
					got.Format, got.Title, got.InferredFields["title"], tc.title, tc.title == filename)
			}
			if got.DurationSeconds != baseline.DurationSeconds {
				t.Errorf("时长 = %.9f 秒，期望与基准相同 %.9f 秒", got.DurationSeconds, baseline.DurationSeconds)
			}

			for _, extension := range []string{".flac", ".wav"} {
				otherPath := writeFingerprintFixture(t, filename+extension, data)
				if _, err := ParseAudioFile(otherPath); !errors.Is(err, ErrUnknownFormat) {
					t.Errorf("扩展名 %s 的解析错误 = %v，期望 ErrUnknownFormat", extension, err)
				}
			}

			wantFingerprint := "mp3-frames-v1:" + sha256Hex(tc.hashedBytes, audio)
			if got := fingerprintOf(t, path); got != wantFingerprint {
				t.Errorf("指纹 = %q，期望按头部标签之后的字节计算 %q", got, wantFingerprint)
			}
			withTrailer := append(data, testID3v1()...)
			trailerPath := writeFingerprintFixture(t, "带尾部标签.mp3", withTrailer)
			if got := fingerprintOf(t, trailerPath); got != wantFingerprint {
				t.Errorf("带尾部标签的指纹 = %q，期望 %q", got, wantFingerprint)
			}
		})
	}
}

func TestMP3首帧重定位跳过孤立假帧头(t *testing.T) {
	audio := testMP3Frames(make([]byte, 1000))
	baseline, err := ParseAudioFile(writeFingerprintFixture(t, "基准.mp3", audio))
	if err != nil {
		t.Fatalf("解析 MP3 基准失败：%v", err)
	}
	id3 := repairMP3Frames(map[string]string{"TIT2": "Track"})
	junk := bytes.Repeat([]byte{0x5a}, 800)
	// 假帧头声明 192 kbps，按帧长向后 626 字节仍处于杂字节内。
	copy(junk[10:], []byte{0xff, 0xfb, 0xb0, 0x00})
	data := bytes.Join([][]byte{id3, junk, audio}, nil)
	want := int64(len(id3) + len(junk))
	if offset, ok := findMP3FirstFrame(bytes.NewReader(data), int64(len(id3)), int64(len(data))); !ok || offset != want {
		t.Fatalf("首帧位置 = %d，找到 = %t，期望 %d", offset, ok, want)
	}
	got, err := ParseAudioFile(writeFingerprintFixture(t, "含假帧头.mp3", data))
	if err != nil {
		t.Fatalf("解析含假帧头的 MP3 失败：%v", err)
	}
	if got.DurationSeconds != baseline.DurationSeconds || got.Bitrate != baseline.Bitrate {
		t.Errorf("时长与码率 = %.9f 秒 / %d kbps，期望 %.9f 秒 / %d kbps",
			got.DurationSeconds, got.Bitrate, baseline.DurationSeconds, baseline.Bitrate)
	}
}

func TestMP3首帧搜索窗口边界(t *testing.T) {
	id3 := repairMP3Frames(map[string]string{"TIT2": "Track"})
	audio := testMP3Frames(make([]byte, 1000))
	for _, tc := range []struct {
		name       string
		junkLength int
		wantErr    error
	}{
		{"首帧从窗口最后一个字节开始", maxMP3FrameSearchBytes - 1, nil},
		{"首帧在搜索窗口之后", maxMP3FrameSearchBytes + 1, ErrUnknownFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Join([][]byte{id3, bytes.Repeat([]byte{0x5a}, tc.junkLength), audio}, nil)
			got, err := ParseAudioFile(writeFingerprintFixture(t, "窗口边界.mp3", data))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("首帧前有 %d 字节杂数据时解析错误 = %v，期望 %v", tc.junkLength, err, tc.wantErr)
			}
			if tc.wantErr == nil && got.Format != ".mp3" {
				t.Errorf("格式 = %q，期望 .mp3", got.Format)
			}
		})
	}
}

func TestMP3单帧头短文件保留旧时长(t *testing.T) {
	// 截取一个帧头及少量帧数据，保证无法通过完整单帧或连续帧校验。
	audio := testMP3Frames(nil)[:32]
	if offset, ok := findMP3FirstFrame(bytes.NewReader(audio), 0, int64(len(audio))); ok {
		t.Fatalf("截断帧在位置 %d 通过了首帧校验", offset)
	}
	got, err := ParseAudioFile(writeFingerprintFixture(t, "单帧头.mp3", audio))
	if err != nil {
		t.Fatalf("解析单帧头 MP3 失败：%v", err)
	}
	want := float64(len(audio)) * 8 / 128000
	if got.DurationSeconds != want || got.Bitrate != 128 || got.SampleRate != 44100 || got.Channels != 2 {
		t.Errorf("音频参数 = %.9f 秒 / %d kbps / %d Hz / %d 声道，期望 %.9f 秒 / 128 kbps / 44100 Hz / 2 声道",
			got.DurationSeconds, got.Bitrate, got.SampleRate, got.Channels, want)
	}
}
