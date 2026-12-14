package roon

import "testing"

func TestIssue24_A210R17_ParseMessageRejectsMissingRequestID(t *testing.T) {
	raw := "MOO/1 COMPLETE Success\nContent-Type: application/json\n\n{}"
	if _, err := ParseMessage(raw); err == nil {
		t.Fatal("expected ParseMessage to reject message without Request-Id")
	}
}
