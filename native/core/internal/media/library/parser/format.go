package parser

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

var ErrUnknownFormat = errors.New("无法识别音频格式")
var ErrIncompleteFile = fmt.Errorf("%w：文件不完整，可能还在下载", ErrUnknownFormat)

func detectFormat(reader io.ReaderAt, size int64, extension string) (string, int64, error) {
	var head [4096]byte
	n, err := reader.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		return "", 0, err
	}
	b := head[:n]
	if bytes.HasPrefix(b, []byte("ID3")) {
		end, err := apeStreamStart(reader, size)
		if err != nil {
			return "", 0, err
		}
		if len(b) < 10 || b[3] < 2 || b[3] > 4 {
			return "", 0, ErrUnknownFormat
		}
		if end == size {
			return ".mp3", end, nil
		}
		n, err = reader.ReadAt(head[:16], end)
		if err != nil && err != io.EOF {
			return "", 0, err
		}
		b = head[:n]
		if bytes.HasPrefix(b, []byte("fLaC")) {
			return ".flac", end, nil
		}
		if bytes.HasPrefix(b, []byte("MAC ")) {
			return ".ape", end, nil
		}
		if _, _, _, ok := decodeMP3FrameHeader(b); ok {
			return ".mp3", end, nil
		}
		if detectMP3AfterLeadingBytes(reader, size, extension) {
			return ".mp3", end, nil
		}
		return "", 0, ErrUnknownFormat
	}
	format, err := detectUntaggedFormat(reader, size, b)
	if errors.Is(err, ErrUnknownFormat) {
		if detectMP3AfterLeadingBytes(reader, size, extension) {
			return ".mp3", 0, nil
		}
		if n > 0 && len(bytes.Trim(b, "\x00")) == 0 {
			err = ErrIncompleteFile
		}
	}
	return format, 0, err
}

func detectMP3AfterLeadingBytes(reader io.ReaderAt, size int64, extension string) bool {
	if extension != ".mp3" {
		return false
	}
	start, end, err := mp3AudioRange(reader, size)
	if err != nil {
		return false
	}
	_, ok := findMP3FirstFrame(reader, start, end)
	return ok
}

func detectUntaggedFormat(reader io.ReaderAt, size int64, b []byte) (string, error) {
	if len(b) < 4 {
		return "", ErrUnknownFormat
	}
	switch string(b[:4]) {
	case "fLaC":
		return ".flac", nil
	case "MAC ":
		return ".ape", nil
	case "wvpk":
		return ".wv", nil
	case "DSD ":
		return ".dsf", nil
	case "FRM8":
		if len(b) >= 16 && string(b[12:16]) == "DSD " {
			return ".dff", nil
		}
	case "RIFF":
		if len(b) >= 12 && string(b[8:12]) == "WAVE" {
			return ".wav", nil
		}
	case "FORM":
		if len(b) >= 12 && (string(b[8:12]) == "AIFF" || string(b[8:12]) == "AIFC") {
			return ".aiff", nil
		}
	case "OggS":
		page := newOggPageReader(io.NewSectionReader(reader, 0, size))
		segments, err := page.nextPage()
		if err != nil {
			return "", err
		}
		if len(segments) == 0 {
			return "", ErrUnknownFormat
		}
		first, err := page.readSegment(segments[0])
		if err != nil {
			return "", err
		}
		if bytes.HasPrefix(first, []byte("OpusHead")) {
			return ".opus", nil
		}
		if bytes.HasPrefix(first, []byte("\x01vorbis")) {
			return ".ogg", nil
		}
		return "", ErrUnknownFormat
	}
	if _, _, _, ok := decodeMP3FrameHeader(b); ok {
		return ".mp3", nil
	}
	if len(b) >= 8 {
		switch string(b[4:8]) {
		case "ftyp", "free", "wide", "skip", "moov", "mdat":
			for offset, count := int64(0), 0; offset < size && count < maxM4AAtoms; count++ {
				atom, err := readM4AAtomHeader(reader, offset, size)
				if err != nil {
					return "", err
				}
				if atom.Type == "ftyp" {
					brand, err := readM4ABrand(reader, atom)
					if err != nil {
						return "", err
					}
					if supportedM4ABrand(brand) {
						return ".m4a", nil
					}
					break
				}
				offset = atom.End
			}
		}
	}
	return "", ErrUnknownFormat
}
