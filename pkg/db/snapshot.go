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
// snapshot.
func (d *DB) addReader(seq uint64) { d.readers[seq]++ }

func (d *DB) removeReader(seq uint64) {
	if d.readers[seq] <= 1 {
		delete(d.readers, seq)
		return
	}
	d.readers[seq]--
}

// oldestReader returns the snapshot of the oldest open read transaction, or
// the latest commit when none is open.
func (d *DB) oldestReader() uint64 {
	oldest := d.latest.seq
	for seq := range d.readers {
		if seq < oldest {
			oldest = seq
		}
	}
	return oldest
}

// checkpoint copies page images from the log into the database file, up to
// the snapshot of the oldest read transaction. That is safe while readers
// run: a reader looks in the file only for a page that has no image in the
// log it may use, and every image copied here is one it may use. Once the
// copies reach the latest commit, the file holds the whole database and the
// log starts over.
func (d *DB) checkpoint() error {
	target := d.oldestReader()
	images := d.versions.newestUpTo(target)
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
	d.versions.dropUpTo(target)
	if target == d.latest.seq && d.log.Size() > wal.HeaderSize {
		return d.log.Reset(d.pageSize, false)
	}
	return nil
}
