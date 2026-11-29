package db

import (
	"errors"
	"fmt"
	"sort"

	"github.com/retgere5/emberdb/pkg/btree"
	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/wal"
)

// Tx is a transaction. Its changes are invisible outside it until Commit, and
// discarded by Rollback.
type Tx struct {
	db      *DB
	pages   *txPages
	tree    *btree.Tree
	done    bool
	aborted error // first error that may have left the tree half-changed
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

// Put sets key to value.
func (tx *Tx) Put(key, value []byte) error {
	if err := tx.usable(); err != nil {
		return err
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
	tx.pages.dirty = nil
	if tx.db.tx == tx {
		tx.db.tx = nil
	}
}

// Commit makes the transaction's changes durable and visible. When Commit
// returns nil the changes survive a crash. When it returns an error the
// outcome is unknown: reopen the database to find out.
func (tx *Tx) Commit() error {
	if err := tx.usable(); err != nil {
		return err
	}
	return tx.commit()
}

func (tx *Tx) commit() error {
	d, s := tx.db, tx.pages
	defer tx.finish()

	root := tx.tree.Root()
	if root != d.root || s.freeHead != d.freeHead {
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

	if _, err := d.log.Append(frames); err != nil {
		return d.fail(err)
	}
	// The transaction is durable from here on. If writing it to the database
	// file fails, it stays in the log and the next Open writes it again, so
	// Commit still succeeds and only this handle becomes unusable.
	// Pages are written in ascending order, so new pages are appended in turn.
	for _, fr := range frames {
		if err := d.pager.WritePage(fr.PageID, fr.Data); err != nil {
			d.fail(err)
			return nil
		}
	}
	d.root, d.freeHead = root, s.freeHead
	if d.log.Size() >= d.opts.CheckpointSize {
		if err := d.checkpoint(); err != nil {
			d.fail(err)
		}
	}
	return nil
}

// txPages is the page store a transaction's tree runs on. Reads see the
// transaction's own writes first and the committed database after that;
// writes stay in memory until Commit.
type txPages struct {
	db        *DB
	dirty     map[pager.PageID]pager.Page
	pageCount int
	freeHead  pager.PageID
}

func (s *txPages) PageSize() int { return s.db.pageSize }

func (s *txPages) ReadPage(id pager.PageID) (pager.Page, error) {
	if p, ok := s.dirty[id]; ok {
		return p, nil
	}
	return s.db.pager.ReadPage(id)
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
