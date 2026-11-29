package db

import (
	"errors"
	"fmt"
	"sort"

	"github.com/retgere5/emberdb/pkg/btree"
	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/wal"
)

// Tx is a transaction. A write transaction's changes are invisible outside it
// until Commit, and discarded by Rollback. A read transaction sees the
// database as the commit before it began left it, and changes nothing.
type Tx struct {
	db       *DB
	snap     snapshot // the commit this transaction started from
	writable bool
	pages    *txPages // a write transaction's pages; nil for a read transaction
	tree     *btree.Tree
	done     bool
	aborted  error // first error that may have left the tree half-changed
}

func (tx *Tx) usable() error {
	if tx.done {
		return ErrTxDone
	}
	if err := tx.db.usable(); err != nil {
		return err
	}
	if tx.aborted != nil {
		return fmt.Errorf("%w: %w", ErrTxAborted, tx.aborted)
	}
	return nil
}

// check aborts the transaction after any error except a rejected entry, which
// is caught before anything changes.
func (tx *Tx) check(err error) error {
	if err != nil && !errors.Is(err, btree.ErrEntryTooLarge) {
		tx.aborted = err
	}
	return err
}

// Writable reports whether the transaction can change the database.
func (tx *Tx) Writable() bool { return tx.writable }

// Put sets key to value.
func (tx *Tx) Put(key, value []byte) error {
	if err := tx.usable(); err != nil {
		return err
	}
	if !tx.writable {
		return ErrReadOnly
	}
	return tx.check(tx.tree.Insert(key, value))
}

// Get returns the value of key as this transaction sees it.
func (tx *Tx) Get(key []byte) ([]byte, bool, error) {
	if err := tx.usable(); err != nil {
		return nil, false, err
	}
	v, found, err := tx.tree.Search(key)
	return v, found, tx.check(err)
}

// Delete removes key and reports whether it existed.
func (tx *Tx) Delete(key []byte) (bool, error) {
	if err := tx.usable(); err != nil {
		return false, err
	}
	if !tx.writable {
		return false, ErrReadOnly
	}
	existed, err := tx.tree.Delete(key)
	return existed, tx.check(err)
}

// Scan calls fn for every key in order, as this transaction sees them, until
// fn returns false. fn must not modify the transaction.
func (tx *Tx) Scan(fn func(key, value []byte) bool) error {
	if err := tx.usable(); err != nil {
		return err
	}
	return tx.check(tx.tree.Scan(fn))
}

// ScanFrom is Scan starting at the first key that is at least start.
func (tx *Tx) ScanFrom(start []byte, fn func(key, value []byte) bool) error {
	if err := tx.usable(); err != nil {
		return err
	}
	return tx.check(tx.tree.ScanFrom(start, fn))
}

// Rollback discards the transaction. Nothing has reached the files yet, so
// there is nothing to undo.
func (tx *Tx) Rollback() error {
	if tx.done {
		return ErrTxDone
	}
	tx.finish()
	return nil
}

func (tx *Tx) finish() {
	tx.done = true
	d := tx.db
	if !tx.writable {
		d.mu.Lock()
		d.removeReader(tx.snap.seq)
		d.mu.Unlock()
		return
	}
	tx.pages.dirty = nil
	d.releaseWriter()
}

// Upgrade turns a read transaction into a write transaction. Like Begin, it
// waits for an open write transaction to end. If another transaction
// committed after this one began, what this one read may be out of date, so
// Upgrade fails with ErrConflict and the transaction stays a read
// transaction. Upgrading a write transaction does nothing.
func (tx *Tx) Upgrade() error {
	if err := tx.usable(); err != nil {
		return err
	}
	if tx.writable {
		return nil
	}
	d := tx.db
	if err := d.acquireWriter(); err != nil {
		return err
	}
	d.mu.Lock()
	err := d.usableLocked()
	if err == nil && d.latest.seq != tx.snap.seq {
		err = ErrConflict
	}
	if err == nil {
		d.removeReader(tx.snap.seq)
	}
	d.mu.Unlock()
	if err != nil {
		d.releaseWriter()
		return err
	}
	w := d.newWriteTx(tx.snap)
	tx.writable, tx.pages, tx.tree = true, w.pages, w.tree
	return nil
}

// Commit makes the transaction's changes durable and visible. When Commit
// returns nil the changes survive a crash. When it returns an error the
// outcome is unknown: reopen the database to find out. Committing a read
// transaction just ends it.
func (tx *Tx) Commit() error {
	if !tx.writable {
		return tx.Rollback()
	}
	if err := tx.usable(); err != nil {
		return err
	}
	return tx.commit()
}

func (tx *Tx) commit() error {
	d, s := tx.db, tx.pages
	defer tx.finish()

	root := tx.tree.Root()
	if root != tx.snap.root || s.freeHead != tx.snap.freeHead {
		s.dirty[0] = encodeMeta(meta{pageSize: d.pageSize, root: root, freeHead: s.freeHead})
	}
	if len(s.dirty) == 0 {
		return nil
	}
	ids := make([]pager.PageID, 0, len(s.dirty))
	for id := range s.dirty {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	frames := make([]wal.Frame, len(ids))
	for i, id := range ids {
		frames[i] = wal.Frame{PageID: id, Data: s.dirty[id]}
	}

	d.walWrite.Lock()
	defer d.walWrite.Unlock()
	if err := d.usable(); err != nil {
		return err // closed while the transaction was open
	}
	first, err := d.log.Append(frames)
	if err != nil {
		return d.fail(err)
	}
	// The transaction is durable from here on. Its pages stay in the log
	// until a checkpoint copies them into the database file; the version
	// index tells later transactions where they are. The index learns about
	// them before the new snapshot is published, so a transaction that
	// starts from that snapshot finds every page of it. Holding the writer
	// role, this transaction's snapshot is still the latest commit.
	seq := tx.snap.seq + 1
	d.idx.Lock()
	for i, fr := range frames {
		d.versions.add(seq, fr.PageID, first+int64(i*d.log.FrameSize()))
	}
	d.idx.Unlock()
	d.mu.Lock()
	d.latest = snapshot{seq: seq, root: root, freeHead: s.freeHead, pageCount: s.pageCount}
	closing := d.closed
	d.mu.Unlock()
	if !closing && d.log.Size() >= d.opts.CheckpointSize {
		// A failed checkpoint leaves the transaction safe in the log, and
		// the next Open copies it into the file, so Commit still succeeds
		// and only this handle becomes unusable.
		if err := d.checkpoint(false); err != nil {
			d.fail(err)
		}
	}
	return nil
}

// txPages is the page store a write transaction's tree runs on. Reads see
// the transaction's own writes first and its snapshot after that; writes
// stay in memory until Commit.
type txPages struct {
	db        *DB
	seq       uint64 // the snapshot the transaction started from
	dirty     map[pager.PageID]pager.Page
	pageCount int
	freeHead  pager.PageID
}

func (s *txPages) PageSize() int { return s.db.pageSize }

func (s *txPages) ReadPage(id pager.PageID) (pager.Page, error) {
	if p, ok := s.dirty[id]; ok {
		return p, nil
	}
	return s.db.readPage(id, s.seq)
}

func (s *txPages) WritePage(id pager.PageID, data pager.Page) error {
	if id == 0 || int(id) >= s.pageCount {
		return fmt.Errorf("emberdb: write to page %d outside the %d pages of the transaction", id, s.pageCount)
	}
	if len(data) != s.db.pageSize {
		return fmt.Errorf("emberdb: page data length %d != page size %d", len(data), s.db.pageSize)
	}
	s.dirty[id] = append(pager.Page(nil), data...)
	return nil
}

// AllocatePage takes a page off the free list, or adds one at the end.
func (s *txPages) AllocatePage() (pager.PageID, error) {
	var id pager.PageID
	if s.freeHead != 0 {
		got, next, err := popFree(s, s.freeHead)
		if err != nil {
			return 0, err
		}
		id, s.freeHead = got, next
	} else {
		id = pager.PageID(s.pageCount)
		s.pageCount++
	}
	s.dirty[id] = make(pager.Page, s.db.pageSize)
	return id, nil
}

// FreePage puts a page on the free list.
func (s *txPages) FreePage(id pager.PageID) error {
	if id == 0 || int(id) >= s.pageCount {
		return fmt.Errorf("emberdb: cannot free page %d", id)
	}
	head, err := pushFree(s, s.freeHead, id)
	if err != nil {
		return err
	}
	s.freeHead = head
	return nil
}
