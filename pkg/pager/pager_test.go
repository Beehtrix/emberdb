package pager

import (
	"path/filepath"
	"testing"

	"github.com/retgere5/emberdb/pkg/vfs"
)

func openFile(t *testing.T, path string) vfs.File {
	t.Helper()
	f, _, err := vfs.OS.OpenFile(path)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	return f
}

func tempPager(t *testing.T, pageSize int) *Pager {
	t.Helper()
	p, err := Open(openFile(t, filepath.Join(t.TempDir(), "test.db")), pageSize)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestAppendWriteRead(t *testing.T) {
	p := tempPager(t, 256)
	data := make(Page, 256)
	copy(data, []byte("hello"))
	if err := p.WritePage(0, data); err != nil {
		t.Fatalf("WritePage: %v", err)
	}
	if p.PageCount() != 1 {
		t.Fatalf("PageCount after append = %d, want 1", p.PageCount())
	}
	got, err := p.ReadPage(0)
	if err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if string(got[:5]) != "hello" {
		t.Fatalf("read = %q, want hello", got[:5])
	}

	// Writing an existing page overwrites it in place.
	copy(data, []byte("HELLO"))
	if err := p.WritePage(0, data); err != nil {
		t.Fatalf("WritePage overwrite: %v", err)
	}
	if p.PageCount() != 1 {
		t.Fatalf("PageCount after overwrite = %d, want 1", p.PageCount())
	}
	got, _ = p.ReadPage(0)
	if string(got[:5]) != "HELLO" {
		t.Fatalf("read after overwrite = %q, want HELLO", got[:5])
	}
}

func TestWriteBeyondEndFails(t *testing.T) {
	p := tempPager(t, 256)
	if err := p.WritePage(0, make(Page, 256)); err != nil {
		t.Fatal(err)
	}
	if err := p.WritePage(2, make(Page, 256)); err == nil {
		t.Fatal("expected an error writing past the end of the file")
	}
	if p.PageCount() != 1 {
		t.Fatalf("PageCount = %d, want 1", p.PageCount())
	}
}

func TestPersistenceAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	p, err := Open(openFile(t, path), 256)
	if err != nil {
		t.Fatal(err)
	}
	data := make(Page, 256)
	copy(data, []byte("persist"))
	if err := p.WritePage(0, data); err != nil {
		t.Fatal(err)
	}
	p.Sync()
	p.Close()

	p2, err := Open(openFile(t, path), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if p2.PageCount() != 1 {
		t.Fatalf("PageCount = %d, want 1", p2.PageCount())
	}
	got, _ := p2.ReadPage(0)
	if string(got[:7]) != "persist" {
		t.Fatalf("read = %q, want persist", got[:7])
	}
}

func TestReadOutOfRange(t *testing.T) {
	p := tempPager(t, 256)
	if _, err := p.ReadPage(0); err == nil {
		t.Fatal("expected error reading a page that does not exist")
	}
}

func TestWrongPageSizeOnReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	p, err := Open(openFile(t, path), 256)
	if err != nil {
		t.Fatal(err)
	}
	p.WritePage(0, make(Page, 256))
	p.Close()

	// A different page size leaves the file length non-divisible, so Open must fail.
	f := openFile(t, path)
	defer f.Close()
	if _, err := Open(f, 300); err == nil {
		t.Fatal("expected error opening with a mismatched page size")
	}
}
