//go:build !windows

package store

import (
	"errors"
	"os"
	"syscall"

	"github.com/digiogithub/pando/internal/safefile"
)

// lockStoreFile takes an exclusive advisory lock on path, creating it if
// needed, and returns the function that releases it.
func lockStoreFile(path string) (func(), error) {
	f, err := safefile.OpenFile(path, os.O_RDWR|os.O_CREATE, 0644)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
