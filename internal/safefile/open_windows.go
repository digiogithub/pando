package safefile

import (
	"errors"
	"os"
)

// OpenFile is os.OpenFile, but it fails when path is a link. Windows has no
// flag for it, so a link created between the check and the open is followed.
func OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, &os.PathError{Op: "open", Path: path, Err: errors.New("is a link")}
	}
	return os.OpenFile(path, flag, perm)
}
