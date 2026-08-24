package btree

import (
	"math/rand"
	"path/filepath"
	"sort"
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
	tr := newTree(t, 128) // small page makes a split easy to trigger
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
	// The root should no longer be a leaf (the tree has grown).
	root, _ := tr.loadNode(tr.rootID)
	if root.isLeaf {
		t.Fatal("root should have grown into an internal node")
	}
}

func TestMultiLevelSplitAndLeafChain(t *testing.T) {
	tr := newTree(t, 64) // tiny page -> 3-level tree, exercises splitInternal
	const n = 100
	key := func(i int) []byte {
		return []byte{'0' + byte(i/100), '0' + byte((i/10)%10), '0' + byte(i%10)}
	}
	for i := 0; i < n; i++ {
		if err := tr.Insert(key(i), []byte("v")); err != nil {
			t.Fatalf("Insert %d: %v", i, err)
		}
	}
	// Did splitInternal actually run: root internal AND root's first child also internal (>=3 levels).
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
		t.Fatal("tree should be >= 3 levels (root child also internal): splitInternal not exercised")
	}
	// Every key must be findable.
	for i := 0; i < n; i++ {
		if _, found, err := tr.Search(key(i)); err != nil || !found {
			t.Fatalf("Search %d: found=%v err=%v", i, found, err)
		}
	}
	// nextLeaf chain: descend to the leftmost leaf and walk it -- must be ordered and complete.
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

func TestScanOrderedAndPersistent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scan.db")
	p, _ := pager.Open(path, 128)
	tr, _ := Open(p)

	keys := []string{"20", "05", "13", "01", "18", "09", "14", "02", "11", "07",
		"16", "03", "19", "08", "12", "04", "17", "06", "15", "10"}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatal(err)
		}
	}
	p.Sync()
	p.Close()

	// Reopen -> persistence.
	p2, _ := pager.Open(path, 128)
	defer p2.Close()
	tr2, err := Open(p2)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := tr2.Scan(func(k, v []byte) bool {
		got = append(got, string(k))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	want := append([]string(nil), keys...)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("scanned %d keys, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scan order[%d] = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestInvariantsHoldOnSplitTree(t *testing.T) {
	tr := newTree(t, 64) // tiny page -> 3-level tree, exercises splitInternal
	for i := 0; i < 80; i++ {
		k := []byte{byte('A' + i/26), byte('a' + i%26)}
		if err := tr.Insert(k, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.checkInvariants(); err != nil {
		t.Fatalf("invariants should hold on a freshly built tree: %v", err)
	}
	// An empty tree must also be valid.
	empty := newTree(t, 64)
	if err := empty.checkInvariants(); err != nil {
		t.Fatalf("empty tree invariants: %v", err)
	}
}

func TestInvariantsCatchBoundaryViolation(t *testing.T) {
	tr := newTree(t, 64)
	// 2-level tree: internal root with leaf children.
	for i := 0; i < 20; i++ {
		k := []byte{byte('a' + i/10), byte('0' + i%10)}
		if err := tr.Insert(k, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	root, err := tr.loadNode(tr.rootID)
	if err != nil {
		t.Fatal(err)
	}
	if root.isLeaf || len(root.children) < 2 {
		t.Fatalf("test setup: expected split internal root, got isLeaf=%v children=%d", root.isLeaf, len(root.children))
	}
	sep := append([]byte(nil), root.keys[0]...)
	leftID, rightID := root.children[0], root.children[1]
	left, err := tr.loadNode(leftID)
	if err != nil {
		t.Fatal(err)
	}
	right, err := tr.loadNode(rightID)
	if err != nil {
		t.Fatal(err)
	}
	if !left.isLeaf || !right.isLeaf {
		t.Skip("children are not leaves in this shape; skipping targeted boundary test")
	}
	if len(right.keys) == 0 || string(right.keys[0]) != string(sep) {
		t.Fatalf("test setup: right child's first key %q != separator %q", right.keys[0], sep)
	}
	// Move the separator key from the right child to the left: the flat leaf-chain order is
	// preserved (single copy), but the left child now holds a key equal to its upper bound (sep) -> a structural bound violation.
	right.keys = right.keys[1:]
	right.values = right.values[1:]
	left.keys = append(left.keys, sep)
	left.values = append(left.values, []byte("v"))
	if err := tr.storeNode(leftID, left); err != nil {
		t.Fatal(err)
	}
	if err := tr.storeNode(rightID, right); err != nil {
		t.Fatal(err)
	}
	// Flat leaf-chain order is still ascending, so check (d) misses it; the structural check (c) must catch it.
	if err := tr.checkInvariants(); err == nil {
		t.Fatal("checkInvariants accepted a key equal to the parent separator in the left child; upper bound must be exclusive")
	}
}

func TestDeleteBasic(t *testing.T) {
	tr := newTree(t, 4096)
	for _, k := range []string{"a", "b", "c"} {
		tr.Insert([]byte(k), []byte("v"))
	}
	existed, err := tr.Delete([]byte("b"))
	if err != nil || !existed {
		t.Fatalf("Delete b = (%v,%v)", existed, err)
	}
	if _, found, _ := tr.Search([]byte("b")); found {
		t.Fatal("b still present after delete")
	}
	if _, found, _ := tr.Search([]byte("a")); !found {
		t.Fatal("a wrongly removed")
	}
	if existed, _ := tr.Delete([]byte("zzz")); existed {
		t.Fatal("delete of missing key reported existed")
	}
}

func TestDeleteWithMergeShrinksTree(t *testing.T) {
	tr := newTree(t, 64) // tiny page -> 3-level tree, exercises internal merge
	var keys []string
	for i := 1; i <= 60; i++ {
		keys = append(keys, string([]byte{'0' + byte(i/10), '0' + byte(i%10)}))
	}
	for _, k := range keys {
		tr.Insert([]byte(k), []byte("v"+k))
	}
	for _, k := range keys {
		existed, err := tr.Delete([]byte(k))
		if err != nil || !existed {
			t.Fatalf("Delete %s = (%v,%v)", k, existed, err)
		}
		if err := tr.checkInvariants(); err != nil {
			t.Fatalf("invariants broken after deleting %s: %v", k, err)
		}
	}
	var count int
	tr.Scan(func(k, v []byte) bool { count++; return true })
	if count != 0 {
		t.Fatalf("expected empty tree, scanned %d keys", count)
	}
}

func TestDeleteDescendingRebalancesLeftSiblings(t *testing.T) {
	tr := newTree(t, 64) // 3-level tree
	var keys []string
	for i := 1; i <= 60; i++ {
		keys = append(keys, string([]byte{'0' + byte(i/10), '0' + byte(i%10)}))
	}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatal(err)
		}
	}
	// Delete in DESCENDING order -> underflow is always at the right edge -> exercises borrowFromLeft + merge-left.
	for i := len(keys) - 1; i >= 0; i-- {
		k := keys[i]
		existed, err := tr.Delete([]byte(k))
		if err != nil || !existed {
			t.Fatalf("Delete %s = (%v,%v)", k, existed, err)
		}
		if err := tr.checkInvariants(); err != nil {
			t.Fatalf("invariants broken after deleting %s: %v", k, err)
		}
	}
	var count int
	tr.Scan(func(k, v []byte) bool { count++; return true })
	if count != 0 {
		t.Fatalf("expected empty tree, scanned %d keys", count)
	}
}

func TestOracleRandomOps(t *testing.T) {
	tr := newTree(t, 64) // tiny page -> heavy splitInternal + internal borrow/merge
	oracle := map[string]string{}
	rng := rand.New(rand.NewSource(1)) // fixed seed for reproducibility

	for i := 0; i < 5000; i++ {
		k := []byte{byte('0' + rng.Intn(10)), byte('0' + rng.Intn(10))}
		ks := string(k)
		if rng.Intn(3) == 0 {
			if _, err := tr.Delete(k); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			delete(oracle, ks)
		} else {
			v := []byte("v" + ks + "_" + string(rune('a'+rng.Intn(26))))
			if err := tr.Insert(k, v); err != nil {
				t.Fatalf("Insert: %v", err)
			}
			oracle[ks] = string(v)
		}
		if i%250 == 0 {
			if err := tr.checkInvariants(); err != nil {
				t.Fatalf("invariants broken at op %d: %v", i, err)
			}
		}
	}
	for ks, want := range oracle {
		got, found, err := tr.Search([]byte(ks))
		if err != nil || !found || string(got) != want {
			t.Fatalf("Search %s = (%q,%v,%v), want %s", ks, got, found, err, want)
		}
	}
	var scanned []string
	tr.Scan(func(k, v []byte) bool { scanned = append(scanned, string(k)); return true })
	if len(scanned) != len(oracle) {
		t.Fatalf("scan has %d keys, oracle has %d", len(scanned), len(oracle))
	}
	for i := 1; i < len(scanned); i++ {
		if scanned[i-1] >= scanned[i] {
			t.Fatalf("scan not strictly ordered at %d: %s >= %s", i, scanned[i-1], scanned[i])
		}
	}
}

func TestOracleVariableKeySizes(t *testing.T) {
	configs := []struct {
		name   string
		page   int
		maxKey int
		maxVal int
	}{
		{"page64", 64, 8, 6},
		{"page128", 128, 18, 16},
		{"page256", 256, 40, 38},
		{"page4096", 4096, 200, 300},
	}
	for _, cfg := range configs {
		cfg := cfg
		t.Run(cfg.name, func(t *testing.T) {
			tr := newTree(t, cfg.page)
			oracle := map[string]string{}
			rng := rand.New(rand.NewSource(42))
			randBytes := func(n int, base byte) []byte {
				b := make([]byte, n)
				for i := range b {
					b[i] = base + byte(rng.Intn(26))
				}
				return b
			}
			for i := 0; i < 4000; i++ {
				kb := randBytes(1+rng.Intn(cfg.maxKey), 'a')
				ks := string(kb)
				if rng.Intn(3) == 0 {
					if _, err := tr.Delete(kb); err != nil {
						t.Fatalf("Delete: %v", err)
					}
					delete(oracle, ks)
				} else {
					vb := randBytes(1+rng.Intn(cfg.maxVal), 'A')
					if err := tr.Insert(kb, vb); err != nil {
						t.Fatalf("Insert: %v", err)
					}
					oracle[ks] = string(vb)
				}
				if i%200 == 0 {
					if err := tr.checkInvariants(); err != nil {
						t.Fatalf("invariants at op %d: %v", i, err)
					}
				}
			}
			for ks, want := range oracle {
				got, found, err := tr.Search([]byte(ks))
				if err != nil || !found || string(got) != want {
					t.Fatalf("Search %q: found=%v err=%v got=%q want=%q", ks, found, err, got, want)
				}
			}
			var count int
			tr.Scan(func(k, v []byte) bool { count++; return true })
			if count != len(oracle) {
				t.Fatalf("scan has %d keys, oracle has %d", count, len(oracle))
			}
		})
	}
}
