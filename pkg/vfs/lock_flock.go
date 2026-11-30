//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package vfs

import (
	"os"
	"syscall"
)

const lockSupported = true

// lockFile takes a BSD lock with flock. The lock belongs to the open file
// description, so a second open of the same file conflicts with it even in
// the same process, and the kernel drops it when the file is closed or the
// process dies. (A POSIX fcntl lock would belong to the process instead: a
// second open in the same process would get it too, and closing any handle
// to the file would release it.)
func lockFile(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch err {
		case nil:
			return nil
		case syscall.EINTR:
			continue
		case syscall.EWOULDBLOCK:
			return ErrLocked
		default:
			return &os.PathError{Op: "flock", Path: f.Name(), Err: err}
		}
	}
}
