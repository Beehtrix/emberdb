package btree

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/retgere5/emberdb/pkg/pager"
)

func TestDeserializeRejectsUnknownFlag(t *testing.T) {
	buf := make(pager.Page, 64)
	buf[0] = 2
	if _, err := deserialize(buf); err == nil {
		t.Fatal("deserialize accepted a page with an unknown type byte")
	}
}

func TestDeserializeRejectsOverrunningEntry(t *testing.T) {
	buf := make(pager.Page, 64)
	buf[0] = flagLeaf
	binary.LittleEndian.PutUint16(buf[1:], 1)               // one entry
	binary.LittleEndian.PutUint16(buf[headerSize:], 0xFFFF) // key length far past the page
	if _, err := deserialize(buf); err == nil {
		t.Fatal("deserialize accepted a key length that runs past the page")
	}
}

func TestDeserializeRejectsTooManyEntries(t *testing.T) {
	buf := make(pager.Page, 64)
	buf[0] = flagInternal
	binary.LittleEndian.PutUint16(buf[1:], 1000)
	if _, err := deserialize(buf); err == nil {
		t.Fatal("deserialize accepted 1000 entries in a 64-byte page")
	}
}

func TestDeserializeRejectsShortBuffer(t *testing.T) {
	if _, err := deserialize(make(pager.Page, 3)); err == nil {
		t.Fatal("deserialize accepted a 3-byte buffer")
	}
}

func TestLeafRoundTrip(t *testing.T) {
	n := &node{
		isLeaf:   true,
		keys:     [][]byte{[]byte("a"), []byte("bb"), []byte("ccc")},
		values:   [][]byte{[]byte("1"), []byte("22"), []byte("333")},
		nextLeaf: 7,
	}
	buf, err := n.serialize(256)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	got, err := deserialize(buf)
	if err != nil {
		t.Fatalf("deserialize: %v", err)
	}
	if !got.isLeaf || got.nextLeaf != 7 || len(got.keys) != 3 {
		t.Fatalf("bad leaf: %+v", got)
	}
	for i := range n.keys {
		if !bytes.Equal(got.keys[i], n.keys[i]) || !bytes.Equal(got.values[i], n.values[i]) {
			t.Fatalf("entry %d mismatch", i)
		}
	}
}

func TestInternalRoundTrip(t *testing.T) {
	n := &node{
		isLeaf:   false,
		keys:     [][]byte{[]byte("m"), []byte("t")},
		children: []pager.PageID{1, 2, 3},
	}
	buf, err := n.serialize(256)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	got, err := deserialize(buf)
	if err != nil {
		t.Fatalf("deserialize: %v", err)
	}
	if got.isLeaf || len(got.keys) != 2 || len(got.children) != 3 {
		t.Fatalf("bad internal: %+v", got)
	}
	if got.children[0] != 1 || got.children[1] != 2 || got.children[2] != 3 {
		t.Fatalf("children mismatch: %v", got.children)
	}
}

func TestSizeBytesGrowsWithEntries(t *testing.T) {
	empty := &node{isLeaf: true}
	one := &node{isLeaf: true, keys: [][]byte{[]byte("k")}, values: [][]byte{[]byte("v")}}
	if one.sizeBytes() <= empty.sizeBytes() {
		t.Fatal("sizeBytes should grow with entries")
	}
}
