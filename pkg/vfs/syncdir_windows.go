//go:build windows

package vfs

// syncDir is a no-op on Windows: directories cannot be fsynced there, and NTFS
// journals the metadata of a file when the file itself is flushed.
func syncDir(dir string) error { return nil }
