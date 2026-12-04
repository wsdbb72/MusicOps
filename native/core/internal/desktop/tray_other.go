//go:build !windows

package desktop

import "log"

func startNativeTray(_ TrayActions, _ *log.Logger) func() {
	return func() {}
}
