package roon

import "testing"

func TestParseMessageRejectsInvalidRequestID(t *testing.T) {
	raw := "MOO/1 COMPLETE Success\nRequest-Id: not-a-number\n\n{}"
	if _, err := ParseMessage(raw); err == nil {
		t.Fatal("expected ParseMessage to reject non-numeric Request-Id")
	}
}
