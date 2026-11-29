package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/wal"
)

func scanAll(t *testing.T, tx *Tx) map[string]string {
	t.Helper()
	got := map[string]string{}
	if err := tx.Scan(func(k, v []byte) bool { got[string(k)] = string(v); return true }); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return got
}

func TestReadTxSeesSnapshot(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	mustPut(t, d, "a", "1")
	r, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	mustPut(t, d, "a", "2")
	mustPut(t, d, "b", "1")
	if v, found, err := r.Get([]byte("a")); err != nil || !found || string(v) != "1" {
		t.Fatalf("a reader that began before the commit gets a = %q, %v, %v, want 1", v, found, err)
	}
	if _, found, err := r.Get([]byte("b")); err != nil || found {
		t.Fatalf("a reader sees b, committed after it began (err %v)", err)
	}
	if v, _, _ := d.Get([]byte("a")); string(v) != "2" {
		t.Fatalf("d.Get(a) = %q, want 2", v)
	}
	r2, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	if v, _, _ := r2.Get([]byte("a")); string(v) != "2" {
		t.Fatalf("a reader that began after the commit gets a = %q, want 2", v)
	}
	if err := r.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := r2.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestReadTxIsReadOnly(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	mustPut(t, d, "a", "1")
	r, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	if r.Writable() {
		t.Fatal("a read transaction says it is writable")
	}
	if err := r.Put([]byte("a"), []byte("2")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Put = %v, want ErrReadOnly", err)
	}
	if _, err := r.Delete([]byte("a")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Delete = %v, want ErrReadOnly", err)
	}
	if err := r.Commit(); err != nil {
		t.Fatalf("Commit of a read transaction = %v, want nil", err)
	}
	if _, _, err := r.Get([]byte("a")); !errors.Is(err, ErrTxDone) {
		t.Fatalf("Get after Commit = %v, want ErrTxDone", err)
	}
	if v, _, _ := d.Get([]byte("a")); string(v) != "1" {
		t.Fatalf("a = %q after the refused writes, want 1", v)
	}
}

func TestCommitWritesOnlyTheLog(t *testing.T) {
	d, fs := memDB(t, 128)
	defer d.Close()
	mustPut(t, d, "a", "1")
	if b, _ := fs.ReadFile(memPath); len(b) != 0 {
		t.Fatalf("the database file has %d bytes before any checkpoint, want 0", len(b))
	}
	if err := d.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if b, _ := fs.ReadFile(memPath); len(b) != d.latest.pageCount*128 {
		t.Fatalf("after the checkpoint the file has %d bytes, want %d pages of 128", len(b), d.latest.pageCount)
	}
	if n := walSize(t, fs); n != wal.HeaderSize {
		t.Fatalf("the log is %d bytes after the checkpoint, want %d", n, wal.HeaderSize)
	}
}

func TestCheckpointWaitsForOldestReader(t *testing.T) {
	fs := crashfs.New()
	d := openTest(t, fs, memPath, Options{PageSize: 128, CheckpointSize: 1})
	for i := 0; i < 20; i++ {
		mustPut(t, d, fmt.Sprintf("k%02d", i), "old")
	}
	if n := walSize(t, fs); n != wal.HeaderSize {
		t.Fatalf("the log is %d bytes with no reader open, want %d", n, wal.HeaderSize)
	}
	want := dump(t, d)
	r, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		mustPut(t, d, fmt.Sprintf("k%02d", i%30), fmt.Sprintf("new%d", i))
		if n := walSize(t, fs); n <= wal.HeaderSize {
			t.Fatalf("commit %d: the log was reset while a reader needs it", i)
		}
	}
	if got := scanAll(t, r); !sameMap(got, want) {
		t.Fatalf("the reader sees %v, want its snapshot %v", got, want)
	}
	if err := r.Rollback(); err != nil {
		t.Fatal(err)
	}
	mustPut(t, d, "k00", "last")
	if n := walSize(t, fs); n != wal.HeaderSize {
		t.Fatalf("the log is %d bytes once the reader ended, want %d", n, wal.HeaderSize)
	}

	// A reader that is never ended keeps the log from starting over, but
	// nothing fails, and Close does not wait for it.
	expect := dump(t, d)
	if _, err := d.BeginRead(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		k := fmt.Sprintf("x%d", i)
		mustPut(t, d, k, "1")
		expect[k] = "1"
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close with a reader still open: %v", err)
	}
	if n := walSize(t, fs); n != wal.HeaderSize {
		t.Fatalf("the log is %d bytes after Close, want %d", n, wal.HeaderSize)
	}
	d2 := openTest(t, fs, memPath, Options{})
	defer d2.Close()
	if got := dump(t, d2); !sameMap(got, expect) {
		t.Fatalf("after reopening: %v, want %v", got, expect)
	}
}

// freePages counts the pages on the free list of the latest commit.
func freePages(t *testing.T, d *DB) int {
	t.Helper()
	n := 0
	err := d.View(func(tx *Tx) error {
		return walkFree(snapStore{d, tx.snap.seq}, tx.snap.freeHead, tx.snap.pageCount, func(pager.PageID) error {
			n++
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReaderSurvivesPageReuse(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	val := strings.Repeat("v", 20)
	for i := 0; i < 200; i++ {
		mustPut(t, d, fmt.Sprintf("k%03d", i), val)
	}
	want := dump(t, d)
	r, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	for i := 0; i < 150; i++ {
		if _, err := d.Delete([]byte(fmt.Sprintf("k%03d", i))); err != nil {
			t.Fatal(err)
		}
	}
	freed := freePages(t, d)
	for i := 0; i < 150; i++ {
		mustPut(t, d, fmt.Sprintf("n%03d", i), val)
	}
	if left := freePages(t, d); freed == 0 || left >= freed {
		t.Fatalf("%d pages freed and %d still free after refilling: pages were not reused", freed, left)
	}
	if err := d.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if got := scanAll(t, r); !sameMap(got, want) {
		t.Fatalf("the reader no longer sees its snapshot after pages were reused")
	}
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	assertNoLeaks(t, d)
}
