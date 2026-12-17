package parser

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type tagReaders struct {
	rawTags *rawTagCollector
	fileIDs *fileIDCollector
}

type fileIDCollector struct {
	keys   []string
	values map[string][]string
	seen   map[[2]string]struct{}
}

func (c *fileIDCollector) add(key, value string) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return
	}
	pair := [2]string{key, value}
	if _, exists := c.seen[pair]; exists {
		return
	}
	if c.seen == nil {
		c.seen = make(map[[2]string]struct{})
		c.values = make(map[string][]string)
	}
	value = strings.Clone(value)
	c.seen[[2]string{key, value}] = struct{}{}
	c.values[key] = append(c.values[key], value)
}

func (c *fileIDCollector) vorbis(key, value string) {
	for _, declared := range c.keys {
		if strings.EqualFold(key, declared) {
			c.add(declared, value)
		}
	}
}

func (c *fileIDCollector) m4a(atom, name string, value []byte, dataType uint32) {
	key := strings.ReplaceAll(atom, "\xa9", "©")
	if atom == "----" {
		key = name
	}
	if !slices.Contains(c.keys, key) {
		return
	}
	switch dataType {
	case 1, 2:
		if text, ok := decodeM4ATextValue(value, dataType); ok {
			c.add(key, text)
		}
	case 0:
		// 商店编号也可能以隐式类型的无符号整数保存。
		switch atom {
		case "plID", "cnID", "atID", "geID", "sfID", "cmID":
		default:
			return
		}
		fallthrough
	case 21, 22:
		if len(value) == 0 || len(value) > 8 {
			return
		}
		var n uint64
		for _, b := range value {
			n = n<<8 | uint64(b)
		}
		if dataType == 21 && value[0]&0x80 != 0 {
			c.add(key, strconv.FormatInt(int64(n|(^uint64(0)<<(8*len(value)))), 10))
		} else {
			c.add(key, strconv.FormatUint(n, 10))
		}
	}
}
