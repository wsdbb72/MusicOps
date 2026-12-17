package parser

import "io"

// findMP3FirstFrame 在音频区间开头的有界窗口内定位首帧，并用下一帧头确认。
func findMP3FirstFrame(reader io.ReaderAt, start, end int64) (int64, bool) {
	const headerSize = 4
	if end-start < headerSize {
		return 0, false
	}
	searchSize := min(end-start, maxMP3FrameSearchBytes)
	// 窗口限制候选起点，最后一个候选的帧头仍可跨过窗口边界。
	data := make([]byte, min(end-start, searchSize+headerSize-1))
	if _, err := reader.ReadAt(data, start); err != nil {
		return 0, false
	}
	var nextHeader [headerSize]byte
	for offset := int64(0); offset < searchSize && offset+headerSize <= int64(len(data)); offset++ {
		header := data[offset : offset+headerSize]
		bitrate, sampleRate, _, valid := decodeMP3FrameHeader(header)
		if !valid {
			continue
		}
		frameLengthFactor := 72000
		if header[1]>>3&3 == 3 {
			frameLengthFactor = 144000
		}
		frameLength := int64(frameLengthFactor*bitrate/sampleRate + int(header[2]>>1&1))
		frame := start + offset
		remaining := end - frame - frameLength
		if remaining == 0 {
			return frame, true
		}
		if remaining < headerSize {
			continue
		}
		if _, err := reader.ReadAt(nextHeader[:], frame+frameLength); err != nil {
			continue
		}
		// 版本、层和采样率索引须一致，码率可以逐帧变化。
		if _, _, _, valid := decodeMP3FrameHeader(nextHeader[:]); valid &&
			header[1]&0x1e == nextHeader[1]&0x1e && header[2]&0x0c == nextHeader[2]&0x0c {
			return frame, true
		}
	}
	return 0, false
}
