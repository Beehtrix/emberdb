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
// In a leaf, keys[i] maps to values[i] and nextLeaf links the leaves from
// left to right. In an internal node the keys are separators and children[i]
// holds the subtree for the i-th gap, so len(children) == len(keys)+1.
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

// deserialize reconstructs a node from a page. Every length is checked against
// the page, so a damaged or foreign page gives an error instead of a panic.
func deserialize(buf pager.Page) (*node, error) {
	if len(buf) < headerSize {
		return nil, fmt.Errorf("page of %d bytes is shorter than a node header", len(buf))
	}
	n := &node{}
	count := int(binary.LittleEndian.Uint16(buf[1:]))
	r := pageReader{buf: buf, off: headerSize}
	switch buf[0] {
	case flagLeaf:
		n.isLeaf = true
		n.nextLeaf = pager.PageID(binary.LittleEndian.Uint32(buf[3:]))
		for i := 0; i < count; i++ {
			k, err := r.bytes16()
			if err != nil {
				return nil, err
			}
			v, err := r.bytes16()
			if err != nil {
				return nil, err
			}
			n.keys = append(n.keys, k)
			n.values = append(n.values, v)
		}
	case flagInternal:
		n.children = append(n.children, pager.PageID(binary.LittleEndian.Uint32(buf[3:])))
		for i := 0; i < count; i++ {
			k, err := r.bytes16()
			if err != nil {
				return nil, err
			}
			child, err := r.uint32()
			if err != nil {
				return nil, err
			}
			n.keys = append(n.keys, k)
			n.children = append(n.children, pager.PageID(child))
		}
	default:
		return nil, fmt.Errorf("unknown node type %d", buf[0])
	}
	return n, nil
}

// pageReader reads the fields of a node page in order and fails instead of
// reading past the end of the page.
type pageReader struct {
	buf pager.Page
	off int
}

func (r *pageReader) take(n int) ([]byte, error) {
	if r.off+n > len(r.buf) {
		return nil, fmt.Errorf("node entry runs past the end of the page")
	}
	b := r.buf[r.off : r.off+n]
	r.off += n
	return b, nil
}

// bytes16 reads a 2-byte length followed by that many bytes, and copies them.
func (r *pageReader) bytes16() ([]byte, error) {
	l, err := r.take(2)
	if err != nil {
		return nil, err
	}
	b, err := r.take(int(binary.LittleEndian.Uint16(l)))
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), b...), nil
}

func (r *pageReader) uint32() (uint32, error) {
	b, err := r.take(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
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
