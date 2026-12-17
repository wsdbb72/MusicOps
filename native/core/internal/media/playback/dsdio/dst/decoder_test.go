package dst_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio/dst"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio/dst/dsttest"
)

func TestDecodeRoundTrip(t *testing.T) {
	cases := append(dsttest.CompressionCases(), dsttest.CompressionCase{Name: "原样帧", Channels: 2, Multiple: 64,
		Options: dsttest.DFFOptions{Frames: []dsttest.FrameOptions{{Uncompressed: true}}}})
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			f := dsttest.Format{Channels: tc.Channels, SampleRate: 44100 * tc.Multiple}
			dsd, err := dsttest.SineDSD(f, 2)
			if err != nil {
				t.Fatal(err)
			}
			d, err := dst.NewDecoder(f.Channels, f.SampleRate)
			if err != nil {
				t.Fatal(err)
			}
			size := len(dsd) / 2
			if d.FrameBytes()*f.Channels != size {
				t.Fatalf("每声道帧长度 %d", d.FrameBytes())
			}
			out := make([]byte, size)
			for i := range 2 {
				opts := dsttest.FrameOptions{}
				if frames := tc.Options.Frames; len(frames) > 0 {
					opts = frames[i%len(frames)]
				}
				want := dsd[i*size : (i+1)*size]
				packet, err := dsttest.EncodeFrame(f, want, opts)
				if err != nil {
					t.Fatal(err)
				}
				if err := d.Decode(packet, out); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(out, want) {
					t.Fatalf("帧 %d 的 DSD 字节不符", i)
				}
			}
		})
	}
}

// 空格区分语法字段，补全末字节便于直接构造不合法的表头。
func headerBits(fields string) []byte {
	s := strings.ReplaceAll(fields, " ", "")
	data := make([]byte, (len(s)+7)/8)
	for i, bit := range s {
		if bit == '1' {
			data[i/8] |= 1 << (7 - i%8)
		}
	}
	return data
}

func TestDecodeInvalidFrames(t *testing.T) {
	f := dsttest.Format{Channels: 1, SampleRate: 44100 * 64}
	n := f.FrameBytes()
	for _, tc := range []struct {
		name     string
		channels int
		data     []byte
		want     error
	}{
		{"原样过短", 1, make([]byte, n), dst.ErrCorrupt},
		{"原样过长", 1, make([]byte, n+2), dst.ErrCorrupt},
		{"滤波概率分段不同", 1, []byte{0xbf}, dst.ErrUnsupported},
		{"声道分段不同", 1, []byte{0xdf}, dst.ErrUnsupported},
		{"声道在帧中分段", 1, []byte{0xef}, dst.ErrUnsupported},
		// 第二声道引入元素 1 后，第三声道的合法编号为 0、1、2。
		{"映射越界", 3, headerBits("1111 1 0 1 11"), dst.ErrCorrupt},
		{"滤波方法3", 1, headerBits("1111 1 1 0 0000000 1 11"), dst.ErrCorrupt},
		// 单抽头系数 0，概率初值 128，method 0、k=0，残差 +1 得 129。
		{"概率越界", 1, headerBits("1111 1 1 0 0000000 0 000000000 000001 1 00 1111111 000 01 0"), dst.ErrCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := dst.NewDecoder(tc.channels, f.SampleRate)
			if err != nil {
				t.Fatal(err)
			}
			err = d.Decode(tc.data, make([]byte, n*tc.channels))
			if !errors.Is(err, tc.want) || errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("期望头部错误 %v，得到 %v", tc.want, err)
			}
		})
	}
}

func TestDecodeArithmeticTail(t *testing.T) {
	f := dsttest.Format{Channels: 1, SampleRate: 44100 * 64}
	// 预测恒为 0，DSD 的 1 总是选下区间。末端只有零，裁去四字节确实触发预读。
	raw := bytes.Repeat([]byte{0xff}, f.FrameBytes())
	frame, err := dsttest.EncodeFrame(f, raw, dsttest.FrameOptions{
		Filters: []dsttest.Table{{Values: []int{0}}}, Probabilities: []dsttest.Table{{Values: []int{128}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(frame[len(frame)-4:], []byte{0, 0, 0, 0}) {
		t.Fatal("夹具末四字节应为零")
	}
	d, err := dst.NewDecoder(f.Channels, f.SampleRate)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(raw))
	if err := d.Decode(frame[:len(frame)-4], got); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("零预读未恢复原始 DSD：%v", err)
	}
	if err := d.Decode(frame[:len(frame)/2], got); !errors.Is(err, dst.ErrCorrupt) {
		t.Fatalf("大量截断返回 %v", err)
	}
}

func BenchmarkDecodeStereoDSD64(b *testing.B) { benchmarkDecode(b, 2) }
func BenchmarkDecode6chDSD64(b *testing.B)    { benchmarkDecode(b, 6) }

func benchmarkDecode(b *testing.B, channels int) {
	f := dsttest.Format{Channels: channels, SampleRate: 44100 * 64}
	raw, err := dsttest.SineDSD(f, 1)
	if err != nil {
		b.Fatal(err)
	}
	coeff := make([]int, 128)
	for i := range coeff {
		coeff[i] = (i*7)%17 - 8
	}
	frame, err := dsttest.EncodeFrame(f, raw, dsttest.FrameOptions{Filters: []dsttest.Table{{Values: coeff, Coding: dsttest.Rice2, RiceBits: 3}}})
	if err != nil {
		b.Fatal(err)
	}
	d, err := dst.NewDecoder(channels, f.SampleRate)
	if err != nil {
		b.Fatal(err)
	}
	out := make([]byte, len(raw))
	b.ReportAllocs()
	for b.Loop() {
		if err := d.Decode(frame, out); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.N)/75/b.Elapsed().Seconds(), "realtime_x")
}
