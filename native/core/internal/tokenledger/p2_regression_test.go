package tokenledger

import "testing"

func TestMatchesPageAccountBindingRejectsPrefixID(t *testing.T) {
	if matchesPageAccountBinding(`<a href="user.php?id=12345">other</a>`, "123") {
		t.Fatal("prefix account id must not match a longer user id")
	}
	if !matchesPageAccountBinding(`<a href="user.php?id=123&amp;tab=1">self</a>`, "123") {
		t.Fatal("exact account id followed by & should match")
	}
	if !matchesPageAccountBinding(`<a href="user.php?id=123">self</a>`, "123") {
		t.Fatal("exact account id followed by quote should match")
	}
}

func TestExpiredAllowsSettlementTransitions(t *testing.T) {
	for _, target := range []string{StateConfirmed, StateConsumed, StateReleased, StateRejected} {
		if !allow(StateExpired, target) {
			t.Fatalf("expected EXPIRED -> %s to be allowed", target)
		}
	}
	if allow(StateExpired, StateRequesting) {
		t.Fatal("EXPIRED -> REQUESTING must remain forbidden")
	}
}
