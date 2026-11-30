package vfs

import "os"

type osFS struct{}

func (osFS) OpenFile(name string) (File, bool, error) {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err == nil {
		return osFile{f}, false, nil
	}
	if !os.IsNotExist(err) {
		return nil, false, err
	}
	f, err = os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, false, err
	}
	return osFile{f}, true, nil
}

func (osFS) SyncDir(dir string) error { return syncDir(dir) }

type osFile struct {
	*os.File
}

func (f osFile) Size() (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// Lock takes the platform's file lock; see lockFile.
func (f osFile) Lock() error { return lockFile(f.File) }
