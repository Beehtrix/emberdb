//go:build !windows

package vfs

import "os"

// syncDir fsyncs the directory itself, which is what makes a newly created
// file's directory entry survive a power loss on Unix file systems.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}
