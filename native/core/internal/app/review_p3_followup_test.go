package app

import (
	"net/http"
	"testing"
)

func TestLyricsLegacyMigrationRejectsStaleOriginAfterSavedURLChanged(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	first := defaultLyricsSettings()
	first.BaseURL = "http://127.0.0.1:28881"
	if _, err := application.saveLyricsSettings(first); err != nil {
		t.Fatal(err)
	}
	if _, err := application.vault.Set(lyricsAuthRef, "legacy-secret", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	second := defaultLyricsSettings()
	second.BaseURL = "http://127.0.0.1:28882"
	// 走真实保存 handler：改址后必须清理旧 host-only 记录。
	if rec := postCode(t, application, "/v1/settings/lyrics", map[string]any{"base_url": second.BaseURL}); rec.Code != http.StatusOK {
		t.Fatalf("save lyrics URL: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if raw, ok := application.lyricsAuthForBase(first.BaseURL); ok || raw != "" {
		t.Fatalf("stale origin must not migrate legacy credential: raw=%q ok=%v", raw, ok)
	}
	if raw, ok := application.lyricsAuthForBase(second.BaseURL); ok || raw != "" {
		t.Fatalf("new origin must not inherit legacy credential: raw=%q ok=%v", raw, ok)
	}
	ref, host, err := lyricsAuthRefFor(second.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := application.vault.Get(ref, host); err != nil || found {
		t.Fatalf("new origin vault entry should stay absent: found=%v err=%v", found, err)
	}
}

func TestCleanFolderComponentMapsDELControlCharacter(t *testing.T) {
	got := cleanFolderComponent("Song\x7fName")
	if got != "Song_Name" {
		t.Fatalf("cleanFolderComponent(DEL) = %q, want %q", got, "Song_Name")
	}
}

func TestLyricsSaveUnchangedAddressStillReportsMigratedLegacyAuth(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	settings := defaultLyricsSettings()
	settings.BaseURL = "http://127.0.0.1:28884"
	if _, err := application.saveLyricsSettings(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := application.vault.Set(lyricsAuthRef, "legacy-secret", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	rec := postCode(t, application, "/v1/settings/lyrics", map[string]any{"lyrics_path": "/lyrics"})
	if rec.Code != http.StatusOK {
		t.Fatalf("save unchanged lyrics settings: code=%d body=%s", rec.Code, rec.Body.String())
	}
	view := decodeBody(t, rec)["lyrics"].(map[string]any)
	if view["auth_saved"] != true {
		t.Fatalf("unchanged-address save should still report migrated legacy auth: %v", view)
	}
}
