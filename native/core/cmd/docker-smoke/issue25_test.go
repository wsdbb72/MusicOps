package main

import "testing"

func TestIssue25_L24_NonAMD64SkipsHostVersionWithoutRecordingTrue(t *testing.T) {
	r := &runner{
		opts:   options{tag: "1.0.76"},
		checks: map[string]bool{},
	}
	r.checkHostCoreVersion("arm64", "/nonexistent/musicops")
	if _, exists := r.checks["core_version"]; exists {
		t.Fatalf("skipped core_version must not be recorded in checks: %+v", r.checks)
	}
	if _, exists := r.checks["core_version_matches_tag"]; exists {
		t.Fatalf("skipped core_version_matches_tag must not be recorded in checks: %+v", r.checks)
	}
	if len(r.skipped) != 2 || r.skipped[0] != "core_version" || r.skipped[1] != "core_version_matches_tag" {
		t.Fatalf("expected skipped=[core_version core_version_matches_tag], got %+v", r.skipped)
	}
}
