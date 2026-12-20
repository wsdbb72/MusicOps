//go:build !linux

package ioprio

// LowerBackground 在非 Linux 平台没有等价的线程级 I/O 优先级接口，保持 no-op。
func LowerBackground() func() {
	return func() {}
}
