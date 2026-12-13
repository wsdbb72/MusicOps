package smoke

import "testing"

func TestRunnerFinishFailsWhenErrorSet(t *testing.T) {
	r := &runner{
		report: Report{
			Checks: map[string]bool{
				"bundle_no_python": true,
				"core_is_go_built": true,
			},
			Error: "live phase setup failed",
		},
	}
	r.finish()
	if r.report.Passed {
		t.Fatal("expected report.Passed to be false when report.Error is non-empty")
	}
}
