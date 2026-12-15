package app

import (
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
)

func TestQobuzUpgradeAdmitsChecksEveryAlbumTrack(t *testing.T) {
	plan := SearchPlan{
		Scene: "upgrade",
		LibraryTracks: []localWorkflowTrack{
			{Codec: "flac"},
			{Codec: "flac"},
		},
	}
	if !qobuzUpgradeAdmits(plan, qobuz.FileURLResult{BitDepth: 24}) {
		t.Fatal("24bit should upgrade 16bit flacs")
	}
	if qobuzUpgradeAdmits(plan, qobuz.FileURLResult{BitDepth: 16}) {
		t.Fatal("16bit must not replace existing flac")
	}
}

func TestScrubRedactsBearerAndTokenParameters(t *testing.T) {
	got := scrub("Authorization: Bearer abc.def-123 access_token=secret&token=abc123")
	for _, secret := range []string{"abc.def-123", "secret", "abc123"} {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked: %q", secret, got)
		}
	}
}
