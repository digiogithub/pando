// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package ipc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/digiogithub/pando/pkg/product"
)

// LockInfo is stored inside the lock file so other instances can find this primary's ports.
type LockInfo struct {
	InstanceID string    `json:"instance_id"`
	PID        int       `json:"pid"`
	PubPort    int       `json:"pub_port"`
	RPCPort    int       `json:"rpc_port"`
	StartedAt  time.Time `json:"started_at"`
}

const (
	// lockInfoReadTimeout / lockInfoReadDelay bound the retry used when the lock
	// file cannot be parsed, which is normally a race with the primary writing
	// it. The bound is wall-clock time, not a number of attempts: the writer may
	// be descheduled for a long time between creating (or truncating) the file
	// and writing it, and a short attempt budget then turned a transient empty
	// file into "parse lock file: unexpected end of JSON input" under load.
	lockInfoReadTimeout = time.Second
	lockInfoReadDelay   = 20 * time.Millisecond
)

// lockFilePath returns the path to the IPC lock file for the given workdir.
func lockFilePath(workdir string) string {
	return filepath.Join(workdir, product.DirName(), "ipc.lock")
}

// writeLockInfo serialises info into f, replacing its previous content.
//
// The document is encoded up front and written at offset 0 before the file is
// truncated to its new length, so the file is never left empty while it is
// rewritten (a failover winner rewrites the previous leader's file in place).
// Readers can still observe a mix of the new document and the tail of a longer
// old one, which is why every reader goes through waitForLockInfoRetry.
func writeLockInfo(f *os.File, info *LockInfo) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	return f.Truncate(int64(len(data)))
}

// readLockInfo reads the LockInfo from path without holding the lock.
func readLockInfo(path string) (*LockInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info LockInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("parse lock file: %w", err)
	}
	return &info, nil
}

// waitForLockInfoRetry reads the lock file, retrying for up to
// lockInfoReadTimeout while it is unreadable or unparseable. A starting leader
// creates the file before writing it, and a failover winner rewrites it in
// place (see writeLockInfo), so a reader can see an empty file, a document
// still being copied, or a new document followed by the tail of a longer old
// one. Writing a temp file and renaming it over the lock file would avoid that,
// but it would replace the inode the leader holds its flock on, letting a
// second process lock the new file and become a second leader; readers retry
// instead. Without the retry the caller would conclude "there is no primary"
// while another process is actually holding the lock, and would start a second
// primary on the same database.
func waitForLockInfoRetry(path string) (*LockInfo, error) {
	deadline := time.Now().Add(lockInfoReadTimeout)
	for {
		info, err := readLockInfo(path)
		if err == nil {
			return info, nil
		}
		if os.IsNotExist(err) || time.Now().After(deadline) {
			return nil, err
		}
		time.Sleep(lockInfoReadDelay)
	}
}

// ReadLockForPath reads the IPC lock file for the given workdir and returns
// the LockInfo written by the primary instance. It returns an error satisfying
// os.IsNotExist when no lock file exists. A file caught mid-rewrite (empty or
// half-written) is retried briefly instead of being reported as unparseable.
func ReadLockForPath(workdir string) (*LockInfo, error) {
	return waitForLockInfoRetry(lockFilePath(workdir))
}

// readHeldLockInfo reads the LockInfo through lockFile, the open lock file this
// process holds as leader (see AcquireLock). Reading through the held handle
// works on every platform, including Windows where the file is held open.
func readHeldLockInfo(lockFile *os.File) (*LockInfo, error) {
	st, err := lockFile.Stat()
	if err != nil {
		return nil, err
	}
	data := make([]byte, st.Size())
	if _, err := lockFile.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var info LockInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("parse lock file: %w", err)
	}
	return &info, nil
}

// updateLockPorts records pubPort and rpcPort in the lock file this process
// holds as leader, keeping every other field.
func updateLockPorts(lockFile *os.File, pubPort, rpcPort int) error {
	info, err := readHeldLockInfo(lockFile)
	if err != nil {
		return err
	}
	info.PubPort = pubPort
	info.RPCPort = rpcPort
	return writeLockInfo(lockFile, info)
}
