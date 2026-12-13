package sqlitemigrate

import "testing"

func TestDecodeEncAcceptsEmptyText(t *testing.T) {
	if val, ok := decodeEnc("T"); !ok || val != "" {
		t.Fatalf("decodeEnc(\"T\") = (%q, %v), want (\"\", true)", val, ok)
	}
	if val, ok := decodeEnc("N"); !ok || val != "" {
		t.Fatalf("decodeEnc(\"N\") = (%q, %v), want (\"\", true)", val, ok)
	}
	if val, ok := decodeEnc("Thello"); !ok || val != "hello" {
		t.Fatalf("decodeEnc(\"Thello\") = (%q, %v), want (\"hello\", true)", val, ok)
	}
}
