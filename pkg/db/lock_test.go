package db

import (
	"errors"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
)

func TestSecondOpenIsLocked(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	if d2, err := Open(memPath, &Options{fs: fs}); !errors.Is(err, ErrLocked) {
		if err == nil {
			d2.Close()
		}
		t.Fatalf("second Open = %v, want ErrLocked", err)
	}
	// The refused Open touched nothing: the first handle carries on.
	mustPut(t, d, "b", "2")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d = openTest(t, fs, memPath, Options{})
	defer d.Close()
	if got := dump(t, d); !sameMap(got, map[string]string{"a": "1", "b": "2"}) {
		t.Fatalf("after reopening: %v", got)
	}
}

// ErrFailed tells the caller to close the database and open it again, so a
// failed handle must give up the lock when it is closed.
func TestCloseAfterFailureReleasesLock(t *testing.T) {
	d, fs := memDB(t, 128)
	boom := errors.New("disk on fire")
	fs.FailWhen(func(op crashfs.Op) bool { return op.Kind == crashfs.OpSync && op.Name == memPath+".wal" }, boom)
	if err := d.Put([]byte("a"), []byte("1")); !errors.Is(err, ErrFailed) {
		t.Fatalf("Put with a failing WAL sync = %v, want ErrFailed", err)
	}
	d.Close()
	d = openTest(t, fs, memPath, Options{})
	d.Close()
}

// An Open that fails after taking the lock gives it back.
func TestFailedOpenReleasesLock(t *testing.T) {
	d, fs := memDB(t, 128)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err := Open(memPath, &Options{PageSize: 256, fs: fs}); err == nil {
		d.Close()
		t.Fatal("Open with a different page size succeeded")
	}
	d = openTest(t, fs, memPath, Options{})
	d.Close()
}
