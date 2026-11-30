// Package vfs is the thin file system layer the storage code runs on. It
// exists so tests can swap the operating system for an in-memory file system
// that simulates crashes and power loss.
package vfs

import "errors"

// ErrLocked is returned by File.Lock when another handle holds the lock.
var ErrLocked = errors.New("vfs: file is locked by another handle")

// File is what the storage layers need from an open file: the methods of
// *os.File they use, and a lock.
type File interface {
	ReadAt(p []byte, off int64) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	Sync() error
	Truncate(size int64) error
	Size() (int64, error)
	// Lock takes an exclusive lock on the file for this handle, without
	// waiting: if another handle holds it, in this process or another, Lock
	// returns ErrLocked. Closing the handle releases the lock. The lock only
	// keeps out other lockers; it does not stop reads or writes.
	Lock() error
	Close() error
}

// FS opens files and makes new directory entries durable.
type FS interface {
	// OpenFile opens name for reading and writing, creating it if it does not
	// exist. created reports whether the file was created by this call.
	OpenFile(name string) (f File, created bool, err error)
	// SyncDir makes the creation of files in dir durable. Without it a crash
	// can lose a newly created file even if its contents were synced.
	SyncDir(dir string) error
}

// OS is the file system of the operating system.
var OS FS = osFS{}
