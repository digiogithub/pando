// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

//go:build !windows

package ipc

import (
	"fmt"
	"os"
	"syscall"
)

var (
	errTokenPermissive   = fmt.Errorf("%w: readable by group or others", ErrTokenInsecure)
	errTokenForeignOwner = fmt.Errorf("%w: owned by another user", ErrTokenInsecure)
)

// checkTokenFilePrivate rejects a token file that another OS user could have
// planted (foreign owner) or read (group/other permission bits).
func checkTokenFilePrivate(st os.FileInfo) error {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		return errTokenForeignOwner
	}
	if st.Mode().Perm()&0o077 != 0 {
		return errTokenPermissive
	}
	return nil
}

func isChmodUnsupported(error) bool { return false }
