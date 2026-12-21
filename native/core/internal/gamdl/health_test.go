package gamdl

import (
	"testing"
	"time"
)

func TestHealthStateAlertsOncePerCooldown(t *testing.T) {
	start := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	state := HealthState{}
	first := state.Observe(false, CodeCookieExpired, "HTTP 401", start, 6*time.Hour)
	if first.Alert == nil || first.Alert.Name != EventCookieInvalid || first.Alert.Count != 1 {
		t.Fatalf("first alert=%+v", first.Alert)
	}
	if !state.Invalid || state.AlertCount != 1 {
		t.Fatalf("state=%+v", state)
	}
	second := state.Observe(false, CodeCookieExpired, "HTTP 401", start.Add(time.Hour), 6*time.Hour)
	if second.Alert != nil {
		t.Fatalf("cooldown did not suppress: %+v", second.Alert)
	}
	if state.AlertCount != 1 {
		t.Fatalf("alert count changed during cooldown: %+v", state)
	}
	third := state.Observe(false, CodeCookieExpired, "HTTP 401", start.Add(7*time.Hour), 6*time.Hour)
	if third.Alert == nil || third.Alert.Count != 2 {
		t.Fatalf("cooldown expiry did not re-alert: %+v", third.Alert)
	}
}

func TestHealthStateRecoveryClearsAlert(t *testing.T) {
	start := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	state := HealthState{}
	state.Observe(false, CodeCookieExpired, "HTTP 403", start, time.Hour)
	recovered := state.Observe(true, "", "", start.Add(2*time.Hour), time.Hour)
	if recovered.Recovered == nil || recovered.Recovered.Name != EventCookieRecovered {
		t.Fatalf("recovery=%+v", recovered.Recovered)
	}
	if state.Invalid || state.AlertCount != 0 || state.SinceNS != 0 {
		t.Fatalf("state not cleared: %+v", state)
	}
	again := state.Observe(true, "", "", start.Add(3*time.Hour), time.Hour)
	if again.Recovered != nil || again.Changed {
		t.Fatalf("recovery repeated: %+v", again)
	}
}

func TestHealthStateInvalidWithoutMediaTokenIsExpired(t *testing.T) {
	start := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	state := HealthState{}
	decision := state.Observe(false, CodeCookieExpired, "缺少 media-user-token", start, time.Hour)
	if decision.Alert == nil || decision.Alert.Code != CodeCookieExpired {
		t.Fatalf("alert=%+v", decision.Alert)
	}
}

func TestHealthStateWrapperAlertsOnceAndRecovers(t *testing.T) {
	start := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	state := HealthState{}
	first := state.ObserveWrapper(false, CodeWrapperAuthFailed, "HTTP 401", start, 6*time.Hour)
	if first.Alert == nil || first.Alert.Name != EventWrapperAuthInvalid || first.Alert.Code != CodeWrapperAuthFailed {
		t.Fatalf("wrapper alert=%+v", first.Alert)
	}
	if first.Alert.Source != "applemusic-wrapper" || first.Alert.Level != "error" {
		t.Fatalf("wrapper alert=%+v", first.Alert)
	}
	second := state.ObserveWrapper(false, CodeWrapperAuthFailed, "HTTP 401", start.Add(time.Hour), 6*time.Hour)
	if second.Alert != nil {
		t.Fatalf("cooldown did not suppress wrapper alert: %+v", second.Alert)
	}
	recovered := state.ObserveWrapper(true, "", "", start.Add(2*time.Hour), 6*time.Hour)
	if recovered.Recovered == nil || recovered.Recovered.Name != EventWrapperRecovered || recovered.Recovered.Level != "info" {
		t.Fatalf("wrapper recovery=%+v", recovered.Recovered)
	}
	if state.Invalid || state.AlertCount != 0 {
		t.Fatalf("wrapper state not cleared: %+v", state)
	}
}
