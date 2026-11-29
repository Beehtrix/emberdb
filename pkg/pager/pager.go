// Package pager provides fixed-size page storage over a single file.
// It knows nothing about what the pages contain.
package pager

import (
	"fmt"
	"sync/atomic"

	"github.com/retgere5/emberdb/pkg/vfs"
)

// DefaultPageSize is the page size used unless overridden.
const DefaultPageSize = 4096

// PageID identifies a page by its zero-based index in the file.
type PageID uint32

// Page is a raw fixed-size block of bytes.
type Page []byte

// Pager reads and writes fixed-size pages on a file. Several goroutines may
// read pages while one goroutine writes them.
type Pager struct {
	file     vfs.File
	pageSize int
	numPages atomic.Int64
}

// Open serves pages of pageSize bytes from f, whose length must be a multiple
// of pageSize. On success the pager owns f and Close closes it; on error f is
// left open for the caller.
func Open(f vfs.File, pageSize int) (*Pager, error) {
	if pageSize < 64 {
		return nil, fmt.Errorf("page size %d too small", pageSize)
	}
	size, err := f.Size()
	if err != nil {
		return nil, err
	}
	if size%int64(pageSize) != 0 {
		return nil, fmt.Errorf("file size %d is not a multiple of page size %d", size, pageSize)
	}
	p := &Pager{file: f, pageSize: pageSize}
	p.numPages.Store(size / int64(pageSize))
	return p, nil
}

// PageSize returns the configured page size.
func (p *Pager) PageSize() int { return p.pageSize }

// PageCount returns how many pages currently exist.
func (p *Pager) PageCount() int { return int(p.numPages.Load()) }

// ReadPage reads the page with the given id.
func (p *Pager) ReadPage(id PageID) (Page, error) {
	if n := p.numPages.Load(); int64(id) >= n {
		return nil, fmt.Errorf("page %d out of range (have %d pages)", id, n)
	}
	buf := make(Page, p.pageSize)
	if _, err := p.file.ReadAt(buf, int64(id)*int64(p.pageSize)); err != nil {
		return nil, err
	}
	return buf, nil
}

// WritePage writes data to the page with the given id. Writing the page just
// past the last one appends it, growing the file by one page.
func (p *Pager) WritePage(id PageID, data Page) error {
	if len(data) != p.pageSize {
		return fmt.Errorf("page data length %d != page size %d", len(data), p.pageSize)
	}
	n := p.numPages.Load()
	if int64(id) > n {
		return fmt.Errorf("page %d out of range (have %d pages)", id, n)
	}
	if _, err := p.file.WriteAt(data, int64(id)*int64(p.pageSize)); err != nil {
		return err
	}
	if int64(id) == n {
		p.numPages.Store(n + 1)
	}
	return nil
}

// Sync flushes buffered writes to stable storage.
func (p *Pager) Sync() error { return p.file.Sync() }

// Close closes the underlying file.
func (p *Pager) Close() error { return p.file.Close() }
