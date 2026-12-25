// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package ipc

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/digiogithub/pando/pkg/product"
)

// The IPC bus of a workdir is protected by a per-workdir shared secret, the
// "IPC token". It lives next to the IPC lock file, readable only by the owning
// OS user (file 0600 inside the 0700 product directory). Every process of that
// user that may legitimately talk to the bus (the leader, its followers, CLI
// tools, a Pando instance delegating to another project) can read it; processes
// of other OS users cannot, so they cannot connect to the bus at all (see
// security.go for how the token is checked on both sockets).
//
// The token is created once and then kept across restarts and failover: a
// follower promoted to leader reads the same file and binds its bus with the
// same token, so the other followers keep working without re-reading anything.

const (
	// tokenFileName is the token file inside <workdir>/<product dir>.
	tokenFileName = "ipc.token"

	// tokenBytes is the amount of random data in a token (hex encoded on disk).
	tokenBytes = 32

	// tokenReadAttempts / tokenReadDelay bound the retry used when the token
	// file is caught while another process is still creating it (only possible
	// on filesystems without hard links, see createTokenFile).
	tokenReadAttempts = 10
	tokenReadDelay    = 20 * time.Millisecond
)

var (
	// ErrNoToken is returned when an IPC socket would be created without a token.
	ErrNoToken = errors.New("ipc: no IPC auth token")

	// ErrTokenInsecure is returned when the token file exists but cannot be
	// trusted: it is owned by another OS user or readable by group/others.
	ErrTokenInsecure = errors.New("ipc: IPC token file is not private to the current user")

	// errTokenMalformed is returned when the token file does not hold a token.
	errTokenMalformed = errors.New("ipc: IPC token file is malformed")
)

// TokenFilePath returns the path of the IPC token file for workdir.
func TokenFilePath(workdir string) string {
	return filepath.Join(workdir, product.DirName(), tokenFileName)
}

// LoadToken reads the IPC token of workdir. It never creates the file: use it
// to reach a bus owned by another workdir (cross-project delegation, instance
// browsing). It returns an error satisfying os.IsNotExist when the file is
// missing, and ErrTokenInsecure when the file is not private to this user.
func LoadToken(workdir string) (string, error) {
	path := TokenFilePath(workdir)
	var lastErr error
	for i := 0; i < tokenReadAttempts; i++ {
		tok, err := readTokenFile(path)
		if err == nil {
			return tok, nil
		}
		lastErr = err
		if !errors.Is(err, errTokenMalformed) {
			return "", err
		}
		time.Sleep(tokenReadDelay)
	}
	return "", lastErr
}

// EnsureToken returns the IPC token of workdir, creating it when missing. Every
// instance of the workdir calls it before taking its IPC role, so the file
// exists before any bus is bound and before any follower dials. Creation is
// atomic and never replaces an existing token, so concurrent first starts agree
// on a single token.
//
// A token file that is readable by group/others (or malformed) is replaced by
// a fresh token: the old one must be considered leaked. A file owned by another
// OS user is never touched and makes EnsureToken fail.
func EnsureToken(workdir string) (string, error) {
	dir := filepath.Join(workdir, product.DirName())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("ipc: create %s directory: %w", product.DirName(), err)
	}
	path := TokenFilePath(workdir)

	for attempt := 0; attempt < 3; attempt++ {
		tok, err := LoadToken(workdir)
		switch {
		case err == nil:
			return tok, nil
		case os.IsNotExist(err):
			// Create it below.
		case errors.Is(err, errTokenMalformed), errors.Is(err, errTokenPermissive):
			if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
				return "", fmt.Errorf("ipc: replace untrusted IPC token file: %w", rmErr)
			}
		default:
			return "", err
		}

		tok, err = newToken()
		if err != nil {
			return "", err
		}
		created, err := createTokenFile(dir, path, tok)
		if err != nil {
			return "", err
		}
		if created {
			return tok, nil
		}
		// Another process created it first: loop and read theirs.
	}
	return LoadToken(workdir)
}

// newToken returns a fresh random hex-encoded token.
func newToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("ipc: generate IPC token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// createTokenFile writes tok to path without ever replacing an existing file.
// It reports created=false when another process won the race.
//
// The token is written to a private temporary file first and then hard-linked
// into place, so readers never observe a partially written token. Filesystems
// without hard links fall back to an O_EXCL create (readers retry briefly).
func createTokenFile(dir, path, tok string) (created bool, err error) {
	tmp, err := os.CreateTemp(dir, tokenFileName+".tmp-*")
	if err != nil {
		return false, fmt.Errorf("ipc: create IPC token file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	// CreateTemp already uses 0600; be explicit in case of an odd umask/FS.
	if err := tmp.Chmod(0o600); err != nil && !isChmodUnsupported(err) {
		_ = tmp.Close()
		return false, fmt.Errorf("ipc: chmod IPC token file: %w", err)
	}
	if _, err := tmp.WriteString(tok + "\n"); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("ipc: write IPC token file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("ipc: sync IPC token file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("ipc: close IPC token file: %w", err)
	}

	linkErr := os.Link(tmpPath, path)
	if linkErr == nil {
		return true, nil
	}
	if os.IsExist(linkErr) {
		return false, nil
	}

	// No hard-link support: exclusive create of the final file.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("ipc: create IPC token file: %w (link: %v)", err, linkErr)
	}
	_, werr := f.WriteString(tok + "\n")
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(path)
		return false, fmt.Errorf("ipc: write IPC token file: %w", errors.Join(werr, cerr))
	}
	return true, nil
}

// readTokenFile reads and validates the token file at path.
func readTokenFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if err := checkTokenFilePrivate(st); err != nil {
		return "", err
	}

	buf := make([]byte, 2*tokenBytes+16)
	n, _ := f.Read(buf)
	tok := strings.TrimSpace(string(buf[:n]))
	if len(tok) != 2*tokenBytes {
		return "", errTokenMalformed
	}
	if _, err := hex.DecodeString(tok); err != nil {
		return "", errTokenMalformed
	}
	return tok, nil
}
