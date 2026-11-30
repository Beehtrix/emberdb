package crashfs

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/retgere5/emberdb/pkg/vfs"
)

func open(t *testing.T, fs *FS, name string) vfs.File {
	t.Helper()
	f, _, err := fs.OpenFile(name)
	if err != nil {
		t.Fatalf("OpenFile %s: %v", name, err)
	}
	return f
}

func write(t *testing.T, f vfs.File, s string, off int64) {
	t.Helper()
	if _, err := f.WriteAt([]byte(s), off); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
}

func content(t *testing.T, fs *FS, name string) string {
	t.Helper()
	b, ok := fs.ReadFile(name)
	if !ok {
		t.Fatalf("file %s does not exist", name)
	}
	return string(b)
}

var lose = Model{Unsynced: LoseUnsynced}
var keep = Model{Unsynced: KeepUnsynced}

func TestSyncedDataSurvives(t *testing.T) {
	fs := New()
	f, created, err := fs.OpenFile("d/f")
	if err != nil || !created {
		t.Fatalf("OpenFile = created %v, err %v; want a new file", created, err)
	}
	write(t, f, "abc", 0)
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.SyncDir("d"); err != nil {
		t.Fatal(err)
	}
	if got := content(t, fs.Restart(lose), "d/f"); got != "abc" {
		t.Fatalf("after restart = %q, want abc", got)
	}
}

func TestUnsyncedWriteLostOrKept(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	write(t, f, "abc", 0)
	f.Sync()
	fs.SyncDir(".")
	write(t, f, "xyz", 3)

	if got := content(t, fs.Restart(lose), "f"); got != "abc" {
		t.Fatalf("lose unsynced = %q, want abc", got)
	}
	if got := content(t, fs.Restart(keep), "f"); got != "abcxyz" {
		t.Fatalf("keep unsynced = %q, want abcxyz", got)
	}
}

func TestNewFileNeedsSyncDir(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	write(t, f, "abc", 0)
	f.Sync()

	r := fs.Restart(lose)
	if _, ok := r.ReadFile("f"); ok {
		t.Fatal("a file whose directory was never synced survived a power loss")
	}
	if _, created, _ := r.OpenFile("f"); !created {
		t.Fatal("OpenFile after restart should create the lost file again")
	}

	fs.SyncDir(".")
	if got := content(t, fs.Restart(lose), "f"); got != "abc" {
		t.Fatalf("after SyncDir = %q, want abc", got)
	}
}

func TestCrashAfterStopsEverything(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	fs.CrashAfter(2)
	write(t, f, "a", 0)
	if _, err := f.WriteAt([]byte("b"), 1); !errors.Is(err, ErrCrashed) {
		t.Fatalf("second write error = %v, want ErrCrashed", err)
	}
	if _, err := f.ReadAt(make([]byte, 1), 0); !errors.Is(err, ErrCrashed) {
		t.Fatalf("read after crash error = %v, want ErrCrashed", err)
	}
	if err := f.Sync(); !errors.Is(err, ErrCrashed) {
		t.Fatalf("sync after crash error = %v, want ErrCrashed", err)
	}
	if _, _, err := fs.OpenFile("g"); !errors.Is(err, ErrCrashed) {
		t.Fatalf("open after crash error = %v, want ErrCrashed", err)
	}
	if got := content(t, fs.Restart(keep), "f"); got != "a" {
		t.Fatalf("after restart = %q, want a (the crashing write must not land)", got)
	}
}

func TestCrashWhenTearsWrite(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 10)
	partial := false
	for seed := int64(1); seed <= 20; seed++ {
		fs := New()
		f := open(t, fs, "f")
		fs.CrashWhen(func(op Op) bool { return op.Kind == OpWrite && op.Name == "f" })
		if _, err := f.WriteAt(data, 0); !errors.Is(err, ErrCrashed) {
			t.Fatalf("write error = %v, want ErrCrashed", err)
		}
		got := content(t, fs.Restart(Model{Unsynced: KeepUnsynced, Tear: true, Seed: seed}), "f")
		if len(got) >= len(data) || got != string(data[:len(got)]) {
			t.Fatalf("seed %d: torn write left %d bytes that are not a strict prefix", seed, len(got))
		}
		if len(got) > 0 {
			partial = true
		}
	}
	if !partial {
		t.Fatal("no seed produced a partially landed write")
	}
}

func TestFailWhenIsOneShot(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	fs.SyncDir(".")
	boom := errors.New("boom")
	fs.FailWhen(func(op Op) bool { return op.Kind == OpSync && op.Name == "f" }, boom)
	write(t, f, "abc", 0)
	if err := f.Sync(); err != boom {
		t.Fatalf("first sync error = %v, want boom", err)
	}
	if got := content(t, fs.Restart(lose), "f"); got != "" {
		t.Fatalf("failed sync made %q durable", got)
	}
	if err := f.Sync(); err != nil {
		t.Fatalf("second sync error = %v, want nil", err)
	}
	if got := content(t, fs.Restart(lose), "f"); got != "abc" {
		t.Fatalf("after a good sync = %q, want abc", got)
	}
}

func TestTruncatePendingUntilSync(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	write(t, f, "0123456789", 0)
	f.Sync()
	fs.SyncDir(".")
	if err := f.Truncate(3); err != nil {
		t.Fatal(err)
	}
	if got := content(t, fs.Restart(lose), "f"); got != "0123456789" {
		t.Fatalf("lose unsynced = %q, want the untruncated file", got)
	}
	if got := content(t, fs.Restart(keep), "f"); got != "012" {
		t.Fatalf("keep unsynced = %q, want 012", got)
	}
}

func TestRestartIsDeterministic(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	g := open(t, fs, "g")
	for i := 0; i < 20; i++ {
		write(t, f, "abcdefgh", int64(i*8))
		write(t, g, "ijklmnop", int64(i*4))
	}
	fs.CrashWhen(func(op Op) bool { return op.Kind == OpWrite })
	f.WriteAt([]byte("zzzzzzzzzzzzzzzz"), 3)
	m := Model{Unsynced: RandomUnsynced, Tear: true, Seed: 5}
	a, b := fs.Restart(m), fs.Restart(m)
	for _, name := range []string{"f", "g"} {
		x, okx := a.ReadFile(name)
		y, oky := b.ReadFile(name)
		if okx != oky || !bytes.Equal(x, y) {
			t.Fatalf("file %s differs between two restarts with the same seed", name)
		}
	}
}

func TestReadsAndOpCounting(t *testing.T) {
	fs := New()
	f := open(t, fs, "d/f")
	write(t, f, "abc", 0)
	f.Truncate(2)
	f.Sync()
	fs.SyncDir("d")
	buf := make([]byte, 4)
	n, err := f.ReadAt(buf, 0)
	if n != 2 || err != io.EOF || string(buf[:n]) != "ab" {
		t.Fatalf("ReadAt past end = (%d, %v, %q), want (2, EOF, ab)", n, err, buf[:n])
	}
	if size, _ := f.Size(); size != 2 {
		t.Fatalf("Size = %d, want 2", size)
	}
	if fs.Ops() != 4 {
		t.Fatalf("Ops = %d, want 4 (reads and sizes do not count)", fs.Ops())
	}
	want := []Op{
		{Kind: OpWrite, Name: "d/f", Off: 0, Len: 3},
		{Kind: OpTruncate, Name: "d/f", Off: 2},
		{Kind: OpSync, Name: "d/f"},
		{Kind: OpSyncDir, Name: "d"},
	}
	got := fs.Log()
	if len(got) != len(want) {
		t.Fatalf("Log has %d ops, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Log[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLockHeldUntilClose(t *testing.T) {
	fs := New()
	a, b, other := open(t, fs, "f"), open(t, fs, "f"), open(t, fs, "g")
	ops := fs.Ops()
	if err := a.Lock(); err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	if err := b.Lock(); !errors.Is(err, vfs.ErrLocked) {
		t.Fatalf("Lock through a second handle = %v, want vfs.ErrLocked", err)
	}
	if err := other.Lock(); err != nil {
		t.Fatalf("Lock on another file: %v", err)
	}
	if n := fs.Ops() - ops; n != 0 {
		t.Fatalf("locking counted %d operations, want none", n)
	}
	a.Close()
	if err := b.Lock(); err != nil {
		t.Fatalf("Lock after the holder closed: %v", err)
	}
}

func TestRestartDropsLocks(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	write(t, f, "x", 0)
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.SyncDir("."); err != nil {
		t.Fatal(err)
	}
	if err := f.Lock(); err != nil {
		t.Fatal(err)
	}
	r := fs.Restart(lose)
	if got := content(t, r, "f"); got != "x" {
		t.Fatalf("file after restart = %q, want %q", got, "x")
	}
	if err := open(t, r, "f").Lock(); err != nil {
		t.Fatalf("Lock after a restart: %v", err)
	}
}

func TestLockAfterCrash(t *testing.T) {
	fs := New()
	f := open(t, fs, "f")
	fs.CrashAfter(1)
	if _, err := f.WriteAt([]byte("x"), 0); !errors.Is(err, ErrCrashed) {
		t.Fatalf("write at the crash point = %v, want ErrCrashed", err)
	}
	if err := f.Lock(); !errors.Is(err, ErrCrashed) {
		t.Fatalf("Lock after the crash = %v, want ErrCrashed", err)
	}
}
