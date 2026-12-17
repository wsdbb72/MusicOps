package parser

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
)

func isRawID3TextFrame(id string) bool {
	if id[0] == 'T' || id[0] == 'W' {
		return true
	}
	switch id {
	case "COMM", "COM", "USER", "IPLS", "IPL", "MVNM", "MVIN", "GRP1":
		return true
	}
	return false
}

func (c *rawTagCollector) addID3Frame(id string, frame []byte) {
	if len(frame) == 0 {
		return
	}
	if id[0] == 'W' && id != "WXXX" && id != "WXX" {
		url, _ := decodeID3Lyrics(0, bytes.TrimRight(frame, "\x00"))
		c.add(id, url)
		return
	}
	encoding, text := frame[0], frame[1:]
	if encoding > 3 {
		return
	}
	key := id
	switch id {
	case "COMM", "COM", "USER":
		if len(text) < 3 {
			return
		}
		language := string(text[:3])
		text = text[3:]
		if id != "USER" {
			key += ":" + language
		}
	}
	decodeEncoding := encoding
	if encoding == 1 && bytes.HasPrefix(text, []byte{0xfe, 0xff}) {
		decodeEncoding = 2
	}
	switch id {
	case "TXXX", "TXX", "COMM", "COM", "WXXX", "WXX":
		description, rest, found := splitID3Terminated(encoding, text)
		if !found {
			return
		}
		if id == "WXXX" || id == "WXX" {
			url, _ := decodeID3Lyrics(0, bytes.TrimRight(rest, "\x00"))
			c.add(id, url)
			return
		}
		desc, valid := decodeRawID3Text(encoding, decodeEncoding, description)
		if !valid || excludedRawTag(desc) {
			return
		}
		key += ":" + desc
		text = rest
	}
	for !c.truncated {
		part, rest, more := splitID3Terminated(encoding, text)
		if !more {
			part = text
		}
		if value, valid := decodeRawID3Text(encoding, decodeEncoding, part); valid {
			c.add(key, value)
		}
		if len(rest) == 0 {
			return
		}
		text = rest
	}
}

func decodeRawID3Text(encoding, decodeEncoding byte, data []byte) (string, bool) {
	text, valid := decodeID3Lyrics(decodeEncoding, data)
	if encoding == 1 {
		text = strings.TrimPrefix(text, "\ufeff")
	}
	return text, valid
}

func (c tagReaders) wantsID3Frame(id string) bool {
	return c.rawTags != nil && !c.rawTags.truncated && isRawID3TextFrame(id) ||
		c.fileIDs != nil && (id == "TXXX" || id == "TXX")
}

func (c tagReaders) collectID3Frame(id string, frame []byte) {
	if c.fileIDs != nil && (id == "TXXX" || id == "TXX") {
		parts := decodeID3ArtistValues(frame)
		if len(parts) > 1 && slices.Contains(c.fileIDs.keys, parts[0]) {
			for _, value := range parts[1:] {
				c.fileIDs.add(parts[0], value)
			}
		}
	}
	if c.rawTags != nil && !c.rawTags.truncated {
		c.rawTags.addID3Frame(id, frame)
	}
}

func (c tagReaders) addID3Prefix(prefix []byte) error {
	data, err := id3ChunkFrames(prefix)
	if err != nil {
		return err
	}
	major, flags := prefix[3], prefix[5]
	if major == 3 && flags&0x80 != 0 {
		data = removeUnsynchronisation(data)
	}
	if major == 2 || flags&0x40 != 0 {
		c.addID3SpecialTag(data, major, flags)
	} else {
		c.addID3Frames(data, major)
	}
	return nil
}

// addID3SpecialTag 读取 v2.2 或带扩展头的标签，保持原有投影的解析范围。
func (c tagReaders) addID3SpecialTag(data []byte, major, flags byte) {
	if major == 2 {
		if flags&0x40 != 0 {
			return
		}
		if flags&0x80 != 0 {
			data = removeUnsynchronisation(data)
		}
		for len(data) >= 6 && data[0] != 0 && (c.fileIDs != nil || !c.rawTags.truncated) {
			size := int(data[3])<<16 | int(data[4])<<8 | int(data[5])
			if size <= 0 || size > len(data)-6 {
				return
			}
			if id := string(data[:3]); c.wantsID3Frame(id) {
				c.collectID3Frame(id, data[6:6+size])
			}
			data = data[6+size:]
		}
		return
	}
	if len(data) < 6 {
		return
	}
	size := int(binary.BigEndian.Uint32(data[:4])) + 4
	if major == 4 {
		size = int(data[0])<<21 | int(data[1])<<14 | int(data[2])<<7 | int(data[3])
	}
	if size < 6 || size > len(data) {
		return
	}
	c.addID3Frames(data[size:], major)
}

func (c tagReaders) addID3Frames(data []byte, major byte) {
	for offset := 0; offset+10 <= len(data) && data[offset] != 0 && (c.fileIDs != nil || !c.rawTags.truncated); {
		id := string(data[offset : offset+4])
		size := id3FrameSize(data, offset, major)
		formatFlags := data[offset+9]
		offset += 10
		if size <= 0 || size > len(data)-offset {
			return
		}
		if c.wantsID3Frame(id) {
			if payload, ok := id3FramePayload(data[offset:offset+size], major, formatFlags); ok {
				c.collectID3Frame(id, payload)
			}
		}
		offset += size
	}
}
