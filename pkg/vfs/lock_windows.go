//go:build windows

package vfs

import (
	"os"
	"syscall"
	"unsafe"
)

const lockSupported = true

var procLockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2
	errorLockViolation      = syscall.Errno(33) // ERROR_LOCK_VIOLATION
)

// lockFile locks one byte of the file for this handle with LockFileEx.
// Windows byte-range locks are mandatory: no other handle can read or write a
// locked byte. So the byte is the very last one a file could have, where no
// page will ever be (bbolt does the same). The system releases the lock when
// the handle is closed, including when the process dies.
func lockFile(f *os.File) error {
	ol := syscall.Overlapped{Offset: ^uint32(0), OffsetHigh: ^uint32(0)}
	r, _, err := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r != 0 {
		return nil
	}
	if err == errorLockViolation {
		return ErrLocked
	}
	return &os.PathError{Op: "LockFileEx", Path: f.Name(), Err: err}
}
