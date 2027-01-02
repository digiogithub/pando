//go:build !windows

package safefile

import (
	"os"
	"syscall"
)

// OpenFile is os.OpenFile, but it fails when path is a link.
func OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
}
