package app

import (
	"testing"
	"time"
)

func TestTryBeginSubscriptionCheckIsPerPlaylist(t *testing.T) {
	application := newApp(t)
	if !application.tryBeginSubscriptionCheck("pl-a") {
		t.Fatal("first acquire for pl-a should succeed")
	}
	if application.tryBeginSubscriptionCheck("pl-a") {
		t.Fatal("duplicate acquire for pl-a should be rejected")
	}
	if !application.tryBeginSubscriptionCheck("pl-b") {
		t.Fatal("different playlist pl-b must not be blocked by pl-a")
	}
	application.endSubscriptionCheck("pl-a")
	if !application.tryBeginSubscriptionCheck("pl-a") {
		t.Fatal("re-acquire for pl-a after release should succeed")
	}
	application.endSubscriptionCheck("pl-a")
	application.endSubscriptionCheck("pl-b")
}

func TestManualSubscriptionCheckBypassesMissingCooldownAndPrunesStale(t *testing.T) {
	application := newApp(t)
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	application.setNow(func() time.Time { return now })

	track := playlistTrack{Artist: "Tester", Album: "Demo Album", Title: "Missing Track"}
	if err := application.writeSavedPlaylist("demo-sub", "Demo Sub", []playlistTrack{track}); err != nil {
		t.Fatalf("writeSavedPlaylist: %v", err)
	}
	activeKey := trackKey(track)
	staleKey := trackKey(playlistTrack{Artist: "Old", Album: "Old Album", Title: "Removed Track"})
	row := playlistSubscription{
		PlaylistID:      "demo-sub",
		Name:            "Demo Sub",
		IntervalHours:   6,
		IncludeExisting: true,
		Seen:            []string{activeKey, staleKey},
		RetryMissing: map[string]string{
			activeKey: now.Add(5 * time.Hour).UTC().Format(time.RFC3339),
			staleKey:  now.Add(5 * time.Hour).UTC().Format(time.RFC3339),
		},
		AlbumRetry: map[string]string{
			staleKey: now.Add(5 * time.Hour).UTC().Format(time.RFC3339),
		},
		LastChecked: now.Add(-10 * time.Minute).UTC().Format(time.RFC3339),
		NextCheck:   now.Add(5 * time.Hour).UTC().Format(time.RFC3339),
	}
	if err := application.storeSubscriptions([]playlistSubscription{row}); err != nil {
		t.Fatalf("storeSubscriptions: %v", err)
	}

	res, err := application.runSubscriptionCheck("demo-sub", true)
	if err != nil {
		t.Fatalf("manual runSubscriptionCheck: %v", err)
	}
	if queued, _ := res["queued"].(int); queued != 1 {
		t.Fatalf("manual check should bypass 6h RetryMissing cooldown and queue 1 track, got %v (res=%+v)", res["queued"], res)
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("loadSubscriptions: %v len=%d", err, len(rows))
	}
	if _, stillHasStale := rows[0].RetryMissing[staleKey]; stillHasStale {
		t.Fatalf("stale RetryMissing key was not pruned: %+v", rows[0].RetryMissing)
	}
	if _, stillHasStale := rows[0].AlbumRetry[staleKey]; stillHasStale {
		t.Fatalf("stale AlbumRetry key was not pruned: %+v", rows[0].AlbumRetry)
	}
}
