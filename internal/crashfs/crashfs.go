// Package crashfs is an in-memory vfs.FS for tests. It models what survives a
// crash or a power loss: synced data always survives, writes made since the
// last sync may be lost, kept, partly kept or torn, and a newly created file
// survives only once its directory has been synced.
//
// A test runs code against an FS, makes one operation the crash point, and
// then calls Restart to get the file system the code would find on the next
// start.
package crashfs

import (
	"errors"
	"io"
	"math/rand"
	"path/filepath"
	"sort"

	"github.com/retgere5/emberdb/pkg/vfs"
)

// ErrCrashed is returned by the crashing operation and every operation after it.
var ErrCrashed = errors.New("crashfs: simulated crash")

// OpKind says what an operation does.
type OpKind int

// Operation kinds. Every kind except OpRead changes the file system and is
// counted by Ops.
const (
	OpRead OpKind = iota
	OpWrite
	OpTruncate
	OpSync
	OpSyncDir
)

// Op describes one file operation. Name is the file path, or the directory for
// OpSyncDir. Off is the offset of a read or write, or the new size of a truncate.
type Op struct {
	Kind OpKind
	Name string
	Off  int64
	Len  int
}

// Keep says what happens to writes that were not synced before a power loss.
type Keep int

// Ways unsynced writes can fare in a power loss.
const (
	LoseUnsynced   Keep = iota // all of them are lost
	KeepUnsynced               // all of them land, in order
	RandomUnsynced             // each one is lost, lands, or lands torn
)

// Model describes one power loss. With Tear, the write that was in progress at
// the crash lands partly: only a prefix of its bytes reaches the disk.
type Model struct {
	Unsynced Keep
	Tear     bool
	Seed     int64
}

// FS is the simulated file system. It is meant for a single goroutine.
type FS struct {
	files     map[string]*file
	ops       int
	log       []Op
	crashAt   int
	crashWhen func(Op) bool
	failWhen  func(Op) bool
	failErr   error
	crashed   bool
	inFlight  *inFlightWrite
}

type file struct {
	durable      []byte // contents as of the last sync
	entryDurable bool   // the directory entry survives a power loss
	current      []byte // what reads see now
	pending      []change
	locker       *handle // the handle that holds the lock, if any
}

// change is a write or truncate made since the last sync.
type change struct {
	truncate bool
	off      int64 // write offset, or the new size of a truncate
	data     []byte
}

type inFlightWrite struct {
	f    *file
	off  int64
	data []byte
}

// New returns an empty file system.
func New() *FS { return &FS{files: map[string]*file{}} }

// OpenFile opens name, creating it if it does not exist.
func (fs *FS) OpenFile(name string) (vfs.File, bool, error) {
	if fs.crashed {
		return nil, false, ErrCrashed
	}
	f, ok := fs.files[name]
	if !ok {
		f = &file{}
		fs.files[name] = f
	}
	return &handle{fs: fs, name: name, f: f}, !ok, nil
}

// SyncDir makes the directory entries of the files in dir durable.
func (fs *FS) SyncDir(dir string) error {
	if _, err := fs.begin(Op{Kind: OpSyncDir, Name: dir}); err != nil {
		return err
	}
	clean := filepath.Clean(dir)
	for name, f := range fs.files {
		if filepath.Dir(name) == clean {
			f.entryDurable = true
		}
	}
	return nil
}

// Ops returns how many mutating operations (write, truncate, sync, sync dir)
// have been attempted so far.
func (fs *FS) Ops() int { return fs.ops }

// Log returns the mutating operations that took effect, in order.
func (fs *FS) Log() []Op { return append([]Op(nil), fs.log...) }

// CrashAfter makes the n-th mutating operation from now the crash point.
func (fs *FS) CrashAfter(n int) { fs.crashAt = fs.ops + n }

// CrashWhen makes the first operation of any kind matching pred the crash point.
func (fs *FS) CrashWhen(pred func(Op) bool) { fs.crashWhen = pred }

// FailWhen makes the first operation matching pred return err without any
// effect. Later operations run normally.
func (fs *FS) FailWhen(pred func(Op) bool, err error) {
	fs.failWhen, fs.failErr = pred, err
}

// begin does the bookkeeping every operation shares. It reports whether this
// operation is the crash point.
func (fs *FS) begin(op Op) (crashNow bool, err error) {
	if fs.crashed {
		return false, ErrCrashed
	}
	mutating := op.Kind != OpRead
	if mutating {
		fs.ops++
	}
	if fs.failWhen != nil && fs.failWhen(op) {
		err := fs.failErr
		fs.failWhen, fs.failErr = nil, nil
		return false, err
	}
	if (mutating && fs.crashAt > 0 && fs.ops == fs.crashAt) || (fs.crashWhen != nil && fs.crashWhen(op)) {
		fs.crashed = true
		return true, ErrCrashed
	}
	if mutating {
		fs.log = append(fs.log, op)
	}
	return false, nil
}

// Restart returns the file system as it would look after a power loss right
// now under model m. It can be called any number of times; the same model and
// seed always give the same result.
func (fs *FS) Restart(m Model) *FS {
	rng := rand.New(rand.NewSource(m.Seed))
	out := New()
	names := make([]string, 0, len(fs.files))
	for name := range fs.files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		f := fs.files[name]
		survives := f.entryDurable
		if !survives {
			switch m.Unsynced {
			case KeepUnsynced:
				survives = true
			case RandomUnsynced:
				survives = rng.Intn(2) == 0
			}
		}
		b := append([]byte(nil), f.durable...)
		for _, c := range f.pending {
			switch m.Unsynced {
			case KeepUnsynced:
				b = c.apply(b, len(c.data))
			case RandomUnsynced:
				switch rng.Intn(3) {
				case 1:
					b = c.apply(b, len(c.data))
				case 2:
					b = c.apply(b, prefixLen(rng, len(c.data)))
				}
			}
		}
		if w := fs.inFlight; m.Tear && w != nil && w.f == f {
			b = writeAt(b, w.data[:prefixLen(rng, len(w.data))], w.off)
		}
		if survives {
			out.files[name] = &file{durable: b, entryDurable: true, current: append([]byte(nil), b...)}
		}
	}
	return out
}

// ReadFile returns the current contents of name. It is a test helper.
func (fs *FS) ReadFile(name string) ([]byte, bool) {
	f, ok := fs.files[name]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), f.current...), true
}

// WriteFile replaces name with a durable file holding data. It is a test helper.
func (fs *FS) WriteFile(name string, data []byte) {
	b := append([]byte(nil), data...)
	fs.files[name] = &file{durable: b, entryDurable: true, current: append([]byte(nil), b...)}
}

// Remove deletes name durably. It is a test helper.
func (fs *FS) Remove(name string) { delete(fs.files, name) }

// apply applies the change, keeping only the first n bytes of a write.
func (c change) apply(b []byte, n int) []byte {
	if c.truncate {
		return truncate(b, c.off)
	}
	return writeAt(b, c.data[:n], c.off)
}

// prefixLen picks how many bytes of an n-byte write land when it is torn.
func prefixLen(rng *rand.Rand, n int) int {
	if n == 0 {
		return 0
	}
	return rng.Intn(n)
}

func writeAt(b, p []byte, off int64) []byte {
	if len(p) == 0 {
		return b
	}
	if end := int(off) + len(p); end > len(b) {
		b = append(b, make([]byte, end-len(b))...)
	}
	copy(b[off:], p)
	return b
}

func truncate(b []byte, size int64) []byte {
	if int(size) <= len(b) {
		return b[:size]
	}
	return append(b, make([]byte, int(size)-len(b))...)
}

type handle struct {
	fs   *FS
	name string
	f    *file
}

func (h *handle) ReadAt(p []byte, off int64) (int, error) {
	if _, err := h.fs.begin(Op{Kind: OpRead, Name: h.name, Off: off, Len: len(p)}); err != nil {
		return 0, err
	}
	if off >= int64(len(h.f.current)) {
		return 0, io.EOF
	}
	n := copy(p, h.f.current[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (h *handle) WriteAt(p []byte, off int64) (int, error) {
	crashNow, err := h.fs.begin(Op{Kind: OpWrite, Name: h.name, Off: off, Len: len(p)})
	if crashNow {
		h.fs.inFlight = &inFlightWrite{f: h.f, off: off, data: append([]byte(nil), p...)}
	}
	if err != nil {
		return 0, err
	}
	h.f.current = writeAt(h.f.current, p, off)
	h.f.pending = append(h.f.pending, change{off: off, data: append([]byte(nil), p...)})
	return len(p), nil
}

func (h *handle) Truncate(size int64) error {
	if _, err := h.fs.begin(Op{Kind: OpTruncate, Name: h.name, Off: size}); err != nil {
		return err
	}
	h.f.current = truncate(h.f.current, size)
	h.f.pending = append(h.f.pending, change{truncate: true, off: size})
	return nil
}

func (h *handle) Sync() error {
	if _, err := h.fs.begin(Op{Kind: OpSync, Name: h.name}); err != nil {
		return err
	}
	h.f.durable = append([]byte(nil), h.f.current...)
	h.f.pending = nil
	return nil
}

func (h *handle) Size() (int64, error) {
	if h.fs.crashed {
		return 0, ErrCrashed
	}
	return int64(len(h.f.current)), nil
}

// Lock takes the file's lock for this handle. It is not an operation: it is
// never the crash point and Ops does not count it.
func (h *handle) Lock() error {
	if h.fs.crashed {
		return ErrCrashed
	}
	if h.f.locker != nil && h.f.locker != h {
		return vfs.ErrLocked
	}
	h.f.locker = h
	return nil
}

// Close releases the handle's lock, if it holds it.
func (h *handle) Close() error {
	if h.f.locker == h {
		h.f.locker = nil
	}
	return nil
}
