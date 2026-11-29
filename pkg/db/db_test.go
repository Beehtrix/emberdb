package db

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
	"github.com/retgere5/emberdb/pkg/btree"
	"github.com/retgere5/emberdb/pkg/vfs"
)

func TestOpenCreatesEmptyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.db")
	d := openTest(t, vfs.OS, path, Options{})
	if _, found, err := d.Get([]byte("a")); err != nil || found {
		t.Fatalf("Get on a new database = (found %v, err %v)", found, err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, p := range []string{path, path + ".wal"} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s is missing: %v", p, err)
		}
	}
	d = openTest(t, vfs.OS, path, Options{})
	defer d.Close()
	if got := dump(t, d); len(got) != 0 {
		t.Fatalf("reopened empty database holds %v", got)
	}
	if err := d.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestOpenSyncsDirectoryForNewFiles(t *testing.T) {
	d, fs := memDB(t, 128)
	defer d.Close()
	firstDir, firstSync := -1, -1
	for i, op := range fs.Log() {
		if op.Kind == crashfs.OpSyncDir && firstDir < 0 {
			firstDir = i
		}
		if op.Kind == crashfs.OpSync && firstSync < 0 {
			firstSync = i
		}
	}
	if firstDir < 0 || firstSync < 0 || firstDir > firstSync {
		t.Fatalf("directory synced at op %d, first file sync at op %d: the directory must come first", firstDir, firstSync)
	}
}

func TestPutGetDeleteSurviveReopen(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	mustPut(t, d, "b", "2")
	if existed, err := d.Delete([]byte("b")); err != nil || !existed {
		t.Fatalf("Delete b = (%v, %v)", existed, err)
	}
	want := map[string]string{"a": "1"}
	if got := dump(t, d); !sameMap(got, want) {
		t.Fatalf("before reopen: %v, want %v", got, want)
	}
	d.Close()
	d = openTest(t, fs, memPath, Options{})
	defer d.Close()
	if got := dump(t, d); !sameMap(got, want) {
		t.Fatalf("after reopen: %v, want %v", got, want)
	}
}

func TestTxSeesOwnWritesAndDBSeesCommitted(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	tx.Put([]byte("x"), []byte("1"))
	tx.Put([]byte("y"), []byte("2"))
	if v, found, err := tx.Get([]byte("x")); err != nil || !found || string(v) != "1" {
		t.Fatalf("tx.Get x = (%q, %v, %v)", v, found, err)
	}
	var keys []string
	tx.Scan(func(k, v []byte) bool { keys = append(keys, string(k)); return true })
	if fmt.Sprint(keys) != "[x y]" {
		t.Fatalf("tx.Scan = %v, want [x y]", keys)
	}
	if _, found, _ := d.Get([]byte("x")); found {
		t.Fatal("an uncommitted write is visible outside its transaction")
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if v, found, err := d.Get([]byte("x")); err != nil || !found || string(v) != "1" {
		t.Fatalf("d.Get x after commit = (%q, %v, %v)", v, found, err)
	}
}

func TestRollbackLeavesNoTrace(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	mustPut(t, d, "keep", "1")
	walBefore, pagesBefore := d.log.Size(), d.latest.pageCount
	tx, _ := d.Begin()
	for i := 0; i < 50; i++ {
		tx.Put([]byte(fmt.Sprintf("k%02d", i)), []byte("v"))
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if d.log.Size() != walBefore || d.latest.pageCount != pagesBefore {
		t.Fatalf("rollback changed the files: WAL %d -> %d bytes, pages %d -> %d",
			walBefore, d.log.Size(), pagesBefore, d.latest.pageCount)
	}
	if got, want := dump(t, d), map[string]string{"keep": "1"}; !sameMap(got, want) {
		t.Fatalf("after rollback: %v, want %v", got, want)
	}
}

func TestCloseRollsBackOpenTx(t *testing.T) {
	d, fs := memDB(t, 128)
	tx, _ := d.Begin()
	tx.Put([]byte("x"), []byte("1"))
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := tx.Put([]byte("y"), []byte("2")); !errors.Is(err, ErrTxDone) {
		t.Fatalf("tx.Put after Close = %v, want ErrTxDone", err)
	}
	d = openTest(t, fs, memPath, Options{})
	defer d.Close()
	if _, found, _ := d.Get([]byte("x")); found {
		t.Fatal("a transaction left open at Close was committed")
	}
}

func TestOneTransactionAtATime(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	mustPut(t, d, "a", "1")
	tx, _ := d.Begin()
	defer tx.Rollback()
	if _, err := d.Begin(); !errors.Is(err, ErrTxOpen) {
		t.Fatalf("second Begin = %v, want ErrTxOpen", err)
	}
	if err := d.Put([]byte("b"), []byte("2")); !errors.Is(err, ErrTxOpen) {
		t.Fatalf("d.Put during a transaction = %v, want ErrTxOpen", err)
	}
	if _, err := d.Delete([]byte("a")); !errors.Is(err, ErrTxOpen) {
		t.Fatalf("d.Delete during a transaction = %v, want ErrTxOpen", err)
	}
	if v, found, err := d.Get([]byte("a")); err != nil || !found || string(v) != "1" {
		t.Fatalf("d.Get during a transaction = (%q, %v, %v)", v, found, err)
	}
}

func TestTxDoneAfterCommitOrRollback(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	tx, _ := d.Begin()
	tx.Put([]byte("a"), []byte("1"))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Put([]byte("b"), []byte("2")); !errors.Is(err, ErrTxDone) {
		t.Fatalf("Put after Commit = %v, want ErrTxDone", err)
	}
	if _, _, err := tx.Get([]byte("a")); !errors.Is(err, ErrTxDone) {
		t.Fatalf("Get after Commit = %v, want ErrTxDone", err)
	}
	if err := tx.Commit(); !errors.Is(err, ErrTxDone) {
		t.Fatalf("second Commit = %v, want ErrTxDone", err)
	}
	if err := tx.Rollback(); !errors.Is(err, ErrTxDone) {
		t.Fatalf("Rollback after Commit = %v, want ErrTxDone", err)
	}
	tx2, _ := d.Begin()
	tx2.Rollback()
	if err := tx2.Commit(); !errors.Is(err, ErrTxDone) {
		t.Fatalf("Commit after Rollback = %v, want ErrTxDone", err)
	}
}

func TestEdgeEntries(t *testing.T) {
	d, fs := memDB(t, 128)
	// The tree limits an entry (2-byte lengths plus key and value) to a third
	// of the page after the 7-byte node header: (128-7)/3 = 40 bytes.
	const maxEntry = 40
	key := []byte("0123456789")
	exact := bytes.Repeat([]byte("v"), maxEntry-4-len(key))
	tx, _ := d.Begin()
	for _, kv := range [][2][]byte{{[]byte(""), []byte("empty key")}, {[]byte("emptyval"), []byte("")}, {key, exact}} {
		if err := tx.Put(kv[0], kv[1]); err != nil {
			t.Fatalf("Put %q: %v", kv[0], err)
		}
	}
	if err := tx.Put(key, append(exact, 'x')); !errors.Is(err, btree.ErrEntryTooLarge) {
		t.Fatalf("Put one byte over the limit = %v, want ErrEntryTooLarge", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit after a rejected entry: %v", err)
	}
	d.Close()
	d = openTest(t, fs, memPath, Options{})
	defer d.Close()
	want := map[string]string{"": "empty key", "emptyval": "", string(key): string(exact)}
	if got := dump(t, d); !sameMap(got, want) {
		t.Fatalf("after reopen: %v, want %v", got, want)
	}
}

func TestUpdateCommitsRollsBackAndRepanics(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	if err := d.Update(func(tx *Tx) error { return tx.Put([]byte("a"), []byte("1")) }); err != nil {
		t.Fatalf("Update: %v", err)
	}
	boom := errors.New("boom")
	err := d.Update(func(tx *Tx) error {
		tx.Put([]byte("b"), []byte("2"))
		return boom
	})
	if err != boom {
		t.Fatalf("Update returned %v, want boom", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Update swallowed a panic")
			}
		}()
		d.Update(func(tx *Tx) error {
			tx.Put([]byte("c"), []byte("3"))
			panic("bad")
		})
	}()
	if got, want := dump(t, d), map[string]string{"a": "1"}; !sameMap(got, want) {
		t.Fatalf("after Update calls: %v, want %v", got, want)
	}
	// The panicking transaction was rolled back, so a new one can start.
	mustPut(t, d, "d", "4")
}

func TestEmptyCommitDoesNoIO(t *testing.T) {
	d, fs := memDB(t, 128)
	defer d.Close()
	before := fs.Ops()
	tx, _ := d.Begin()
	tx.Get([]byte("x"))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Delete([]byte("missing")); err != nil {
		t.Fatal(err)
	}
	if fs.Ops() != before {
		t.Fatalf("commits with nothing to write did %d file operations", fs.Ops()-before)
	}
}

func TestFreedPagesAreReused(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	fill := func(del bool) {
		t.Helper()
		err := d.Update(func(tx *Tx) error {
			for i := 0; i < 300; i++ {
				k := []byte(fmt.Sprintf("key%03d", i))
				var err error
				if del {
					_, err = tx.Delete(k)
				} else {
					err = tx.Put(k, []byte("value"))
				}
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	fill(false)
	fill(true)
	pages := d.latest.pageCount
	fill(false)
	if d.latest.pageCount != pages {
		t.Fatalf("refilling grew the database from %d to %d pages: freed pages were not reused", pages, d.latest.pageCount)
	}
	if err := d.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
	assertNoLeaks(t, d)
}

func TestOpenPhase1File(t *testing.T) {
	const ps = 128
	b := make([]byte, 2*ps)
	binary.LittleEndian.PutUint32(b[0:], metaMagic)
	binary.LittleEndian.PutUint32(b[4:], ps)
	binary.LittleEndian.PutUint32(b[8:], 1) // root is page 1; the rest of the meta page is zero
	leaf := b[ps:]
	leaf[0] = 1                                // leaf node
	binary.LittleEndian.PutUint16(leaf[1:], 1) // one entry; next-leaf link stays 0
	binary.LittleEndian.PutUint16(leaf[7:], 1)
	leaf[9] = 'k'
	binary.LittleEndian.PutUint16(leaf[10:], 1)
	leaf[12] = 'v'

	fs := crashfs.New()
	fs.WriteFile(memPath, b)
	d := openTest(t, fs, memPath, Options{})
	if v, found, err := d.Get([]byte("k")); err != nil || !found || string(v) != "v" {
		t.Fatalf("Get k from a phase 1 file = (%q, %v, %v)", v, found, err)
	}
	mustPut(t, d, "z", "26")
	d.Close()
	d = openTest(t, fs, memPath, Options{})
	defer d.Close()
	if got, want := dump(t, d), map[string]string{"k": "v", "z": "26"}; !sameMap(got, want) {
		t.Fatalf("after reopen: %v, want %v", got, want)
	}
	if err := d.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestPageSizeComesFromFile(t *testing.T) {
	d, fs := memDB(t, 128)
	mustPut(t, d, "a", "1")
	d.Close()
	d = openTest(t, fs, memPath, Options{})
	if d.pageSize != 128 {
		t.Fatalf("reopened with page size %d, want 128 from the file", d.pageSize)
	}
	d.Close()
	o := Options{PageSize: 256, fs: fs}
	if _, err := Open(memPath, &o); err == nil {
		t.Fatal("opening a 128-byte-page file with PageSize 256 should fail")
	}
}

func TestLargeTransaction(t *testing.T) {
	fs := crashfs.New()
	d := openTest(t, fs, memPath, Options{})
	key := func(i int) []byte { return []byte(fmt.Sprintf("key-%05d", i)) }
	err := d.Update(func(tx *Tx) error {
		for i := 0; i < 5000; i++ {
			if err := tx.Put(key(i), []byte(fmt.Sprintf("value-%d", i))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("large transaction: %v", err)
	}
	d.Close()
	d = openTest(t, fs, memPath, Options{})
	defer d.Close()
	for i := 0; i < 5000; i++ {
		v, found, err := d.Get(key(i))
		if err != nil || !found || string(v) != fmt.Sprintf("value-%d", i) {
			t.Fatalf("key %d after reopen = (%q, %v, %v)", i, v, found, err)
		}
	}
	if err := d.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestUseAfterClose(t *testing.T) {
	d, _ := memDB(t, 128)
	tx, _ := d.Begin()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	k := []byte("k")
	_, beginErr := d.Begin()
	_, deleteErr := d.Delete(k)
	_, _, getErr := d.Get(k)
	for name, err := range map[string]error{
		"Begin":  beginErr,
		"Put":    d.Put(k, k),
		"Delete": deleteErr,
		"Get":    getErr,
		"Scan":   d.Scan(func(k, v []byte) bool { return true }),
		"Update": d.Update(func(tx *Tx) error { return nil }),
		"Check":  d.Check(),
		"Close":  d.Close(),
	} {
		if !errors.Is(err, ErrClosed) {
			t.Errorf("%s after Close = %v, want ErrClosed", name, err)
		}
	}
	if err := tx.Commit(); !errors.Is(err, ErrTxDone) {
		t.Errorf("Commit of a transaction ended by Close = %v, want ErrTxDone", err)
	}
}

func TestWALSyncErrorFailsDatabase(t *testing.T) {
	d, fs := memDB(t, 128)
	defer d.Close()
	boom := errors.New("disk on fire")
	fs.FailWhen(func(op crashfs.Op) bool { return op.Kind == crashfs.OpSync && op.Name == memPath+".wal" }, boom)
	err := d.Put([]byte("a"), []byte("1"))
	if !errors.Is(err, ErrFailed) || !errors.Is(err, boom) {
		t.Fatalf("Put with a failing WAL sync = %v, want ErrFailed wrapping the cause", err)
	}
	if _, _, err := d.Get([]byte("a")); !errors.Is(err, ErrFailed) {
		t.Fatalf("Get after the failure = %v, want ErrFailed", err)
	}
	if _, err := d.Begin(); !errors.Is(err, ErrFailed) {
		t.Fatalf("Begin after the failure = %v, want ErrFailed", err)
	}
}

func TestReadErrorAbortsTx(t *testing.T) {
	d, fs := memDB(t, 128)
	defer d.Close()
	// Move the pages into the database file, where the failing read happens.
	if err := d.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("bad sector")
	fs.FailWhen(func(op crashfs.Op) bool { return op.Kind == crashfs.OpRead && op.Name == memPath }, boom)
	tx, _ := d.Begin()
	err := tx.Put([]byte("a"), []byte("1"))
	if err == nil || errors.Is(err, btree.ErrEntryTooLarge) {
		t.Fatalf("Put with a failing read = %v, want the read error", err)
	}
	if err := tx.Put([]byte("b"), []byte("2")); !errors.Is(err, ErrTxAborted) {
		t.Fatalf("Put after the error = %v, want ErrTxAborted", err)
	}
	if err := tx.Commit(); !errors.Is(err, ErrTxAborted) {
		t.Fatalf("Commit after the error = %v, want ErrTxAborted", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	mustPut(t, d, "c", "3")
	if got, want := dump(t, d), map[string]string{"c": "3"}; !sameMap(got, want) {
		t.Fatalf("after the aborted transaction: %v, want %v", got, want)
	}
}

func TestRandomTransactionsMatchOracle(t *testing.T) {
	fs := crashfs.New()
	d := openTest(t, fs, memPath, Options{PageSize: 64})
	defer func() { d.Close() }()
	oracle := map[string]string{}
	rng := rand.New(rand.NewSource(7))
	for n := 1; n <= 300; n++ {
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		staged := map[string]string{}
		for k, v := range oracle {
			staged[k] = v
		}
		for i := 0; i < 1+rng.Intn(6); i++ {
			k := fmt.Sprintf("%c%c", 'a'+rng.Intn(10), '0'+rng.Intn(10))
			if rng.Intn(3) == 0 {
				if _, err := tx.Delete([]byte(k)); err != nil {
					t.Fatal(err)
				}
				delete(staged, k)
			} else {
				v := fmt.Sprintf("v%d", rng.Intn(1000))
				if err := tx.Put([]byte(k), []byte(v)); err != nil {
					t.Fatal(err)
				}
				staged[k] = v
			}
		}
		if n%5 == 0 {
			err = tx.Rollback()
		} else {
			err = tx.Commit()
			oracle = staged
		}
		if err != nil {
			t.Fatalf("transaction %d: %v", n, err)
		}
		if got := dump(t, d); !sameMap(got, oracle) {
			t.Fatalf("after transaction %d: %v, want %v", n, got, oracle)
		}
		if err := d.Check(); err != nil {
			t.Fatalf("Check after transaction %d: %v", n, err)
		}
		assertNoLeaks(t, d)
		if n%50 == 0 {
			d.Close()
			d = openTest(t, fs, memPath, Options{})
		}
	}
}

func TestTxScanFrom(t *testing.T) {
	d, _ := memDB(t, 64)
	defer d.Close()
	for _, k := range []string{"a", "b", "c", "d"} {
		mustPut(t, d, k, "v")
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := tx.Put([]byte("bb"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Delete([]byte("c")); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := tx.ScanFrom([]byte("b"), func(k, v []byte) bool {
		got = append(got, string(k))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[b bb d]" {
		t.Fatalf("ScanFrom inside the transaction = %v, want [b bb d]", got)
	}
}

func TestMaxEntrySize(t *testing.T) {
	d, _ := memDB(t, 128)
	defer d.Close()
	max := d.MaxEntrySize()
	if max != (128-7)/3-4 {
		t.Fatalf("MaxEntrySize = %d", max)
	}
	if err := d.Put([]byte("k"), make([]byte, max-1)); err != nil {
		t.Fatalf("an entry of exactly the limit was rejected: %v", err)
	}
	if err := d.Put([]byte("k"), make([]byte, max)); !errors.Is(err, btree.ErrEntryTooLarge) {
		t.Fatalf("an entry over the limit gave %v", err)
	}
}
