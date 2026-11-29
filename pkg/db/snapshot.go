package db

import (
	"errors"

	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/wal"
)

// snapshot is the database as a commit left it: what a transaction that
// begins after that commit sees.
type snapshot struct {
	seq            uint64 // the commit, counted from Open
	root, freeHead pager.PageID
	pageCount      int
}

// readPage returns page id as commit seq left it: the newest image of the
// page in the log that commit seq or an earlier one wrote, or else the page
// in the database file.
func (d *DB) readPage(id pager.PageID, seq uint64) (pager.Page, error) {
	d.idx.RLock()
	defer d.idx.RUnlock()
	if err := d.usable(); err != nil {
		return nil, err
	}
	if off, ok := d.versions.lookup(id, seq); ok {
		return d.log.ReadPage(off)
	}
	return d.pager.ReadPage(id)
}

var errReadOnly = errors.New("emberdb: read-only access to committed pages")

// snapStore serves the pages of a snapshot to the tree of a read transaction.
type snapStore struct {
	d   *DB
	seq uint64
}

func (s snapStore) PageSize() int { return s.d.pageSize }

func (s snapStore) ReadPage(id pager.PageID) (pager.Page, error) { return s.d.readPage(id, s.seq) }

func (s snapStore) WritePage(pager.PageID, pager.Page) error { return errReadOnly }

func (s snapStore) AllocatePage() (pager.PageID, error) { return 0, errReadOnly }

func (s snapStore) FreePage(pager.PageID) error { return errReadOnly }

// addReader and removeReader count the read transactions open on each
// snapshot. The caller holds d.mu.
func (d *DB) addReader(seq uint64) { d.readers[seq]++ }

func (d *DB) removeReader(seq uint64) {
	if d.readers[seq] <= 1 {
		delete(d.readers, seq)
		return
	}
	d.readers[seq]--
}

// oldestReader returns the snapshot of the oldest open read transaction, or
// the latest commit when none is open. The caller holds d.mu.
func (d *DB) oldestReader() uint64 {
	oldest := d.latest.seq
	for seq := range d.readers {
		if seq < oldest {
			oldest = seq
		}
	}
	return oldest
}

// failedNow returns the error that put the database into the failed state,
// if any.
func (d *DB) failedNow() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.failed
}

// checkpoint copies page images from the log into the database file, up to
// the snapshot of the oldest read transaction, or up to the latest commit
// when all is set. That is safe while readers run: a reader looks in the
// file only for a page that has no image in the log it may use, and every
// image copied here is one it may use. Once the copies reach the latest
// commit, the file holds the whole database and the log starts over. The
// caller holds d.walWrite, so no commit runs meanwhile.
func (d *DB) checkpoint(all bool) error {
	d.mu.Lock()
	latest := d.latest.seq
	target := latest
	if !all {
		target = d.oldestReader()
	}
	d.mu.Unlock()

	d.idx.RLock()
	images := d.versions.newestUpTo(target)
	d.idx.RUnlock()
	// Pages are copied in ascending order, so pages new to the file are
	// appended in turn.
	for _, img := range images {
		p, err := d.log.ReadPage(img.off)
		if err != nil {
			return err
		}
		if err := d.pager.WritePage(img.id, p); err != nil {
			return err
		}
	}
	if len(images) > 0 && !d.opts.NoSync {
		if err := d.pager.Sync(); err != nil {
			return err
		}
	}
	// Dropping the copied images and starting the log over wait for readers
	// that are reading a frame right now.
	d.idx.Lock()
	defer d.idx.Unlock()
	d.versions.dropUpTo(target)
	if target == latest && d.log.Size() > wal.HeaderSize {
		return d.log.Reset(d.pageSize, false)
	}
	return nil
}
