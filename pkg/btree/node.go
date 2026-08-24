package btree

import (
	"encoding/binary"
	"fmt"

	"github.com/retgere5/emberdb/pkg/pager"
)

const (
	flagInternal = 0
	flagLeaf     = 1
	headerSize   = 7 // flag(1) + count(2) + (nextLeaf|firstChild)(4)
)

// node is the in-memory form of a B+tree page.
//
// Leaf:     keys[i] -> values[i]; nextLeaf links leaves left-to-right.
// Internal: keys are separators; children[i] holds the subtree for the
//           i-th gap, so len(children) == len(keys)+1.
type node struct {
	isLeaf   bool
	keys     [][]byte
	values   [][]byte       // leaf only
	nextLeaf pager.PageID   // leaf only (0 = none)
	children []pager.PageID // internal only
}

// serialize writes the node into a page of the given size.
func (n *node) serialize(pageSize int) (pager.Page, error) {
	buf := make(pager.Page, pageSize)
	binary.LittleEndian.PutUint16(buf[1:], uint16(len(n.keys)))
	off := headerSize
	if n.isLeaf {
		buf[0] = flagLeaf
		binary.LittleEndian.PutUint32(buf[3:], uint32(n.nextLeaf))
		for i := range n.keys {
			k, v := n.keys[i], n.values[i]
			if off+2+len(k)+2+len(v) > pageSize {
				return nil, fmt.Errorf("leaf overflow during serialize")
			}
			binary.LittleEndian.PutUint16(buf[off:], uint16(len(k)))
			off += 2
			off += copy(buf[off:], k)
			binary.LittleEndian.PutUint16(buf[off:], uint16(len(v)))
			off += 2
			off += copy(buf[off:], v)
		}
	} else {
		buf[0] = flagInternal
		binary.LittleEndian.PutUint32(buf[3:], uint32(n.children[0]))
		for i := range n.keys {
			k := n.keys[i]
			if off+2+len(k)+4 > pageSize {
				return nil, fmt.Errorf("internal overflow during serialize")
			}
			binary.LittleEndian.PutUint16(buf[off:], uint16(len(k)))
			off += 2
			off += copy(buf[off:], k)
			binary.LittleEndian.PutUint32(buf[off:], uint32(n.children[i+1]))
			off += 4
		}
	}
	return buf, nil
}

// deserialize reconstructs a node from a page.
func deserialize(buf pager.Page) (*node, error) {
	n := &node{}
	count := int(binary.LittleEndian.Uint16(buf[1:]))
	off := headerSize
	if buf[0] == flagLeaf {
		n.isLeaf = true
		n.nextLeaf = pager.PageID(binary.LittleEndian.Uint32(buf[3:]))
		for i := 0; i < count; i++ {
			kl := int(binary.LittleEndian.Uint16(buf[off:]))
			off += 2
			k := append([]byte(nil), buf[off:off+kl]...)
			off += kl
			vl := int(binary.LittleEndian.Uint16(buf[off:]))
			off += 2
			v := append([]byte(nil), buf[off:off+vl]...)
			off += vl
			n.keys = append(n.keys, k)
			n.values = append(n.values, v)
		}
	} else {
		n.isLeaf = false
		n.children = append(n.children, pager.PageID(binary.LittleEndian.Uint32(buf[3:])))
		for i := 0; i < count; i++ {
			kl := int(binary.LittleEndian.Uint16(buf[off:]))
			off += 2
			k := append([]byte(nil), buf[off:off+kl]...)
			off += kl
			child := pager.PageID(binary.LittleEndian.Uint32(buf[off:]))
			off += 4
			n.keys = append(n.keys, k)
			n.children = append(n.children, child)
		}
	}
	return n, nil
}

// sizeBytes reports the serialized size of the node.
func (n *node) sizeBytes() int {
	size := headerSize
	if n.isLeaf {
		for i := range n.keys {
			size += 2 + len(n.keys[i]) + 2 + len(n.values[i])
		}
	} else {
		for i := range n.keys {
			size += 2 + len(n.keys[i]) + 4
		}
	}
	return size
}
