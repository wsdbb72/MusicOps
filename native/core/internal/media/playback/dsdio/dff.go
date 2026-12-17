package dsdio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
)

const dffHeaderSize = 12

// Chunk 描述 DFF 的一个负载范围；End 不含偶数字节对齐的填充。
type Chunk struct {
	ID         string
	Start, End int64
}

// WalkDFFChunks 遍历已验证父块内的直接子块，不递归、不解释标签。
// parser 用它读取标签，Probe 用同一边界规则读取音频属性。
func WalkDFFChunks(reader io.ReaderAt, start, end int64, visit func(Chunk) error) error {
	if reader == nil || start < 0 || end < start || visit == nil {
		return fmt.Errorf("invalid DFF chunk range")
	}
	for position, count := start, 0; position < end; count++ {
		if count >= 10000 {
			return fmt.Errorf("too many DFF chunks")
		}
		chunk, err := readDFFChunk(reader, position, end)
		if err != nil {
			return err
		}
		if err := visit(chunk); err != nil {
			return err
		}
		position = chunk.next()
	}
	return nil
}

func readDFFChunk(reader io.ReaderAt, position, end int64) (Chunk, error) {
	var header [dffHeaderSize]byte
	if end-position < int64(len(header)) {
		return Chunk{}, fmt.Errorf("truncated DFF chunk header: %w", io.ErrUnexpectedEOF)
	}
	n, err := reader.ReadAt(header[:], position)
	if err := payloadReadError(n, len(header), err); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Chunk{}, fmt.Errorf("truncated DFF chunk header: %w", err)
		}
		return Chunk{}, fmt.Errorf("read DFF chunk header: %w", err)
	}
	start := position + int64(len(header))
	return boundedDFFChunk(string(header[:4]), start, end, binary.BigEndian.Uint64(header[4:]))
}

func boundedDFFChunk(id string, start, end int64, length uint64) (Chunk, error) {
	if length > uint64(end-start) {
		return Chunk{}, fmt.Errorf("DFF chunk exceeds parent: %w", io.ErrUnexpectedEOF)
	}
	if int64(length&1) > end-start-int64(length) {
		return Chunk{}, fmt.Errorf("truncated DFF chunk padding: %w", io.ErrUnexpectedEOF)
	}
	return Chunk{ID: id, Start: start, End: start + int64(length)}, nil
}

func (c Chunk) next() int64 { return c.End + ((c.End - c.Start) & 1) }

func probeDFF(reader io.ReaderAt, size int64) (Layout, error) {
	var header [16]byte
	if size < int64(len(header)) {
		return Layout{}, fmt.Errorf("truncated DFF header")
	}
	if _, err := reader.ReadAt(header[:], 0); err != nil {
		return Layout{}, fmt.Errorf("read DFF header: %w", err)
	}
	length := binary.BigEndian.Uint64(header[4:12])
	if string(header[12:16]) != "DSD " || length < 4 || length > uint64(size-12) {
		return Layout{}, fmt.Errorf("invalid DFF form")
	}
	layout := Layout{Container: DFF, ContainerEnd: 12 + int64(length), BitOrder: MSBFirst}
	var foundVersion, foundProperties, foundAudio bool
	var audioEncoding Encoding
	err := WalkDFFChunks(reader, 16, layout.ContainerEnd, func(chunk Chunk) error {
		switch chunk.ID {
		case "FVER":
			if foundVersion || chunk.End-chunk.Start != 4 {
				return fmt.Errorf("invalid DFF version chunk")
			}
			var version [4]byte
			if _, err := reader.ReadAt(version[:], chunk.Start); err != nil {
				return err
			}
			if version[0] != 1 {
				return fmt.Errorf("unsupported DFF version")
			}
			foundVersion = true
		case "PROP":
			if chunk.End-chunk.Start < 4 {
				return fmt.Errorf("truncated DFF property type")
			}
			var kind [4]byte
			if _, err := reader.ReadAt(kind[:], chunk.Start); err != nil {
				return err
			}
			if string(kind[:]) != "SND " {
				return nil
			}
			if foundProperties {
				return fmt.Errorf("duplicate DFF sound properties")
			}
			if err := readDFFProperties(reader, chunk.Start+4, chunk.End, &layout); err != nil {
				return err
			}
			foundProperties = true
		case "DSTI":
			layout.DSTIndex = chunk
		case "DST ", "DSD ":
			if foundAudio {
				return fmt.Errorf("duplicate DFF audio chunk")
			}
			if chunk.ID == "DST " {
				audioEncoding = EncodingDST
				frames, firstHeader, err := readDSTFrameInfo(reader, chunk)
				if err != nil {
					return err
				}
				layout.DSTFrames = frames
				layout.dstFramesStart = firstHeader
			}
			layout.DataStart, layout.DataEnd = chunk.Start, chunk.End
			foundAudio = true
		}
		return nil
	})
	if err != nil {
		return Layout{}, err
	}
	if !foundVersion || !foundProperties || !foundAudio {
		return Layout{}, fmt.Errorf("missing DFF audio chunks")
	}
	if audioEncoding != layout.Encoding {
		return Layout{}, fmt.Errorf("DFF compression and audio chunk disagree")
	}
	if layout.Encoding == EncodingDST {
		layout.Samples, err = layout.dstSamples()
		if err != nil {
			return Layout{}, err
		}
	} else {
		if (layout.DataEnd-layout.DataStart)%int64(layout.Channels) != 0 {
			return Layout{}, fmt.Errorf("incomplete DFF byte frame")
		}
		layout.Samples = payloadSamples((layout.DataEnd - layout.DataStart) / int64(layout.Channels))
	}
	if err := layout.validate(); err != nil {
		return Layout{}, err
	}
	return layout, nil
}

func readDFFProperties(reader io.ReaderAt, start, end int64, layout *Layout) error {
	var foundRate, foundChannels, foundCompression bool
	err := WalkDFFChunks(reader, start, end, func(chunk Chunk) error {
		size := chunk.End - chunk.Start
		switch chunk.ID {
		case "FS  ":
			if foundRate || size != 4 {
				return fmt.Errorf("invalid DFF sample rate chunk")
			}
			var data [4]byte
			if _, err := reader.ReadAt(data[:], chunk.Start); err != nil {
				return err
			}
			layout.Rate = int(binary.BigEndian.Uint32(data[:]))
			foundRate = true
		case "CHNL":
			if foundChannels || size < 2 {
				return fmt.Errorf("invalid DFF channels chunk")
			}
			var data [2 + 32*4]byte
			if _, err := reader.ReadAt(data[:2], chunk.Start); err != nil {
				return err
			}
			layout.Channels = int(binary.BigEndian.Uint16(data[:2]))
			if layout.Channels < 1 || layout.Channels > 32 || size != int64(2+layout.Channels*4) {
				return fmt.Errorf("invalid DFF channel count")
			}
			if _, err := reader.ReadAt(data[2:2+layout.Channels*4], chunk.Start+2); err != nil {
				return err
			}
			setDFFChannelOrder(layout, data[2:2+layout.Channels*4])
			foundChannels = true
		case "CMPR":
			if foundCompression || size < 5 {
				return fmt.Errorf("invalid DFF compression chunk")
			}
			var data [5]byte
			if _, err := reader.ReadAt(data[:], chunk.Start); err != nil {
				return err
			}
			if int64(data[4]) > size-5 {
				return fmt.Errorf("truncated DFF compression name")
			}
			switch string(data[:4]) {
			case "DST ":
				layout.Encoding = EncodingDST
			case "DSD ":
				layout.Encoding = EncodingDSD
			default:
				return &UnsupportedEncodingError{Encoding: string(data[:4])}
			}
			foundCompression = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !foundRate || !foundChannels || !foundCompression {
		return fmt.Errorf("missing DFF sound properties")
	}
	return nil
}

func setDFFChannelOrder(layout *Layout, ids []byte) {
	var speakers [32]uint32
	var mask uint32
	for ch := 0; ch < layout.Channels; ch++ {
		var speaker uint32
		switch string(ids[ch*4 : ch*4+4]) {
		case "SLFT", "MLFT":
			speaker = 0x1
		case "SRGT", "MRGT":
			speaker = 0x2
		case "C   ":
			speaker = 0x4
		case "LFE ":
			speaker = 0x8
		case "LS  ":
			speaker = 0x10
		case "RS  ":
			speaker = 0x20
		}
		// 未知或重叠声道无法用单一掩码准确描述，保留原顺序并标记未知布局。
		if speaker == 0 || mask&speaker != 0 {
			return
		}
		speakers[ch] = speaker
		mask |= speaker
	}
	layout.Mask, layout.ordered = mask, true
	for ch := 0; ch < layout.Channels; ch++ {
		index := bits.OnesCount32(mask & (speakers[ch] - 1))
		layout.channelOrder[index] = uint8(ch)
	}
}
