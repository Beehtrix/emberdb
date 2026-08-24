package pager

import (
	"os"
	"path/filepath"
	"testing"
)

func tempPager(t *testing.T, pageSize int) *Pager {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	p, err := Open(path, pageSize)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestAllocateWriteRead(t *testing.T) {
	p := tempPager(t, 256)
	id, err := p.AllocatePage()
	if err != nil {
		t.Fatalf("AllocatePage: %v", err)
	}
	if id != 0 {
		t.Fatalf("first page id = %d, want 0", id)
	}
	data := make(Page, 256)
	copy(data, []byte("hello"))
	if err := p.WritePage(id, data); err != nil {
		t.Fatalf("WritePage: %v", err)
	}
	got, err := p.ReadPage(id)
	if err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if string(got[:5]) != "hello" {
		t.Fatalf("read = %q, want hello", got[:5])
	}
}

func TestPersistenceAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	p, err := Open(path, 256)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := p.AllocatePage()
	data := make(Page, 256)
	copy(data, []byte("persist"))
	p.WritePage(id, data)
	p.Sync()
	p.Close()

	p2, err := Open(path, 256)
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if p2.PageCount() != 1 {
		t.Fatalf("PageCount = %d, want 1", p2.PageCount())
	}
	got, _ := p2.ReadPage(id)
	if string(got[:7]) != "persist" {
		t.Fatalf("read = %q, want persist", got[:7])
	}
}

func TestReadOutOfRange(t *testing.T) {
	p := tempPager(t, 256)
	if _, err := p.ReadPage(0); err == nil {
		t.Fatal("expected error reading unallocated page")
	}
}

func TestWrongPageSizeOnReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	p, _ := Open(path, 256)
	p.AllocatePage()
	p.Close()
	// Opening with a different page size leaves the file length non-divisible, so an error is expected.
	if _, err := Open(path, 300); err == nil {
		os.Remove(path)
		t.Fatal("expected error opening with mismatched page size")
	}
}
