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

// Insert adds or updates key→value. This version errors on overflow;
// Task 4 replaces it with real splitting.
func (t *Tree) Insert(key, value []byte) error {
	if 2+len(key)+2+len(value) > t.maxEntryBytes() {
		return fmt.Errorf("entry too large: %d bytes (max %d)", 2+len(key)+2+len(value), t.maxEntryBytes())
	}
	n, err := t.loadNode(t.rootID)
	if err != nil {
		return err
	}
	if !n.isLeaf {
		return fmt.Errorf("multi-level insert not implemented until Task 4")
	}
	i := leafSearch(n, key)
	if i < len(n.keys) && bytes.Equal(n.keys[i], key) {
		n.values[i] = value
	} else {
		n.keys = append(n.keys, nil)
		copy(n.keys[i+1:], n.keys[i:])
		n.keys[i] = append([]byte(nil), key...)
		n.values = append(n.values, nil)
		copy(n.values[i+1:], n.values[i:])
		n.values[i] = append([]byte(nil), value...)
	}
	if n.sizeBytes() > t.p.PageSize() {
		return fmt.Errorf("leaf full: splitting not implemented until Task 4")
	}
	return t.storeNode(t.rootID, n)
}
