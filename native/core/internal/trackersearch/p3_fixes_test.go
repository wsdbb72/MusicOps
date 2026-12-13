package trackersearch

import "testing"

func TestRetryAfterRejectsNaNAndInf(t *testing.T) {
	for _, raw := range []string{"NaN", "nan", "+Inf", "-Inf", "Inf"} {
		if got := retryAfter(raw); got != 60 {
			t.Fatalf("retryAfter(%q) = %d, want 60", raw, got)
		}
	}
	if got := retryAfter("12.5"); got != 12 {
		t.Fatalf("retryAfter(12.5) = %d, want 12", got)
	}
}
