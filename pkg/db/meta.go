package db

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/retgere5/emberdb/pkg/pager"
)

// Page 0 is the meta page:
//
//	0  magic          uint32
//	4  page size      uint32
//	8  root page id   uint32
//	12 free list head uint32 (0 = empty)
//	16 format version uint32
//
// Phase 1 files stop after the root and have zeros from offset 12, which reads
// as version 0 with an empty free list, so they open without conversion.
const (
	metaMagic     = 0xE3B0DB01
	formatVersion = 2
	metaSize      = 20
	freePageFlag  = 2 // byte 0 of a free page; B+tree nodes use 0 and 1
)

type meta struct {
	pageSize       int
	root, freeHead pager.PageID
	version        uint32
}

// encodeMeta builds a full meta page. It always writes the current version.
func encodeMeta(m meta) pager.Page {
	p := make(pager.Page, m.pageSize)
	binary.LittleEndian.PutUint32(p[0:], metaMagic)
	binary.LittleEndian.PutUint32(p[4:], uint32(m.pageSize))
	binary.LittleEndian.PutUint32(p[8:], uint32(m.root))
	binary.LittleEndian.PutUint32(p[12:], uint32(m.freeHead))
	binary.LittleEndian.PutUint32(p[16:], formatVersion)
	return p
}

// decodeMeta reads the meta fields from the start of page 0.
func decodeMeta(b []byte) (meta, error) {
	if len(b) < metaSize {
		return meta{}, errors.New("emberdb: file too short to hold a meta page")
	}
	if binary.LittleEndian.Uint32(b[0:]) != metaMagic {
		return meta{}, errors.New("emberdb: not an emberdb database file")
	}
	m := meta{
		pageSize: int(binary.LittleEndian.Uint32(b[4:])),
		root:     pager.PageID(binary.LittleEndian.Uint32(b[8:])),
		freeHead: pager.PageID(binary.LittleEndian.Uint32(b[12:])),
		version:  binary.LittleEndian.Uint32(b[16:]),
	}
	if m.pageSize < 64 {
		return meta{}, fmt.Errorf("emberdb: invalid page size %d in meta page", m.pageSize)
	}
	if m.version != 0 && m.version != formatVersion {
		return meta{}, fmt.Errorf("emberdb: unsupported file format version %d", m.version)
	}
	return m, nil
}
