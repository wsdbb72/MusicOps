package updater

import (
	"strings"
	"testing"
)

func TestWindowsHandoffWaitsForCoreProcesses(t *testing.T) {
	for _, proc := range []string{"MusicOps.exe", "musicops-core.exe", "apple-music-wrapper.exe", "MusicOps-worker.exe"} {
		if !strings.Contains(windowsHandoff, "'"+proc+"'") {
			t.Errorf("windowsHandoff missing expected process %q", proc)
		}
	}
}
