//go:build !unix

package sqlitemigrate

func checkTempDiskSpace(dir string, needed int64) error {
	return nil
}
