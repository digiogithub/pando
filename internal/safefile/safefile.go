// Package safefile writes files in a folder that somebody else may have
// prepared. A link placed where Pando writes must not lead the write elsewhere.
//
// Only the last part of the path is protected here. Links in the folders above
// it are checked when the configuration loads (config.checkProjectLinks).
package safefile

import (
	"os"
	"path/filepath"
)

// CreateTemp creates a new file next to path, with a name nobody can guess.
// The caller writes it, closes it and renames it to path.
func CreateTemp(path string, perm os.FileMode) (*os.File, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(perm); err != nil && !os.IsPermission(err) {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

// WriteFile replaces path with data in one step. A link at path is replaced,
// not followed.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	f, err := CreateTemp(path, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
