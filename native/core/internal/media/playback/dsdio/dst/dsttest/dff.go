package dsttest

import (
	"encoding/binary"
	"fmt"
)

const chunkHeader = 12

// Tags 将标题和艺人写入 DIIN；ID3 是调用方提供的完整 ID3 标签。
type Tags struct {
	Title, Artist string
	ID3           []byte
}

// DFFOptions 可为每一帧选择不同编码。Frames 为空时使用默认编码，
// 只有一项时复用于所有帧，否则每帧对应一项。
type DFFOptions struct {
	Frames     []FrameOptions
	Index, CRC bool
	Tags       Tags
}

func appendChunk(dst []byte, id string, data []byte) []byte {
	dst = append(dst, id...)
	dst = binary.BigEndian.AppendUint64(dst, uint64(len(data)))
	dst = append(dst, data...)
	if len(data)%2 == 1 {
		dst = append(dst, 0)
	}
	return dst
}

func dffHeader(f Format, codec, name string) []byte {
	ids := []string{"MLFT", "MRGT", "C   ", "LFE ", "LS  ", "RS  "}
	switch f.Channels {
	case 1:
		ids = []string{"C   "}
	case 2:
		ids = []string{"SLFT", "SRGT"}
	case 4:
		ids = []string{"MLFT", "MRGT", "LS  ", "RS  "}
	case 5:
		ids = []string{"MLFT", "MRGT", "C   ", "LS  ", "RS  "}
	}
	channels := binary.BigEndian.AppendUint16(nil, uint16(f.Channels))
	for _, id := range ids[:f.Channels] {
		channels = append(channels, id...)
	}
	prop := appendChunk([]byte("SND "), "FS  ", binary.BigEndian.AppendUint32(nil, uint32(f.SampleRate)))
	prop = appendChunk(prop, "CHNL", channels)
	compression := append([]byte(codec), byte(len(name)))
	prop = appendChunk(prop, "CMPR", append(compression, name...))
	form := appendChunk([]byte("DSD "), "FVER", []byte{1, 5, 0, 0})
	return appendChunk(form, "PROP", prop)
}

func finishDFF(form []byte, tags Tags) []byte {
	var diin []byte
	for _, item := range []struct{ id, text string }{{"DITI", tags.Title}, {"DIAR", tags.Artist}} {
		if item.text != "" {
			value := binary.BigEndian.AppendUint32(nil, uint32(len(item.text)))
			diin = appendChunk(diin, item.id, append(value, item.text...))
		}
	}
	if len(diin) > 0 {
		form = appendChunk(form, "DIIN", diin)
	}
	if len(tags.ID3) > 0 {
		form = appendChunk(form, "ID3 ", tags.ID3)
	}
	return appendChunk(nil, "FRM8", form)
}

// RawDFF 返回带 DSD 声音块的完整 DFF，可与相同输入的 DSTDFF 对照。
func RawDFF(f Format, dsd []byte, tags Tags) ([]byte, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	if len(dsd) == 0 || len(dsd)%f.Channels != 0 {
		return nil, fmt.Errorf("DSD 数据须包含完整的交错字节帧")
	}
	form := appendChunk(dffHeader(f, "DSD ", "not compressed"), "DSD ", dsd)
	return finishDFF(form, tags), nil
}

// DSTDFF 将连续的整帧 DSD 编码为带 FRTE 和 DSTF 子块的完整 DFF。
func DSTDFF(f Format, dsd []byte, opt DFFOptions) ([]byte, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	stride := f.FrameBytes() * f.Channels
	count := len(dsd) / stride
	if count == 0 || len(dsd)%stride != 0 {
		return nil, fmt.Errorf("DST 要求完整的 DSD 帧")
	}
	if len(opt.Frames) > 1 && len(opt.Frames) != count {
		return nil, fmt.Errorf("帧选项数量与帧数不符")
	}
	form := dffHeader(f, "DST ", "DST Encoded")
	info := binary.BigEndian.AppendUint32(nil, uint32(count))
	sound := appendChunk(nil, "FRTE", binary.BigEndian.AppendUint16(info, frameRate))
	var index []byte
	for i := range count {
		frameOptions := FrameOptions{}
		if len(opt.Frames) > 0 {
			frameOptions = opt.Frames[i%len(opt.Frames)]
		}
		raw := dsd[i*stride : (i+1)*stride]
		frame, err := EncodeFrame(f, raw, frameOptions)
		if err != nil {
			return nil, fmt.Errorf("第 %d 帧: %w", i, err)
		}
		if opt.Index {
			// DSDIFF 1.5 §3.5（第 22 页）定义 offset 为声音数据在文件中的字节位置，
			// 因此从文件起点计入 FRM8、DST 和当前 DSTF 的块头，指向 DSTF 负载首字节。
			// length 为负载字节数，不含 12 字节块头和偶数字节对齐填充。
			offset := chunkHeader + len(form) + chunkHeader + len(sound) + chunkHeader
			index = binary.BigEndian.AppendUint64(index, uint64(offset))
			index = binary.BigEndian.AppendUint32(index, uint32(len(frame)))
		}
		sound = appendChunk(sound, "DSTF", frame)
		if opt.CRC {
			sound = appendChunk(sound, "DSTC", binary.BigEndian.AppendUint32(nil, frameCRC(raw)))
		}
	}
	form = appendChunk(form, "DST ", sound)
	if opt.Index {
		form = appendChunk(form, "DSTI", index)
	}
	return finishDFF(form, opt.Tags), nil
}

// DSDIFF 1.5 §3.4.3 在解压后的交错 DSD 字节上按 MSB 在前计算余数，
// 生成多项式为 x³² + x³¹ + x⁴ + 1，初值为零。
func frameCRC(raw []byte) uint32 {
	var crc uint32
	for _, b := range raw {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc>>31 != 0 {
				crc = crc<<1 ^ 0x80000011
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
