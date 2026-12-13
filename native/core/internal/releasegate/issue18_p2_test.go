package releasegate

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestCheckSmokeReportRejectsMissingVersionAndEmptyChecks(t *testing.T) {
	t.Run("missing version when expected", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "smoke-no-version.json")
		raw, _ := json.Marshal(map[string]any{
			"version": "",
			"passed":  true,
			"checks":  map[string]bool{"bundle_no_python": true},
		})
		writeFile(t, path, string(raw))
		if err := checkSmokeReport(path, "1.0.74"); err == nil {
			t.Fatal("expected checkSmokeReport to fail when version is missing")
		}
	})

	t.Run("empty checks map", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "smoke-no-checks.json")
		raw, _ := json.Marshal(map[string]any{
			"version": "1.0.74",
			"passed":  true,
			"checks":  map[string]bool{},
		})
		writeFile(t, path, string(raw))
		if err := checkSmokeReport(path, "1.0.74"); err == nil {
			t.Fatal("expected checkSmokeReport to fail when checks map is empty")
		}
	})

	t.Run("valid report passes", func(t *testing.T) {
		path := passingSmokeReport(t, "1.0.74")
		if err := checkSmokeReport(path, "1.0.74"); err != nil {
			t.Fatalf("expected valid smoke report to pass, got: %v", err)
		}
	})
}
