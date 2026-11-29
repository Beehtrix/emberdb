package db

import (
	"fmt"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/vfs"
)

// memPath is the database path used on in-memory file systems.
const memPath = "test.db"

// openTest opens path on fs with o and fails the test on error.
func openTest(t *testing.T, fs vfs.FS, path string, o Options) *DB {
	t.Helper()
	o.fs = fs
	d, err := Open(path, &o)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return d
}

// memDB opens a new database on a fresh in-memory file system.
func memDB(t *testing.T, pageSize int) (*DB, *crashfs.FS) {
	t.Helper()
	fs := crashfs.New()
	return openTest(t, fs, memPath, Options{PageSize: pageSize}), fs
}

func mustPut(t *testing.T, d *DB, k, v string) {
	t.Helper()
	if err := d.Put([]byte(k), []byte(v)); err != nil {
		t.Fatalf("Put %s: %v", k, err)
	}
}

// dump returns every committed key and value.
func dump(t *testing.T, d *DB) map[string]string {
	t.Helper()
	m := map[string]string{}
	if err := d.Scan(func(k, v []byte) bool {
		m[string(k)] = string(v)
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return m
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// assertNoLeaks checks that every page of the file is exactly one of: the
// meta page, a page of the tree, or a page on the free list.
func assertNoLeaks(t *testing.T, d *DB) {
	t.Helper()
	if err := leakCheck(d); err != nil {
		t.Fatal(err)
	}
}

// leakCheck is assertNoLeaks returning an error, for callers that add context.
func leakCheck(d *DB) error {
	return d.View(func(tx *Tx) error {
		count := tx.snap.pageCount
		owner := map[pager.PageID]string{0: "meta"}
		claim := func(id pager.PageID, who string) error {
			if int(id) >= count {
				return fmt.Errorf("%s page %d is past the end of the database (%d pages)", who, id, count)
			}
			if prev, ok := owner[id]; ok {
				return fmt.Errorf("page %d belongs to both the %s and the %s", id, prev, who)
			}
			owner[id] = who
			return nil
		}
		if err := tx.tree.Pages(func(id pager.PageID) error { return claim(id, "tree") }); err != nil {
			return err
		}
		if err := walkFree(snapStore{d, tx.snap.seq}, tx.snap.freeHead, count, func(id pager.PageID) error { return claim(id, "free list") }); err != nil {
			return err
		}
		if len(owner) != count {
			return fmt.Errorf("only %d of %d pages are accounted for: pages leaked", len(owner), count)
		}
		return nil
	})
}
