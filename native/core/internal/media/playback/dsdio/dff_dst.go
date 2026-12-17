package dsdio

import (
	"encoding/binary"
	"fmt"
	"io"
	"slices"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio/dst"
)

// 以含头部的未压缩帧大小的两倍限制单次 DSTF 缓冲分配。
const dstPacketSizeFactor = 2

const dstFrameInfoSize = 6

func readDSTFrameInfo(source io.ReaderAt, parent Chunk) (frames uint32, nextHeader int64, err error) {
	chunk, err := readDFFChunk(source, parent.Start, parent.End)
	if err != nil {
		return 0, 0, err
	}
	var data [dstFrameInfoSize]byte
	if chunk.ID != "FRTE" || chunk.End-chunk.Start != int64(len(data)) {
		return 0, 0, fmt.Errorf("invalid DST frame information")
	}
	n, err := source.ReadAt(data[:], chunk.Start)
	if err := payloadReadError(n, len(data), err); err != nil {
		return 0, 0, err
	}
	if binary.BigEndian.Uint16(data[4:]) != 75 {
		return 0, 0, fmt.Errorf("invalid DST frame rate")
	}
	return binary.BigEndian.Uint32(data[:4]), chunk.next(), nil
}

func (l Layout) dstSamples() (uint64, error) {
	frameBytes, err := dst.FrameSize(l.Channels, l.Rate)
	if err != nil {
		return 0, err
	}
	return uint64(l.DSTFrames) * uint64(frameBytes) * 8, nil
}

type frameSpan struct{ start, end int64 }

type dstReader struct {
	source          io.ReaderAt
	layout          Layout
	decoder         *dst.Decoder
	decoded, packet []byte
	buffered        int64

	indexChecked bool
	index        []frameSpan
	frames       []frameSpan
	nextHeader   int64
}

func newDSTReader(source io.ReaderAt, l Layout) (*dstReader, error) {
	decoder, err := dst.NewDecoder(l.Channels, l.Rate)
	if err != nil {
		return nil, err
	}
	return &dstReader{source: source, layout: l, decoder: decoder,
		decoded: make([]byte, decoder.FrameBytes()*l.Channels), buffered: -1,
		nextHeader: l.dstFramesStart}, nil
}

func (r *dstReader) read(position int64, count int) ([]byte, int, error) {
	size := int64(r.decoder.FrameBytes())
	number := position / size
	if r.buffered != number {
		span, err := r.locate(number)
		if err != nil {
			return nil, 0, fmt.Errorf("DST frame %d: %w", number, err)
		}
		// 解码失败时缓冲可能只写了一部分；此后回跳也要重新解码。
		r.buffered = -1
		if err := r.decode(span); err != nil {
			return nil, 0, fmt.Errorf("DST frame %d: %w", number, err)
		}
		r.buffered = number
	}
	offset := int(position % size)
	count = min(count, int(size)-offset)
	return r.decoded[offset*r.layout.Channels : (offset+count)*r.layout.Channels], count, nil
}

func (r *dstReader) decode(span frameSpan) error {
	length := span.end - span.start
	if length > int64(dstPacketSizeFactor*(len(r.decoded)+1)) {
		return fmt.Errorf("%w: DSTF payload too large (%d bytes)", dst.ErrCorrupt, length)
	}
	r.packet = slices.Grow(r.packet[:0], int(length))[:length]
	n, err := r.source.ReadAt(r.packet, span.start)
	if err := payloadReadError(n, len(r.packet), err); err != nil {
		return err
	}
	return r.decoder.Decode(r.packet, r.decoded)
}

func (r *dstReader) locate(number int64) (frameSpan, error) {
	if !r.indexChecked {
		r.indexChecked = true
		r.index = r.readIndex()
	}
	if r.index != nil {
		span := r.index[number]
		// 首尾已在读索引时核对；每次通过索引定位中间帧时，重读其 12 字节块头核对类型与长度。
		if number == 0 || number == int64(len(r.index)-1) || r.matchesFrame(span) {
			return span, nil
		}
		r.index = nil
	}

	for int64(len(r.frames)) <= number {
		chunk, err := readDFFChunk(r.source, r.nextHeader, r.layout.DataEnd)
		if err != nil {
			return frameSpan{}, err
		}
		r.nextHeader = chunk.next()
		if chunk.ID == "DSTF" {
			r.frames = append(r.frames, frameSpan{chunk.Start, chunk.End})
		}
	}
	return r.frames[number], nil
}

// DSDIFF 1.5 §3.5 的 offset 指向文件内声音数据，length 不含 DSTF 块头和填充。
func (r *dstReader) readIndex() []frameSpan {
	index := r.layout.DSTIndex
	const entrySize = 12
	if index.ID != "DSTI" || index.End-index.Start != int64(r.layout.DSTFrames)*entrySize {
		return nil
	}
	var entries []frameSpan
	var block [256 * entrySize]byte
	nextHeader := r.layout.dstFramesStart
	for pos := index.Start; pos < index.End; {
		data := block[:min(int64(len(block)), index.End-pos)]
		n, err := r.source.ReadAt(data, pos)
		if payloadReadError(n, len(data), err) != nil {
			return nil
		}
		pos += int64(len(data))
		for len(data) > 0 {
			offset := binary.BigEndian.Uint64(data[:8])
			length := binary.BigEndian.Uint32(data[8:12])
			data = data[entrySize:]
			if offset < uint64(nextHeader)+dffHeaderSize || offset > uint64(r.layout.DataEnd) {
				return nil
			}
			chunk, err := boundedDFFChunk("DSTF", int64(offset), r.layout.DataEnd, uint64(length))
			if err != nil {
				return nil
			}
			entries = append(entries, frameSpan{chunk.Start, chunk.End})
			nextHeader = chunk.next()
		}
	}
	if !r.matchesFrame(entries[0]) || (len(entries) > 1 && !r.matchesFrame(entries[len(entries)-1])) {
		return nil
	}
	return entries
}

func (r *dstReader) matchesFrame(span frameSpan) bool {
	chunk, err := readDFFChunk(r.source, span.start-dffHeaderSize, r.layout.DataEnd)
	return err == nil && chunk.ID == "DSTF" && chunk.End == span.end
}
