package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"

	"github.com/retgere5/emberdb/pkg/pager"
)

const (
	metaMagic  = 0xE3B0DB01
	metaPageID = pager.PageID(0)
)

// Tree is a B+tree stored across the pager's pages. Page 0 is the meta page.
type Tree struct {
	p      *pager.Pager
	rootID pager.PageID
}

// Open initializes a tree over the pager. A fresh file gets a meta page and an
// empty leaf root; an existing file has its meta read back.
func Open(p *pager.Pager) (*Tree, error) {
	t := &Tree{p: p}
	if p.PageCount() == 0 {
		if _, err := p.AllocatePage(); err != nil { // page 0 = meta
			return nil, err
		}
		rootID, err := p.AllocatePage() // page 1 = empty leaf root
		if err != nil {
			return nil, err
		}
		t.rootID = rootID
		if err := t.storeNode(rootID, &node{isLeaf: true}); err != nil {
			return nil, err
		}
		if err := t.writeMeta(); err != nil {
			return nil, err
		}
		return t, nil
	}
	if err := t.readMeta(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Tree) writeMeta() error {
	buf := make(pager.Page, t.p.PageSize())
	binary.LittleEndian.PutUint32(buf[0:], metaMagic)
	binary.LittleEndian.PutUint32(buf[4:], uint32(t.p.PageSize()))
	binary.LittleEndian.PutUint32(buf[8:], uint32(t.rootID))
	return t.p.WritePage(metaPageID, buf)
}

func (t *Tree) readMeta() error {
	buf, err := t.p.ReadPage(metaPageID)
	if err != nil {
		return err
	}
	if binary.LittleEndian.Uint32(buf[0:]) != metaMagic {
		return fmt.Errorf("bad magic: not an emberdb file")
	}
	if int(binary.LittleEndian.Uint32(buf[4:])) != t.p.PageSize() {
		return fmt.Errorf("page size mismatch with stored meta")
	}
	t.rootID = pager.PageID(binary.LittleEndian.Uint32(buf[8:]))
	return nil
}

func (t *Tree) loadNode(id pager.PageID) (*node, error) {
	buf, err := t.p.ReadPage(id)
	if err != nil {
		return nil, err
	}
	return deserialize(buf)
}

func (t *Tree) storeNode(id pager.PageID, n *node) error {
	buf, err := n.serialize(t.p.PageSize())
	if err != nil {
		return err
	}
	return t.p.WritePage(id, buf)
}

// leafSearch returns the index where key is or should be inserted.
func leafSearch(n *node, key []byte) int {
	return sort.Search(len(n.keys), func(i int) bool {
		return bytes.Compare(n.keys[i], key) >= 0
	})
}

// childIndex returns which child of an internal node to descend into for key.
func childIndex(n *node, key []byte) int {
	// first separator strictly greater than key → its left child
	i := sort.Search(len(n.keys), func(i int) bool {
		return bytes.Compare(n.keys[i], key) > 0
	})
	return i
}

// Search returns the value for key if present.
func (t *Tree) Search(key []byte) ([]byte, bool, error) {
	id := t.rootID
	for {
		n, err := t.loadNode(id)
		if err != nil {
			return nil, false, err
		}
		if n.isLeaf {
			i := leafSearch(n, key)
			if i < len(n.keys) && bytes.Equal(n.keys[i], key) {
				return n.values[i], true, nil
			}
			return nil, false, nil
		}
		id = n.children[childIndex(n, key)]
	}
}

// maxEntryBytes is the largest a single entry may be, so at least 3 fit per page.
func (t *Tree) maxEntryBytes() int {
	return (t.p.PageSize() - headerSize) / 3
}

// Insert adds or updates key→value, splitting nodes as needed.
func (t *Tree) Insert(key, value []byte) error {
	if 2+len(key)+2+len(value) > t.maxEntryBytes() {
		return fmt.Errorf("entry too large: %d bytes (max %d)", 2+len(key)+2+len(value), t.maxEntryBytes())
	}
	split, sepKey, rightID, err := t.insert(t.rootID, key, value)
	if err != nil {
		return err
	}
	if split {
		newRoot := &node{
			isLeaf:   false,
			keys:     [][]byte{sepKey},
			children: []pager.PageID{t.rootID, rightID},
		}
		newRootID, err := t.p.AllocatePage()
		if err != nil {
			return err
		}
		if err := t.storeNode(newRootID, newRoot); err != nil {
			return err
		}
		t.rootID = newRootID
		return t.writeMeta()
	}
	return nil
}

// insert descends to the correct leaf, inserts, and splits on the way back up.
// When a node splits it returns the separator key and the new right page id.
func (t *Tree) insert(id pager.PageID, key, value []byte) (bool, []byte, pager.PageID, error) {
	n, err := t.loadNode(id)
	if err != nil {
		return false, nil, 0, err
	}

	if n.isLeaf {
		i := leafSearch(n, key)
		if i < len(n.keys) && bytes.Equal(n.keys[i], key) {
			n.values[i] = append([]byte(nil), value...)
		} else {
			n.keys = insertBytesAt(n.keys, i, key)
			n.values = insertBytesAt(n.values, i, value)
		}
		if n.sizeBytes() <= t.p.PageSize() {
			return false, nil, 0, t.storeNode(id, n)
		}
		return t.splitLeaf(id, n)
	}

	ci := childIndex(n, key)
	split, sepKey, rightID, err := t.insert(n.children[ci], key, value)
	if err != nil {
		return false, nil, 0, err
	}
	if !split {
		return false, nil, 0, nil
	}
	// Ayracı ve yeni sağ çocuğu bu iç düğüme yerleştir.
	n.keys = insertBytesAt(n.keys, ci, sepKey)
	n.children = insertChildAt(n.children, ci+1, rightID)
	if n.sizeBytes() <= t.p.PageSize() {
		return false, nil, 0, t.storeNode(id, n)
	}
	return t.splitInternal(id, n)
}

// splitLeaf splits an overfull leaf into [id | newRight] and returns the
// separator (first key of the right leaf).
func (t *Tree) splitLeaf(id pager.PageID, n *node) (bool, []byte, pager.PageID, error) {
	mid := len(n.keys) / 2
	right := &node{
		isLeaf:   true,
		keys:     append([][]byte(nil), n.keys[mid:]...),
		values:   append([][]byte(nil), n.values[mid:]...),
		nextLeaf: n.nextLeaf,
	}
	rightID, err := t.p.AllocatePage()
	if err != nil {
		return false, nil, 0, err
	}
	n.keys = n.keys[:mid]
	n.values = n.values[:mid]
	n.nextLeaf = rightID
	if err := t.storeNode(id, n); err != nil {
		return false, nil, 0, err
	}
	if err := t.storeNode(rightID, right); err != nil {
		return false, nil, 0, err
	}
	sep := append([]byte(nil), right.keys[0]...)
	return true, sep, rightID, nil
}

// splitInternal splits an overfull internal node, promoting the middle key.
func (t *Tree) splitInternal(id pager.PageID, n *node) (bool, []byte, pager.PageID, error) {
	mid := len(n.keys) / 2
	sep := append([]byte(nil), n.keys[mid]...)
	right := &node{
		isLeaf:   false,
		keys:     append([][]byte(nil), n.keys[mid+1:]...),
		children: append([]pager.PageID(nil), n.children[mid+1:]...),
	}
	rightID, err := t.p.AllocatePage()
	if err != nil {
		return false, nil, 0, err
	}
	n.keys = n.keys[:mid]
	n.children = n.children[:mid+1]
	if err := t.storeNode(id, n); err != nil {
		return false, nil, 0, err
	}
	if err := t.storeNode(rightID, right); err != nil {
		return false, nil, 0, err
	}
	return true, sep, rightID, nil
}

func insertBytesAt(s [][]byte, i int, v []byte) [][]byte {
	s = append(s, nil)
	copy(s[i+1:], s[i:])
	s[i] = append([]byte(nil), v...)
	return s
}

func insertChildAt(s []pager.PageID, i int, v pager.PageID) []pager.PageID {
	s = append(s, 0)
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}

// firstLeaf descends to the leftmost leaf.
func (t *Tree) firstLeaf() (pager.PageID, error) {
	id := t.rootID
	for {
		n, err := t.loadNode(id)
		if err != nil {
			return 0, err
		}
		if n.isLeaf {
			return id, nil
		}
		id = n.children[0]
	}
}

// Scan visits every key in ascending order until fn returns false.
func (t *Tree) Scan(fn func(key, value []byte) bool) error {
	id, err := t.firstLeaf()
	if err != nil {
		return err
	}
	for id != 0 {
		n, err := t.loadNode(id)
		if err != nil {
			return err
		}
		for i := range n.keys {
			if !fn(n.keys[i], n.values[i]) {
				return nil
			}
		}
		id = n.nextLeaf
	}
	return nil
}

// checkInvariants verifies structural correctness; used by tests.
func (t *Tree) checkInvariants() error {
	if _, err := t.checkNode(t.rootID, nil, nil, true); err != nil {
		return err
	}
	// Yaprak zinciri global sıralı mı?
	var prev []byte
	first := true
	var chainErr error
	if err := t.Scan(func(k, v []byte) bool {
		if !first && bytes.Compare(prev, k) >= 0 {
			chainErr = fmt.Errorf("leaf chain not ordered: %q >= %q", prev, k)
			return false
		}
		prev = append([]byte(nil), k...)
		first = false
		return true
	}); err != nil {
		return err
	}
	return chainErr
}

// checkNode returns the depth of the subtree and validates ordering/bounds.
// lo/hi are inherited bounds from ancestors (nil = unbounded).
func (t *Tree) checkNode(id pager.PageID, lo, hi []byte, isRoot bool) (int, error) {
	n, err := t.loadNode(id)
	if err != nil {
		return 0, err
	}
	for i := range n.keys {
		if i > 0 && bytes.Compare(n.keys[i-1], n.keys[i]) >= 0 {
			return 0, fmt.Errorf("keys not increasing in page %d", id)
		}
		if lo != nil && bytes.Compare(n.keys[i], lo) < 0 {
			return 0, fmt.Errorf("key %q below lower bound %q in page %d", n.keys[i], lo, id)
		}
		if hi != nil && bytes.Compare(n.keys[i], hi) >= 0 {
			// üst sınır DIŞLAYICI: sol çocuğun anahtarları ayraçtan (hi) kesin küçük olmalı;
			// hi'ye eşit anahtar sağ kardeşe aittir (B+tree: sep = sağ yaprağın ilk anahtarı).
			return 0, fmt.Errorf("key %q at or above upper bound %q in page %d", n.keys[i], hi, id)
		}
	}
	if n.isLeaf {
		return 1, nil
	}
	if len(n.children) != len(n.keys)+1 {
		return 0, fmt.Errorf("internal page %d: %d children, %d keys", id, len(n.children), len(n.keys))
	}
	depth := -1
	for i, childID := range n.children {
		clo, chi := lo, hi
		if i > 0 {
			clo = n.keys[i-1]
		}
		if i < len(n.keys) {
			chi = n.keys[i]
		}
		d, err := t.checkNode(childID, clo, chi, false)
		if err != nil {
			return 0, err
		}
		if depth == -1 {
			depth = d
		} else if d != depth {
			return 0, fmt.Errorf("uneven leaf depth under page %d", id)
		}
	}
	return depth + 1, nil
}
