//go:build linux

package ioprio

import (
	"runtime"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	ioPrioWhoProcess = 1
	ioPrioClassShift = 13
	ioPrioClassBE    = 2
	ioPrioClassIdle  = 3
	ioPrioBEIdle     = 7
)

// LowerBackground 锁定当前 OS 线程并尝试将其 I/O 调度优先级降到后台最低档。
// 先读取并保存线程原优先级，返回的 restore 会恢复原优先级再解锁线程，
// 避免把低优先级泄漏给 Go 运行时线程池中的后续前台任务。
// 容器缺少权限或内核不支持时保持原优先级，restore 仍会正确解锁当前线程。
func LowerBackground() func() {
	runtime.LockOSThread()
	original, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, uintptr(ioPrioWhoProcess), uintptr(unix.Gettid()), 0)
	if errno != 0 {
		return func() { runtime.UnlockOSThread() }
	}
	applied := false
	if ok, _ := setThreadPriority(ioPrioBEValue(ioPrioBEIdle)); ok {
		applied = true
	} else if ok, _ := setThreadPriority(ioPrioClassValue(ioPrioClassIdle, 0)); ok {
		applied = true
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if applied {
				_, _ = setThreadPriority(original)
			}
			runtime.UnlockOSThread()
		})
	}
}

func ioPrioBEValue(level uintptr) uintptr {
	return ioPrioClassValue(ioPrioClassBE, level)
}

func ioPrioClassValue(class, level uintptr) uintptr {
	return (class << ioPrioClassShift) | (level & ((1 << ioPrioClassShift) - 1))
}

func setThreadPriority(priority uintptr) (bool, error) {
	// 只作用于调用方当前 OS 线程，避免影响同进程中的其他工作线程。
	_, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, uintptr(ioPrioWhoProcess), uintptr(unix.Gettid()), priority)
	if errno == 0 {
		return true, nil
	}
	return false, errno
}
