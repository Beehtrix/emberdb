package db

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
	"github.com/retgere5/emberdb/pkg/wal"
)

const walPath = memPath + ".wal"

var (
	lose     = crashfs.Model{Unsynced: crashfs.LoseUnsynced}
	keep     = crashfs.Model{Unsynced: crashfs.KeepUnsynced}
	keepTear = crashfs.Model{Unsynced: crashfs.KeepUnsynced, Tear: true, Seed: 1}
)

func isOp(kind crashfs.OpKind, name string) func(crashfs.Op) bool {
	return func(op crashfs.Op) bool { return op.Kind == kind && op.Name == name }
}

func walSize(t *testing.T, fs *crashfs.FS) int {
	t.Helper()
	b, ok := fs.ReadFile(walPath)
	if !ok {
		t.Fatal("the log file is missing")
	}
	return len(b)
}

// reopen opens the database on fs and checks its contents and structure.
func reopen(t *testing.T, fs *crashfs.FS, want map[string]string) *DB {
	t.Helper()
	d := openTest(t, fs, memPath, Options{})
	if got := dump(t, d); !sameMap(got, want) {
		t.Fatalf("after recovery: %v, want %v", got, want)
	}
	if err := d.Check(); err != nil {
		t.Fatalf("Check after recovery: %v", err)
	}
	assertNoLeaks(t, d)
	return d
}

func TestReplayAfterCrashBeforeApply(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	fs.CrashWhen(isOp(crashfs.OpWrite, memPath))
	if err := d.Put([]byte("b"), []byte("2")); err != nil {
		t.Fatalf("Put that crashed after the log sync = %v, want nil (it is durable)", err)
	}
	r := fs.Restart(lose)
	d2 := reopen(t, r, map[string]string{"a": "1", "b": "2"})
	defer d2.Close()
	if n := walSize(t, r); n != wal.HeaderSize {
		t.Fatalf("log is %d bytes after recovery, want just the %d-byte header", n, wal.HeaderSize)
	}
}

func TestOpenReportsAFailedCreation(t *testing.T) {
	fs := crashfs.New()
	boom := errors.New("write failed")
	fs.FailWhen(isOp(crashfs.OpWrite, memPath), boom)
	// A commit leaves its pages in the log; with a checkpoint after every
	// commit, creating the database writes the file during Open.
	o := Options{PageSize: 128, CheckpointSize: 1, fs: fs}
	if d, err := Open(memPath, &o); !errors.Is(err, boom) {
		t.Fatalf("Open whose first write to the database file failed = (%v, %v), want the write error", d, err)
	}
	// The new database is already durable in the log, so the next open finishes it.
	reopen(t, fs, map[string]string{}).Close()
}

func TestTornApplyIsRepaired(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	fs.CrashWhen(isOp(crashfs.OpWrite, memPath))
	d.Put([]byte("b"), []byte("2"))
	reopen(t, fs.Restart(keepTear), map[string]string{"a": "1", "b": "2"}).Close()
}

func TestTornWALTailDropsTransaction(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	fs.CrashWhen(isOp(crashfs.OpWrite, walPath))
	if err := d.Put([]byte("b"), []byte("2")); !errors.Is(err, crashfs.ErrCrashed) {
		t.Fatalf("Put that crashed while writing the log = %v, want ErrCrashed", err)
	}
	reopen(t, fs.Restart(keepTear), map[string]string{"a": "1"}).Close()
}

func TestApplyErrorAfterDurableCommit(t *testing.T) {
	fs := crashfs.New()
	// A checkpoint after every commit, so the Put writes the database file.
	d := openTest(t, fs, memPath, Options{PageSize: 128, CheckpointSize: 1})
	boom := errors.New("write failed")
	fs.FailWhen(isOp(crashfs.OpWrite, memPath), boom)
	if err := d.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatalf("Put whose checkpoint failed to write the database file after the log sync = %v, want nil", err)
	}
	if _, _, err := d.Get([]byte("a")); !errors.Is(err, ErrFailed) || !errors.Is(err, boom) {
		t.Fatalf("Get after the failed write = %v, want ErrFailed wrapping the cause", err)
	}
	d.Close()
	reopen(t, fs.Restart(keep), map[string]string{"a": "1"}).Close()
}

func TestWALSyncErrorThenReopen(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	fs.FailWhen(isOp(crashfs.OpSync, walPath), errors.New("sync failed"))
	if err := d.Put([]byte("b"), []byte("2")); !errors.Is(err, ErrFailed) {
		t.Fatalf("Put with a failing log sync = %v, want ErrFailed", err)
	}
	d.Close()
	for _, m := range []crashfs.Model{lose, keep} {
		d2 := openTest(t, fs.Restart(m), memPath, Options{})
		got := dump(t, d2)
		if got["a"] != "1" || (len(got) == 2 && got["b"] != "2") || len(got) > 2 {
			t.Fatalf("after reopen: %v, want a=1 and b either absent or 2", got)
		}
		if err := d2.Check(); err != nil {
			t.Fatalf("Check: %v", err)
		}
		d2.Close()
	}
}

func TestStaleWALWithDeletedDatabaseRefused(t *testing.T) {
	d, fs := memDB(t, 128)
	if err := d.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	mustPut(t, d, "a", "1")
	r := fs.Restart(keep) // crash without Close: the log still holds the Put
	r.Remove(memPath)
	o := Options{fs: r}
	if _, err := Open(memPath, &o); !errors.Is(err, ErrWALMismatch) {
		t.Fatalf("Open of an empty file with a stale log = %v, want ErrWALMismatch", err)
	}
}

func TestFreshWALRebuildsDeletedNewDatabase(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	r := fs.Restart(keep) // no checkpoint yet: the log holds the whole database
	r.Remove(memPath)
	reopen(t, r, map[string]string{"a": "1"}).Close()
}

func TestHeaderOnlyWALWithDeletedDatabaseStartsFresh(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	d.Close()
	fs.Remove(memPath)
	reopen(t, fs, map[string]string{}).Close()
}

func TestWALWithOtherPageSizeRefused(t *testing.T) {
	a, fsA := memDB(t, 128)
	if err := a.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	mustPut(t, a, "k", "v") // fits in the root leaf, so the log has no meta page frame
	walA, _ := fsA.Restart(keep).ReadFile(walPath)

	b, fsB := memDB(t, 256)
	b.Close()
	fsB.WriteFile(walPath, walA)
	o := Options{fs: fsB}
	if _, err := Open(memPath, &o); !errors.Is(err, ErrWALMismatch) {
		t.Fatalf("Open with a log of another page size = %v, want ErrWALMismatch", err)
	}
}

func TestCheckpointEmptiesWAL(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	if d.log.Size() <= wal.HeaderSize {
		t.Fatal("test setup: the Put did not reach the log")
	}
	if err := d.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if d.log.Size() != wal.HeaderSize || walSize(t, fs) != wal.HeaderSize {
		t.Fatalf("log is %d bytes after a checkpoint, want %d", walSize(t, fs), wal.HeaderSize)
	}
	// The checkpoint synced the database file, so the data survives a power loss.
	reopen(t, fs.Restart(lose), map[string]string{"a": "1"}).Close()
}

func TestAutoCheckpointKeepsWALBounded(t *testing.T) {
	fs := crashfs.New()
	d := openTest(t, fs, memPath, Options{PageSize: 64, CheckpointSize: 1024})
	defer d.Close()
	for i := 0; i < 200; i++ {
		mustPut(t, d, fmt.Sprintf("k%03d", i), "v")
		if d.log.Size() >= 1024 {
			t.Fatalf("log is %d bytes after commit %d, want under the 1024-byte checkpoint size", d.log.Size(), i)
		}
	}
	resets := 0
	for _, op := range fs.Log() {
		if op.Kind == crashfs.OpTruncate && op.Name == walPath {
			resets++
		}
	}
	if resets < 3 {
		t.Fatalf("the log was reset %d times in 200 commits; automatic checkpoints are not running", resets)
	}
}

func TestCrashDuringCheckpointIsSafe(t *testing.T) {
	for _, m := range []crashfs.Model{lose, keep} {
		d, fs := memDB(t, 128)
		mustPut(t, d, "a", "1")
		mustPut(t, d, "b", "2")
		fs.CrashWhen(isOp(crashfs.OpTruncate, walPath))
		if err := d.Checkpoint(); !errors.Is(err, crashfs.ErrCrashed) {
			t.Fatalf("Checkpoint = %v, want ErrCrashed", err)
		}
		reopen(t, fs.Restart(m), map[string]string{"a": "1", "b": "2"}).Close()
	}
}

func TestCrashDuringRecoveryIsSafe(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	mustPut(t, d, "b", "2")
	r := fs.Restart(keep) // crash now: the log still holds every commit
	r.CrashWhen(isOp(crashfs.OpWrite, memPath))
	o := Options{fs: r}
	if _, err := Open(memPath, &o); !errors.Is(err, crashfs.ErrCrashed) {
		t.Fatalf("Open that crashed during recovery = %v, want ErrCrashed", err)
	}
	reopen(t, r.Restart(keepTear), map[string]string{"a": "1", "b": "2"}).Close()
}

func TestCheckpointErrorFailsDatabase(t *testing.T) {
	d, fs := memDB(t, 128)
	defer d.Close()
	mustPut(t, d, "a", "1")
	boom := errors.New("sync failed")
	fs.FailWhen(isOp(crashfs.OpSync, memPath), boom)
	if err := d.Checkpoint(); !errors.Is(err, ErrFailed) || !errors.Is(err, boom) {
		t.Fatalf("Checkpoint with a failing sync = %v, want ErrFailed wrapping the cause", err)
	}
	if _, _, err := d.Get([]byte("a")); !errors.Is(err, ErrFailed) {
		t.Fatalf("Get after the failed checkpoint = %v, want ErrFailed", err)
	}
}

func TestOpenRejectsForeignFile(t *testing.T) {
	fs := crashfs.New()
	text := bytes.Repeat([]byte("this is not a database. "), 200)[:4096]
	fs.WriteFile(memPath, text)
	o := Options{fs: fs}
	if _, err := Open(memPath, &o); err == nil {
		t.Fatal("Open accepted a text file")
	}
	if got, _ := fs.ReadFile(memPath); !bytes.Equal(got, text) {
		t.Fatal("Open changed a file it refused")
	}
}

func TestTrailingPartialPageWithoutWALFails(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	d.Close()
	b, _ := fs.ReadFile(memPath)
	damaged := append(b, make([]byte, 10)...)
	fs.WriteFile(memPath, damaged)
	o := Options{fs: fs}
	if _, err := Open(memPath, &o); err == nil {
		t.Fatal("Open accepted a file with a partial page and nothing in the log to repair it")
	}
	if got, _ := fs.ReadFile(memPath); !bytes.Equal(got, damaged) {
		t.Fatal("Open changed a file it refused")
	}
}

func TestReopenCyclesKeepWALSmall(t *testing.T) {
	fs := crashfs.New()
	want := map[string]string{}
	for i := 0; i < 20; i++ {
		d := openTest(t, fs, memPath, Options{PageSize: 128})
		k := fmt.Sprintf("k%02d", i)
		mustPut(t, d, k, "v")
		want[k] = "v"
		if err := d.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
		if n := walSize(t, fs); n != wal.HeaderSize {
			t.Fatalf("log is %d bytes after clean close %d, want %d", n, i, wal.HeaderSize)
		}
	}
	reopen(t, fs, want).Close()
}
