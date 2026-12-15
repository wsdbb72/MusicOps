package aiclient

import (
	"errors"
	"testing"
)

func TestReviewFix_CleanBaseURLRejectsForceQueryAndEmptyFragment(t *testing.T) {
	for _, base := range []string{
		"https://ai.example.com?",
		"https://ai.example.com#",
		"https://ai.example.com?#",
		"https://ai.example.com/v1?",
		"https://ai.example.com/v1#",
	} {
		if _, err := New(base, "model", "key"); err == nil {
			t.Errorf("New(%q) accepted non-clean base URL", base)
		}
		client := &Client{BaseURL: base}
		if _, err := client.endpoint(); !errors.Is(err, ErrInsecureBaseURL) {
			t.Errorf("endpoint(%q) = %v, want ErrInsecureBaseURL", base, err)
		}
	}
}
