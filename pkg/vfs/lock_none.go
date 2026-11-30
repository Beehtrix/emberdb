//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package vfs

import "os"

const lockSupported = false

// lockFile does nothing on systems where the standard library offers neither
// flock nor LockFileEx. There, nothing stops a second process from opening
// the same database.
func lockFile(f *os.File) error { return nil }
