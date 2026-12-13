//go:build unix

package sqlitemigrate

import (
	"fmt"
	"syscall"
)

const tempSpaceHeadroomBytes = 16 << 20

func checkTempDiskSpace(dir string, needed int64) error {
	if needed <= 0 {
		return nil
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return nil
	}
	avail := uint64(stat.Bavail) * uint64(stat.Bsize)
	required := uint64(needed) + tempSpaceHeadroomBytes
	if avail < required {
		return fmt.Errorf("临时目录可用空间不足（需要 %d 字节，可用 %d 字节）", required, avail)
	}
	return nil
}
