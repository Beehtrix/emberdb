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

func TestLeafSplitAndSearch(t *testing.T) {
	tr := newTree(t, 128) // küçük sayfa → split kolayca tetiklenir
	keys := []string{"01", "02", "03", "04", "05", "06", "07", "08", "09", "10",
		"11", "12", "13", "14", "15", "16", "17", "18", "19", "20"}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatalf("Insert %s: %v", k, err)
		}
	}
	for _, k := range keys {
		got, found, err := tr.Search([]byte(k))
		if err != nil || !found || string(got) != "v"+k {
			t.Fatalf("Search %s = (%q,%v,%v)", k, got, found, err)
		}
	}
	// Kök artık yaprak olmamalı (ağaç büyüdü).
	root, _ := tr.loadNode(tr.rootID)
	if root.isLeaf {
		t.Fatal("root should have grown into an internal node")
	}
}

func TestMultiLevelSplitAndLeafChain(t *testing.T) {
	tr := newTree(t, 64) // çok küçük sayfa → 3 seviyeli ağaç, splitInternal tetiklenir
	const n = 100
	key := func(i int) []byte {
		return []byte{'0' + byte(i/100), '0' + byte((i/10)%10), '0' + byte(i%10)}
	}
	for i := 0; i < n; i++ {
		if err := tr.Insert(key(i), []byte("v")); err != nil {
			t.Fatalf("Insert %d: %v", i, err)
		}
	}
	// splitInternal gerçekten çalıştı mı: kök iç düğüm VE kökün ilk çocuğu da iç düğüm (≥3 seviye).
	root, err := tr.loadNode(tr.rootID)
	if err != nil {
		t.Fatal(err)
	}
	if root.isLeaf {
		t.Fatal("root should be internal after 100 inserts on a 64B page")
	}
	firstChild, err := tr.loadNode(root.children[0])
	if err != nil {
		t.Fatal(err)
	}
	if firstChild.isLeaf {
		t.Fatal("tree should be >= 3 levels (root child also internal) — splitInternal not exercised")
	}
	// Tüm anahtarlar bulunabilmeli.
	for i := 0; i < n; i++ {
		if _, found, err := tr.Search(key(i)); err != nil || !found {
			t.Fatalf("Search %d: found=%v err=%v", i, found, err)
		}
	}
	// nextLeaf zinciri: en soldaki yaprağa in, zinciri yürü — sıralı ve tam olmalı.
	id := tr.rootID
	for {
		nd, err := tr.loadNode(id)
		if err != nil {
			t.Fatal(err)
		}
		if nd.isLeaf {
			break
		}
		id = nd.children[0]
	}
	var chainCount int
	var prev []byte
	for id != 0 {
		nd, err := tr.loadNode(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range nd.keys {
			if prev != nil && string(prev) >= string(k) {
				t.Fatalf("leaf chain not ordered: %q >= %q", prev, k)
			}
			prev = append([]byte(nil), k...)
			chainCount++
		}
		id = nd.nextLeaf
	}
	if chainCount != n {
		t.Fatalf("leaf chain has %d keys, want %d", chainCount, n)
	}
}
