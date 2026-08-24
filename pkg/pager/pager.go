// Package pager provides fixed-size page storage over a single file.
// It knows nothing about what the pages contain.
package pager

import (
	"fmt"
	"os"
)

// DefaultPageSize is the page size used unless overridden.
const DefaultPageSize = 4096

// PageID identifies a page by its zero-based index in the file.
type PageID uint32

// Page is a raw fixed-size block of bytes.
type Page []byte

// Pager reads and writes fixed-size pages on a file.
type Pager struct {
	file     *os.File
	pageSize int
	numPages int
}

// Open opens (or creates) a pager-backed file with the given page size.
// An existing file's length must be a multiple of pageSize.
func Open(path string, pageSize int) (*Pager, error) {
	if pageSize < 64 {
		return nil, fmt.Errorf("page size %d too small", pageSize)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	size := info.Size()
	if size%int64(pageSize) != 0 {
		f.Close()
		return nil, fmt.Errorf("file size %d is not a multiple of page size %d", size, pageSize)
	}
	return &Pager{file: f, pageSize: pageSize, numPages: int(size / int64(pageSize))}, nil
}

// PageSize returns the configured page size.
func (p *Pager) PageSize() int { return p.pageSize }

// PageCount returns how many pages currently exist.
func (p *Pager) PageCount() int { return p.numPages }

// ReadPage reads the page with the given id.
func (p *Pager) ReadPage(id PageID) (Page, error) {
	if int(id) >= p.numPages {
		return nil, fmt.Errorf("page %d out of range (have %d pages)", id, p.numPages)
	}
	buf := make(Page, p.pageSize)
	if _, err := p.file.ReadAt(buf, int64(id)*int64(p.pageSize)); err != nil {
		return nil, err
	}
	return buf, nil
}

// WritePage writes data to the page with the given id.
func (p *Pager) WritePage(id PageID, data Page) error {
	if len(data) != p.pageSize {
		return fmt.Errorf("page data length %d != page size %d", len(data), p.pageSize)
	}
	if int(id) >= p.numPages {
		return fmt.Errorf("page %d out of range (have %d pages)", id, p.numPages)
	}
	if _, err := p.file.WriteAt(data, int64(id)*int64(p.pageSize)); err != nil {
		return err
	}
	return nil
}

// AllocatePage grows the file by one zeroed page and returns its id.
func (p *Pager) AllocatePage() (PageID, error) {
	id := PageID(p.numPages)
	zero := make(Page, p.pageSize)
	if _, err := p.file.WriteAt(zero, int64(id)*int64(p.pageSize)); err != nil {
		return 0, err
	}
	p.numPages++
	return id, nil
}

// Sync flushes buffered writes to stable storage.
func (p *Pager) Sync() error { return p.file.Sync() }

// Close closes the underlying file.
func (p *Pager) Close() error { return p.file.Close() }
