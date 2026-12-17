package parser

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxRawTagCount      = 500
	maxRawTagValueBytes = 2 << 10
	maxRawTagBytes      = 64 << 10
)

// RawTag 是音频文件中一个文本标签值，保留原始键与出现顺序。
type RawTag struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Truncated bool   `json:"truncated,omitempty"`
}

type rawTagCollector struct {
	tags      []RawTag
	bytes     int
	truncated bool
}

func (c *rawTagCollector) add(key, value string) {
	if c.truncated || key == "" || excludedRawTag(key) || !validRawTagText(key) || !validRawTagText(value) {
		return
	}
	truncated := len(value) > maxRawTagValueBytes
	if truncated {
		end := maxRawTagValueBytes
		for !utf8.RuneStart(value[end]) {
			end--
		}
		value = value[:end]
	}
	size := len(key) + len(value)
	if len(c.tags) >= maxRawTagCount || size > maxRawTagBytes-c.bytes {
		c.truncated = true
		return
	}
	c.tags = append(c.tags, RawTag{Key: strings.Clone(key), Value: strings.Clone(value), Truncated: truncated})
	c.bytes += size
}

func validRawTagText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	return strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n'
	}) < 0
}

func excludedRawTag(key string) bool {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "USLT", "SYLT", "LYRICS", "UNSYNCEDLYRICS", "UNSYNCED LYRICS", "SYNCEDLYRICS", "SYNCED LYRICS",
		"SYNCHRONIZEDLYRICS", "SYNCHRONIZED LYRICS", "UNSYNCHRONIZEDLYRICS", "UNSYNCHRONIZED LYRICS", "©LYR",
		"APIC", "PIC", "METADATA_BLOCK_PICTURE", "COVR", "COVERART", "COVERARTMIME",
		"COVER ART (FRONT)", "COVER ART (BACK)":
		return true
	}
	return false
}
