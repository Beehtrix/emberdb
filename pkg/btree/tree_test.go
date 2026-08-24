package btree

import (
	"path/filepath"
	"testing"

	"github.com/retgere5/emberdb/pkg/pager"
)

func newTree(t *testing.T, pageSize int) *Tree {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tree.db")
	p, err := pager.Open(path, pageSize)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return tr
}

func TestInsertSearchSmall(t *testing.T) {
	tr := newTree(t, 4096)
	pairs := map[string]string{"a": "1", "b": "2", "c": "3"}
	for k, v := range pairs {
		if err := tr.Insert([]byte(k), []byte(v)); err != nil {
			t.Fatalf("Insert %s: %v", k, err)
		}
	}
	for k, want := range pairs {
		got, found, err := tr.Search([]byte(k))
		if err != nil || !found || string(got) != want {
			t.Fatalf("Search %s = (%q,%v,%v), want %s", k, got, found, err, want)
		}
	}
	if _, found, _ := tr.Search([]byte("zzz")); found {
		t.Fatal("found nonexistent key")
	}
}

func TestInsertUpdatesValue(t *testing.T) {
	tr := newTree(t, 4096)
	tr.Insert([]byte("k"), []byte("v1"))
	tr.Insert([]byte("k"), []byte("v2"))
	got, _, _ := tr.Search([]byte("k"))
	if string(got) != "v2" {
		t.Fatalf("got %q, want v2", got)
	}
}
