// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

//go:build windows

package ipc

import (
	"fmt"
	"os"
)

// errTokenPermissive is never returned on Windows (see checkTokenFilePrivate);
// it exists so EnsureToken compiles on every platform.
var errTokenPermissive = fmt.Errorf("%w: readable by group or others", ErrTokenInsecure)

// checkTokenFilePrivate is a no-op on Windows: Unix permission bits do not
// apply and the file inherits the ACL of the (per-user) product directory.
func checkTokenFilePrivate(os.FileInfo) error { return nil }

// isChmodUnsupported reports chmod errors to ignore. Windows only honours the
// read-only bit, so every chmod failure is ignored there.
func isChmodUnsupported(error) bool { return true }
