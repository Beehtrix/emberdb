// Package db is emberdb's embedded key-value database: a B+tree in a single
// file, made crash-safe by a write-ahead log of full page images.
//
// Changes are grouped into transactions. A transaction's pages stay in memory
// until Commit, which appends them to the log and syncs it. They stay in the
// log, where reads find them, until a checkpoint copies them into the
// database file. A crash at any point therefore leaves either all of a
// transaction or none of it: on the next Open, committed transactions still
// in the log are written to the database file.
//
// A read transaction (BeginRead) sees the database as the last commit before
// it began left it, however many commits follow; the log keeps the older page
// images it needs until it ends.
//
// A DB is safe for concurrent use by many goroutines; a Tx is for one
// goroutine. Read transactions never wait. Write transactions take turns:
// Begin waits for the open one to end, up to Options.BusyTimeout, so a
// goroutine that holds a write transaction must not start another one. Open
// locks the database file, so only one DB, in one process, can have it open.
package db

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/retgere5/emberdb/pkg/btree"
	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/vfs"
	"github.com/retgere5/emberdb/pkg/wal"
)

// DefaultPageSize is the page size of a new database unless Options says otherwise.
const DefaultPageSize = pager.DefaultPageSize

// DefaultCheckpointSize is the log size, in bytes, that triggers a checkpoint.
const DefaultCheckpointSize = 4 << 20

// DefaultBusyTimeout is how long Begin waits for an open write transaction to
// end, unless Options says otherwise.
const DefaultBusyTimeout = 5 * time.Second

// Errors returned by the database.
var (
	ErrBusy        = errors.New("emberdb: database is busy: another write transaction is open")
	ErrConflict    = errors.New("emberdb: another transaction committed after this one began; roll back and try again")
	ErrTxDone      = errors.New("emberdb: transaction already committed or rolled back")
	ErrReadOnly    = errors.New("emberdb: read-only transaction")
	ErrTxAborted   = errors.New("emberdb: transaction aborted by an earlier error; roll it back")
	ErrFailed      = errors.New("emberdb: database failed after an I/O error; close and reopen it")
	ErrClosed      = errors.New("emberdb: database is closed")
	ErrWALMismatch = errors.New("emberdb: write-ahead log does not belong to this database file")
	ErrLocked      = errors.New("emberdb: database is locked: it is already open, in this process or another")
)

// Options configures Open. The zero value gives the defaults.
type Options struct {
	// PageSize is the page size of a new database (0 means DefaultPageSize).
	// An existing database keeps its own; a different non-zero value is an error.
	PageSize int
	// NoSync skips every fsync. It is faster, but a power loss can then lose
	// or corrupt committed data. Meant for tests and benchmarks.
	NoSync bool
	// CheckpointSize is the log size that triggers a checkpoint (0 means
	// DefaultCheckpointSize).
	CheckpointSize int64
	// BusyTimeout is how long Begin and Upgrade wait for an open write
	// transaction to end before they fail with ErrBusy (0 means
	// DefaultBusyTimeout; a negative value waits for as long as it takes).
	BusyTimeout time.Duration

	fs vfs.FS // file system for tests; nil means vfs.OS
}

// DB is an open database.
//
// Four locks share the work, always taken in this order when more than one
// is held: walWrite, idx, mu. The writer role is taken before all of them.
type DB struct {
	opts     Options
	pager    *pager.Pager
	log      *wal.Log
	pageSize int

	wlock   chan struct{} // holds a token while a write transaction is open
	closing chan struct{} // closed by Close, to wake goroutines waiting in Begin

	// walWrite lets one commit, checkpoint or Close write the files at a time.
	walWrite sync.Mutex

	// idx guards the version index, and the log frames it points to: a
	// reader holds it while it reads a frame, so the log cannot start over
	// under it.
	idx      sync.RWMutex
	versions versionIndex

	mu      sync.Mutex     // guards the fields below
	latest  snapshot       // what the last commit left
	readers map[uint64]int // open read transactions per snapshot
	failed  error          // set after an I/O error that leaves the files uncertain
	closed  bool
}

// Open opens the database at path, creating it if it does not exist. The log
// lives next to it at path + ".wal". Open locks the database file until Close:
// while one DB has it open, another Open of it, from this process or another,
// fails with ErrLocked.
func Open(path string, opts *Options) (*DB, error) {
	var o Options
	if opts != nil {
		o = *opts
	}
	if o.fs == nil {
		o.fs = vfs.OS
	}
	if o.PageSize != 0 && o.PageSize < 64 {
		return nil, fmt.Errorf("emberdb: page size %d too small", o.PageSize)
	}
	if o.CheckpointSize <= 0 {
		o.CheckpointSize = DefaultCheckpointSize
	}
	if o.BusyTimeout == 0 {
		o.BusyTimeout = DefaultBusyTimeout
	}
	dbf, createdDB, err := o.fs.OpenFile(path)
	if err != nil {
		return nil, err
	}
	// Lock before anything reads or writes the files. Two DBs on the same
	// files would overwrite each other's pages and lose commits without an
	// error.
	if err := dbf.Lock(); err != nil {
		dbf.Close()
		if errors.Is(err, vfs.ErrLocked) {
			return nil, ErrLocked
		}
		return nil, err
	}
	walf, createdWAL, err := o.fs.OpenFile(path + ".wal")
	if err != nil {
		dbf.Close()
		return nil, err
	}
	d, err := open(o, path, dbf, walf, createdDB || createdWAL)
	if err != nil {
		dbf.Close()
		walf.Close()
		return nil, err
	}
	return d, nil
}

func open(o Options, path string, dbf, walf vfs.File, created bool) (*DB, error) {
	if created {
		if err := o.fs.SyncDir(filepath.Dir(path)); err != nil {
			return nil, err
		}
	}
	log, err := wal.Open(walf, o.NoSync)
	if err != nil {
		return nil, err
	}
	pageSize, m, err := recoverFiles(dbf, log, o)
	if err != nil {
		return nil, err
	}
	p, err := pager.Open(dbf, pageSize)
	if err != nil {
		return nil, err
	}
	d := &DB{
		opts: o, pager: p, log: log, pageSize: pageSize,
		wlock:    make(chan struct{}, 1),
		closing:  make(chan struct{}),
		versions: versionIndex{},
		latest:   snapshot{root: m.root, freeHead: m.freeHead, pageCount: p.PageCount()},
		readers:  map[uint64]int{},
	}
	if p.PageCount() == 0 {
		if err := d.initialize(); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// choosePageSize takes the page size from the log when it holds transactions
// to replay (the meta page may be torn then), otherwise from the meta page,
// and only for an empty file from the options.
func choosePageSize(dbf vfs.File, size int64, log *wal.Log, replay bool, want int) (int, error) {
	pageSize := 0
	switch {
	case replay:
		pageSize = log.PageSize()
	case size > 0:
		b := make([]byte, metaSize)
		if _, err := dbf.ReadAt(b, 0); err != nil {
			return 0, fmt.Errorf("emberdb: cannot read the meta page: %w", err)
		}
		m, err := decodeMeta(b)
		if err != nil {
			return 0, err
		}
		pageSize = m.pageSize
	case want != 0:
		return want, nil
	default:
		return DefaultPageSize, nil
	}
	if want != 0 && want != pageSize {
		return 0, fmt.Errorf("emberdb: database uses page size %d, not %d", pageSize, want)
	}
	return pageSize, nil
}

// readMeta reads and checks the meta page of a non-empty database file.
func readMeta(dbf vfs.File, pageSize int, size int64) (meta, error) {
	if size%int64(pageSize) != 0 {
		return meta{}, fmt.Errorf("emberdb: file size %d is not a multiple of page size %d", size, pageSize)
	}
	b := make([]byte, metaSize)
	if _, err := dbf.ReadAt(b, 0); err != nil {
		return meta{}, fmt.Errorf("emberdb: cannot read the meta page: %w", err)
	}
	m, err := decodeMeta(b)
	if err != nil {
		return meta{}, err
	}
	if m.pageSize != pageSize {
		return meta{}, fmt.Errorf("emberdb: meta page says page size %d, expected %d", m.pageSize, pageSize)
	}
	pages := size / int64(pageSize)
	if m.root == 0 || int64(m.root) >= pages {
		return meta{}, fmt.Errorf("emberdb: root page %d is out of range", m.root)
	}
	if int64(m.freeHead) >= pages {
		return meta{}, fmt.Errorf("emberdb: free list head %d is out of range", m.freeHead)
	}
	return m, nil
}

// initialize creates an empty database: page 0 is the meta page and page 1 an
// empty leaf. It runs as an ordinary commit, so creation is crash-safe too.
func (d *DB) initialize() error {
	if err := d.acquireWriter(); err != nil {
		return err
	}
	tx := d.newWriteTx(d.latest)
	tx.pages.pageCount = 1 // page 0 is reserved for the meta page
	tree, err := btree.Create(tx.pages)
	if err != nil {
		tx.finish()
		return err
	}
	tx.tree = tree
	if err := tx.commit(); err != nil {
		return err
	}
	// A commit that reached the log but whose checkpoint failed still
	// succeeds and only marks the handle failed; Open must report that
	// instead of returning it.
	return d.usable()
}

// usable returns the error every call on a closed or failed database gets.
func (d *DB) usable() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.usableLocked()
}

func (d *DB) usableLocked() error {
	if d.closed {
		return ErrClosed
	}
	return d.failed
}

// fail puts the database into the failed state and returns the error callers see.
func (d *DB) fail(cause error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed == nil {
		d.failed = fmt.Errorf("%w: %w", ErrFailed, cause)
	}
	return d.failed
}

// MaxEntrySize returns how many bytes a key and its value may take together.
// Put rejects a larger entry with btree.ErrEntryTooLarge.
func (d *DB) MaxEntrySize() int { return btree.MaxEntrySize(d.pageSize) }

// Begin starts a write transaction. Only one can be open at a time: Begin
// waits for the open one to end, and fails with ErrBusy after
// Options.BusyTimeout.
func (d *DB) Begin() (*Tx, error) {
	if err := d.acquireWriter(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	err := d.usableLocked()
	snap := d.latest
	d.mu.Unlock()
	if err != nil {
		d.releaseWriter()
		return nil, err
	}
	return d.newWriteTx(snap), nil
}

// newWriteTx starts a write transaction from snap. The caller holds the
// writer role, so snap stays the latest commit until the transaction ends.
func (d *DB) newWriteTx(snap snapshot) *Tx {
	pages := &txPages{db: d, seq: snap.seq, dirty: map[pager.PageID]pager.Page{}, pageCount: snap.pageCount, freeHead: snap.freeHead}
	return &Tx{db: d, snap: snap, writable: true, pages: pages, tree: btree.New(pages, snap.root)}
}

// acquireWriter takes the writer role, waiting up to Options.BusyTimeout for
// the open write transaction to end.
func (d *DB) acquireWriter() error {
	if err := d.usable(); err != nil {
		return err
	}
	select {
	case d.wlock <- struct{}{}:
		return nil
	default:
	}
	var timeout <-chan time.Time
	if d.opts.BusyTimeout > 0 {
		t := time.NewTimer(d.opts.BusyTimeout)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case d.wlock <- struct{}{}:
		return nil
	case <-d.closing:
		return ErrClosed
	case <-timeout:
		return ErrBusy
	}
}

func (d *DB) releaseWriter() { <-d.wlock }

// BeginRead starts a read transaction. It sees the database as the last
// commit left it, and later commits do not change what it sees. It never
// waits for a write transaction.
func (d *DB) BeginRead() (*Tx, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usableLocked(); err != nil {
		return nil, err
	}
	snap := d.latest
	d.addReader(snap.seq)
	return &Tx{db: d, snap: snap, tree: btree.New(snapStore{d, snap.seq}, snap.root)}, nil
}

// View runs fn in a read transaction and ends the transaction afterwards.
func (d *DB) View(fn func(tx *Tx) error) error {
	tx, err := d.BeginRead()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// Update runs fn in a transaction and commits it if fn returns nil. If fn
// returns an error or panics, the transaction is rolled back. fn must not
// commit or roll back the transaction itself.
func (d *DB) Update(fn func(tx *Tx) error) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		tx.Rollback()
		return err
	}
	return nil
}

// Put sets key to value in a transaction of its own.
func (d *DB) Put(key, value []byte) error {
	return d.Update(func(tx *Tx) error { return tx.Put(key, value) })
}

// Delete removes key in a transaction of its own and reports whether it existed.
func (d *DB) Delete(key []byte) (bool, error) {
	var existed bool
	err := d.Update(func(tx *Tx) error {
		var err error
		existed, err = tx.Delete(key)
		return err
	})
	return existed, err
}

// Get returns the committed value of key. It works while a transaction is
// open and does not see that transaction's changes.
func (d *DB) Get(key []byte) ([]byte, bool, error) {
	var v []byte
	var found bool
	err := d.View(func(tx *Tx) error {
		var err error
		v, found, err = tx.Get(key)
		return err
	})
	return v, found, err
}

// Scan calls fn for every committed key in order until fn returns false. fn
// must not modify the database.
func (d *DB) Scan(fn func(key, value []byte) bool) error {
	return d.View(func(tx *Tx) error { return tx.Scan(fn) })
}

// Check verifies the committed database: the structure of the B+tree, and a
// free list without cycles whose pages are not in the tree.
func (d *DB) Check() error {
	return d.View(func(tx *Tx) error {
		if err := tx.tree.Check(); err != nil {
			return err
		}
		inTree := map[pager.PageID]bool{}
		if err := tx.tree.Pages(func(id pager.PageID) error {
			inTree[id] = true
			return nil
		}); err != nil {
			return err
		}
		return walkFree(snapStore{d, tx.snap.seq}, tx.snap.freeHead, tx.snap.pageCount, func(id pager.PageID) error {
			if inTree[id] {
				return fmt.Errorf("emberdb: page %d is both in the tree and on the free list", id)
			}
			return nil
		})
	})
}

// Checkpoint copies committed pages from the log into the database file and,
// unless a read transaction still needs older pages, empties the log. It runs
// on its own when the log grows past Options.CheckpointSize, and on Close. It
// does not wait for an open write transaction, only for a commit under way.
func (d *DB) Checkpoint() error {
	d.walWrite.Lock()
	defer d.walWrite.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.checkpoint(false); err != nil {
		return d.fail(err)
	}
	return nil
}

// Close checkpoints and closes the files, which releases the lock; after a
// failure it only closes them. Transactions still open can no longer read, a
// write transaction still open is not committed, and goroutines waiting in
// Begin get ErrClosed. Close waits for a commit under way to finish.
func (d *DB) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return ErrClosed
	}
	d.closed = true
	close(d.closing)
	d.mu.Unlock()

	d.walWrite.Lock()
	defer d.walWrite.Unlock()
	// Wait for page reads under way. The ones that start later see that the
	// database is closed, so the checkpoint below can ignore the snapshots
	// of open read transactions.
	d.idx.Lock()
	d.idx.Unlock()
	var err error
	if failed := d.failedNow(); failed == nil {
		err = d.checkpoint(true)
	}
	if cerr := d.log.Close(); err == nil {
		err = cerr
	}
	if cerr := d.pager.Close(); err == nil {
		err = cerr
	}
	return err
}
