package textnorm

import "testing"

func TestNormalizePreservesWordBoundariesAcrossWhitespaceControls(t *testing.T) {
	got := Normalize("Hello\nWorld\tAgain\r\nDone")
	if got != "Hello World Again Done" {
		t.Fatalf("expected whitespace controls to separate words, got %q", got)
	}
}
