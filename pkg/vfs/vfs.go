// Package vfs is the thin file system layer the storage code runs on. It
// exists so tests can swap the operating system for an in-memory file system
// that simulates crashes and power loss.
package vfs

// File is the subset of *os.File the storage layers need.
type File interface {
	ReadAt(p []byte, off int64) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	Sync() error
	Truncate(size int64) error
	Size() (int64, error)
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
