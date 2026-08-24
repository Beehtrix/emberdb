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
	// first separator strictly greater than key -> its left child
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

// Insert adds or updates key->value, splitting nodes as needed.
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
	// Place the separator and the new right child into this internal node.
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

// Delete removes key if present, rebalancing as needed.
func (t *Tree) Delete(key []byte) (bool, error) {
	existed, err := t.del(t.rootID, key)
	if err != nil || !existed {
		return existed, err
	}
	// If the root is now an internal node with a single child, shrink the tree.
	root, err := t.loadNode(t.rootID)
	if err != nil {
		return true, err
	}
	if !root.isLeaf && len(root.keys) == 0 {
		t.rootID = root.children[0] // old root page is leaked (no free list in phase 1)
		if err := t.writeMeta(); err != nil {
			return true, err
		}
	}
	return true, nil
}

// del removes key from the subtree at id; the parent repairs child underflow.
func (t *Tree) del(id pager.PageID, key []byte) (bool, error) {
	n, err := t.loadNode(id)
	if err != nil {
		return false, err
	}
	if n.isLeaf {
		i := leafSearch(n, key)
		if i >= len(n.keys) || !bytes.Equal(n.keys[i], key) {
			return false, nil
		}
		n.keys = append(n.keys[:i], n.keys[i+1:]...)
		n.values = append(n.values[:i], n.values[i+1:]...)
		return true, t.storeNode(id, n)
	}
	ci := childIndex(n, key)
	existed, err := t.del(n.children[ci], key)
	if err != nil || !existed {
		return existed, err
	}
	child, err := t.loadNode(n.children[ci])
	if err != nil {
		return true, err
	}
	if child.sizeBytes() >= t.p.PageSize()/2 {
		return true, nil // no underflow
	}
	if err := t.rebalance(n, ci); err != nil {
		return true, err
	}
	return true, t.storeNode(id, n)
}

// rebalance repairs an underfull child at parent.children[ci]. It merges the
// child with a sibling when the merged node fits in a page; otherwise it
// borrows a single entry from a sibling that can spare one. Merging never
// produces a node larger than a page, so a delete can't overflow serialize.
func (t *Tree) rebalance(parent *node, ci int) error {
	childID := parent.children[ci]
	child, err := t.loadNode(childID)
	if err != nil {
		return err
	}
	pageSize := t.p.PageSize()

	// Prefer a merge that fits within a page.
	if ci > 0 {
		leftID := parent.children[ci-1]
		left, err := t.loadNode(leftID)
		if err != nil {
			return err
		}
		if mergedSizeBytes(left, child, parent.keys[ci-1]) <= pageSize {
			t.mergeInto(parent, ci-1, left, child) // child page is leaked
			return t.storeNode(leftID, left)
		}
	}
	if ci < len(parent.children)-1 {
		rightID := parent.children[ci+1]
		right, err := t.loadNode(rightID)
		if err != nil {
			return err
		}
		if mergedSizeBytes(child, right, parent.keys[ci]) <= pageSize {
			t.mergeInto(parent, ci, child, right) // right page is leaked
			return t.storeNode(childID, child)
		}
	}

	// No merge fits: borrow one entry from a sibling that can spare it, but only
	// when the separator moved up into the parent keeps the parent within a
	// page. With variable-length keys the new separator can be longer than the
	// old one, which would otherwise overflow the parent on the next store.
	if ci > 0 {
		leftID := parent.children[ci-1]
		left, err := t.loadNode(leftID)
		if err != nil {
			return err
		}
		if spareAfterGive(left) && parentSizeAfterBorrowLeft(parent, left, ci) <= pageSize {
			t.borrowFromLeft(parent, ci, left, child)
			return t.storeMany(map[pager.PageID]*node{leftID: left, childID: child})
		}
	}
	if ci < len(parent.children)-1 {
		rightID := parent.children[ci+1]
		right, err := t.loadNode(rightID)
		if err != nil {
			return err
		}
		if spareAfterGive(right) && parentSizeAfterBorrowRight(parent, right, ci) <= pageSize {
			t.borrowFromRight(parent, ci, child, right)
			return t.storeMany(map[pager.PageID]*node{childID: child, rightID: right})
		}
	}

	// No merge fits and no borrow can move a separator up without overflowing
	// the parent (or every sibling holds a single oversized entry); leave the
	// child underfull but valid rather than corrupt a page.
	return nil
}

// mergedSizeBytes returns the serialized size the merged node would have if
// left and right were combined. For internal nodes the parent separator sep is
// pulled down as an extra key, so it is counted; for leaves sep is ignored.
func mergedSizeBytes(left, right *node, sep []byte) int {
	if left.isLeaf {
		return left.sizeBytes() + right.sizeBytes() - headerSize
	}
	return left.sizeBytes() + right.sizeBytes() - headerSize + 2 + len(sep) + 4
}

// parentSizeAfterBorrowLeft returns the parent's serialized size after the child
// borrows one entry from its left sibling at ci-1. The borrow replaces the
// separator parent.keys[ci-1] with left's last key, so only that key's length
// changes; every parent key is stored as len(2)+key+child(4).
func parentSizeAfterBorrowLeft(parent, left *node, ci int) int {
	oldSep := parent.keys[ci-1]
	newSep := left.keys[len(left.keys)-1]
	return parent.sizeBytes() - len(oldSep) + len(newSep)
}

// parentSizeAfterBorrowRight returns the parent's serialized size after the
// child borrows one entry from its right sibling at ci+1. The borrow replaces
// the separator parent.keys[ci] with right's new first key: for an internal
// sibling its current first key moves up; for a leaf sibling its first key moves
// into the child and the following key becomes the separator.
func parentSizeAfterBorrowRight(parent, right *node, ci int) int {
	oldSep := parent.keys[ci]
	var newSep []byte
	if right.isLeaf {
		newSep = right.keys[1]
	} else {
		newSep = right.keys[0]
	}
	return parent.sizeBytes() - len(oldSep) + len(newSep)
}

// spareAfterGive reports whether a node can lose one entry and stay non-empty.
func spareAfterGive(n *node) bool { return len(n.keys) > 1 }

// borrowFromLeft moves left's last entry into child's front and updates the
// separator in the parent.
func (t *Tree) borrowFromLeft(parent *node, ci int, left, child *node) {
	last := len(left.keys) - 1
	if child.isLeaf {
		child.keys = insertBytesAt(child.keys, 0, left.keys[last])
		child.values = insertBytesAt(child.values, 0, left.values[last])
		left.keys = left.keys[:last]
		left.values = left.values[:last]
		parent.keys[ci-1] = append([]byte(nil), child.keys[0]...)
	} else {
		sep := parent.keys[ci-1]
		child.keys = insertBytesAt(child.keys, 0, sep)
		child.children = insertChildAt(child.children, 0, left.children[len(left.children)-1])
		parent.keys[ci-1] = append([]byte(nil), left.keys[last]...)
		left.keys = left.keys[:last]
		left.children = left.children[:len(left.children)-1]
	}
}

// borrowFromRight moves right's first entry into child's end and updates the
// separator in the parent.
func (t *Tree) borrowFromRight(parent *node, ci int, child, right *node) {
	if child.isLeaf {
		child.keys = append(child.keys, append([]byte(nil), right.keys[0]...))
		child.values = append(child.values, append([]byte(nil), right.values[0]...))
		right.keys = right.keys[1:]
		right.values = right.values[1:]
		parent.keys[ci] = append([]byte(nil), right.keys[0]...)
	} else {
		sep := parent.keys[ci]
		child.keys = append(child.keys, append([]byte(nil), sep...))
		child.children = append(child.children, right.children[0])
		parent.keys[ci] = append([]byte(nil), right.keys[0]...)
		right.keys = right.keys[1:]
		right.children = right.children[1:]
	}
}

// mergeInto folds the right node into the left node. sepIndex is the index of
// the separator in the parent between them; it is removed.
func (t *Tree) mergeInto(parent *node, sepIndex int, left, right *node) {
	if left.isLeaf {
		left.keys = append(left.keys, right.keys...)
		left.values = append(left.values, right.values...)
		left.nextLeaf = right.nextLeaf
	} else {
		left.keys = append(left.keys, append([]byte(nil), parent.keys[sepIndex]...))
		left.keys = append(left.keys, right.keys...)
		left.children = append(left.children, right.children...)
	}
	parent.keys = append(parent.keys[:sepIndex], parent.keys[sepIndex+1:]...)
	parent.children = append(parent.children[:sepIndex+1], parent.children[sepIndex+2:]...)
}

// storeMany writes several nodes; used when a rebalance touches two pages.
func (t *Tree) storeMany(m map[pager.PageID]*node) error {
	for id, n := range m {
		if err := t.storeNode(id, n); err != nil {
			return err
		}
	}
	return nil
}

// checkInvariants verifies structural correctness; used by tests.
func (t *Tree) checkInvariants() error {
	if _, err := t.checkNode(t.rootID, nil, nil, true); err != nil {
		return err
	}
	// Is the leaf chain globally ordered?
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
			// upper bound is EXCLUSIVE: a left child's keys must be strictly below the separator (hi);
			// a key equal to hi belongs to the right sibling (B+tree: sep = right leaf's first key).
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
