package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/digiogithub/pando/internal/fileutil"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/search"
	"github.com/digiogithub/pando/pkg/product"
)

const (
	// defaultMaxFileSize is the file size limit above which a file is skipped
	// during scanning (256 MiB).
	defaultMaxFileSize = 256 * 1024 * 1024
)

// scanner walks a directory tree and produces a list of SnapshotFile entries.
type scanner struct {
	maxFileSize int64
}

// newScanner creates a scanner with the default max file size limit.
func newScanner() *scanner {
	return &scanner{maxFileSize: defaultMaxFileSize}
}

// newScannerWithLimit creates a scanner with a custom max file size limit.
func newScannerWithLimit(maxFileSize int64) *scanner {
	return &scanner{maxFileSize: maxFileSize}
}

// alwaysSkipDirs contains directory names that are always excluded from
// scanning regardless of ignore file rules.
var alwaysSkipDirs = []string{
	".pando",
	".git",
}

// Scan walks rootDir recursively and returns a SnapshotFile for every file
// that passes the ignore rules. Directories are recorded without hashing.
// If rootDir is not a recognised project directory (e.g. the user's home
// directory) the scan is skipped and an empty list is returned to avoid
// traversing huge directory trees.
func (sc *scanner) Scan(rootDir string) ([]SnapshotFile, error) {
	if !fileutil.IsSafeWorkingDirectory(rootDir) {
		logging.Debug("scanner: skipping scan – not a project directory", "dir", rootDir)
		return nil, nil
	}
	return sc.scan(rootDir)
}

// ScanScoped walks rootDir the same way as Scan but without the
// project-directory guard. It is meant for scoped snapshots whose root is a
// sub-directory of the project (a design artifact directory, for instance) and
// therefore carries no project marker of its own. The caller is responsible for
// proving that rootDir is contained in a legitimate project tree.
func (sc *scanner) ScanScoped(rootDir string) ([]SnapshotFile, error) {
	info, err := os.Stat(rootDir)
	if err != nil {
		return nil, fmt.Errorf("scanner: stat scoped root %s: %w", rootDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("scanner: scoped root %s is not a directory", rootDir)
	}
	return sc.scan(rootDir)
}

// scan is the shared walk used by Scan and ScanScoped.
func (sc *scanner) scan(rootDir string) ([]SnapshotFile, error) {
	ignoreMatcher, err := search.LoadIgnoreFiles(rootDir)
	if err != nil {
		// Non-fatal: proceed without ignore rules.
		logging.Error("scanner: failed to load ignore files", "dir", rootDir, "error", err)
		ignoreMatcher = &search.IgnoreMatcher{}
	}

	var files []SnapshotFile

	err = filepath.Walk(rootDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			// Log and skip paths that cannot be stat-ed.
			logging.Error("scanner: walk error", "path", path, "error", walkErr)
			return nil
		}

		// Skip the root itself.
		if path == rootDir {
			return nil
		}

		name := info.Name()
		isDir := info.IsDir()

		// Skip always-ignored directories.
		if isDir && isAlwaysSkipped(name) {
			logging.Debug("scanner: skipping directory", "path", path)
			return filepath.SkipDir
		}

		// Apply .gitignore / .pandoignore rules.
		if ignoreMatcher.Matches(path, isDir) {
			logging.Debug("scanner: ignored by ignore rules", "path", path)
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}

		// Compute relative path from rootDir for portability.
		relPath, err := filepath.Rel(rootDir, path)
		if err != nil {
			relPath = path
		}
		relPath = filepath.ToSlash(relPath)

		if isDir {
			files = append(files, SnapshotFile{
				Path:    relPath,
				ModTime: info.ModTime().Unix(),
				IsDir:   true,
			})
			return nil
		}

		// Skip files that exceed the size limit.
		if info.Size() > sc.maxFileSize {
			logging.Debug("scanner: skipping large file", "path", path, "size", info.Size(), "limit", sc.maxFileSize)
			return nil
		}

		hash, err := hashFile(path)
		if err != nil {
			logging.Error("scanner: failed to hash file", "path", path, "error", err)
			return nil
		}

		files = append(files, SnapshotFile{
			Path:    relPath,
			Hash:    hash,
			Size:    info.Size(),
			ModTime: info.ModTime().Unix(),
			IsDir:   false,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scanner: walk %s: %w", rootDir, err)
	}

	logging.Debug("scanner: scan complete", "dir", rootDir, "files", len(files))
	return files, nil
}

// isAlwaysSkipped returns true when the directory name should unconditionally
// be excluded from snapshots.
func isAlwaysSkipped(name string) bool {
	// The state folder of the running product (pkg/product); ".pando" stays
	// in the list so a composed build never snapshots a plain Pando's folder.
	if strings.EqualFold(name, product.DirName()) {
		return true
	}
	for _, skip := range alwaysSkipDirs {
		if strings.EqualFold(name, skip) {
			return true
		}
	}
	return false
}

// hashFile computes the SHA-256 digest of a file and returns it as a hex string.
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("hash file open %s: %w", path, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash file read %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
