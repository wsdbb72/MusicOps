package lrc

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func TestParseBytesHandlesBOMAndUTF16(t *testing.T) {
	text := "[00:01.00]hello\n[00:02.50]world\n"
	if got, err := ParseBytes(append([]byte{0xEF, 0xBB, 0xBF}, []byte(text)...)); err != nil || len(got.Lines) != 2 || got.Lines[0].Text != "hello" {
		t.Fatalf("utf8 bom: got=%+v err=%v", got, err)
	}
	if got, err := Parse("\ufeff" + text); err != nil || len(got.Lines) != 2 {
		t.Fatalf("string bom: got=%+v err=%v", got, err)
	}
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		units := utf16.Encode([]rune(text))
		out := make([]byte, 2+2*len(units))
		if order == binary.LittleEndian {
			out[0], out[1] = 0xFF, 0xFE
		} else {
			out[0], out[1] = 0xFE, 0xFF
		}
		for i, u := range units {
			order.PutUint16(out[2+2*i:], u)
		}
		got, err := ParseBytes(out)
		if err != nil || len(got.Lines) != 2 || got.Lines[1].Text != "world" {
			t.Fatalf("utf16 order=%v: got=%+v err=%v", order, got, err)
		}
	}
}
