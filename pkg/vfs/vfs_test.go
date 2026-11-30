package vfs

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestOSOpenFileReportsCreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	f, created, err := OS.OpenFile(path)
	if err != nil {
		t.Fatalf("first OpenFile: %v", err)
	}
	if !created {
		t.Fatal("first OpenFile should report created")
	}
	f.Close()

	f, created, err = OS.OpenFile(path)
	if err != nil {
		t.Fatalf("second OpenFile: %v", err)
	}
	defer f.Close()
	if created {
		t.Fatal("second OpenFile should not report created")
	}
}

func TestOSFileReadWriteTruncateSize(t *testing.T) {
	f, _, err := OS.OpenFile(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	size := func() int64 {
		t.Helper()
		n, err := f.Size()
		if err != nil {
			t.Fatalf("Size: %v", err)
		}
		return n
	}
	if _, err := f.WriteAt([]byte("hello"), 0); err != nil {
		t.Fatal(err)
	}
	if got := size(); got != 5 {
		t.Fatalf("size after first write = %d, want 5", got)
	}
	if _, err := f.WriteAt([]byte("x"), 9); err != nil {
		t.Fatal(err)
	}
	if got := size(); got != 10 {
		t.Fatalf("size after write past end = %d, want 10", got)
	}
	if err := f.Truncate(3); err != nil {
		t.Fatal(err)
	}
	if got := size(); got != 3 {
		t.Fatalf("size after truncate = %d, want 3", got)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "hel" {
		t.Fatalf("read %q, want %q", buf, "hel")
	}
	if err := f.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

func TestOSSyncDir(t *testing.T) {
	if err := OS.SyncDir(t.TempDir()); err != nil {
		t.Fatalf("SyncDir: %v", err)
	}
}

func TestOSLockConflicts(t *testing.T) {
	if !lockSupported {
		t.Skip("no file lock on this platform")
	}
	path := filepath.Join(t.TempDir(), "f")
	a, _, err := OS.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, _, err := OS.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err := a.Lock(); err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	if err := b.Lock(); !errors.Is(err, ErrLocked) {
		t.Fatalf("Lock through a second handle = %v, want ErrLocked", err)
	}
	// The lock keeps out other lockers only: reads and writes go on.
	if _, err := b.WriteAt([]byte("b"), 0); err != nil {
		t.Fatalf("write through the other handle: %v", err)
	}
	buf := make([]byte, 1)
	if _, err := a.ReadAt(buf, 0); err != nil || buf[0] != 'b' {
		t.Fatalf("read through the locking handle: %q, %v", buf, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Lock(); err != nil {
		t.Fatalf("Lock after the holder closed: %v", err)
	}
}
