package db

import (
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/retgere5/emberdb/pkg/wal"
)

// These tests run goroutines against one database, so they use the real
// file system: the simulated one is not safe for concurrent use.

func osDB(t *testing.T, o Options) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path, &o)
	if err != nil {
		t.Fatal(err)
	}
	return d, path
}

func TestBeginWaitsForWriter(t *testing.T) {
	d, _ := osDB(t, Options{NoSync: true})
	defer d.Close()
	tx1, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		tx2, err := d.Begin()
		if err == nil {
			var v []byte
			if v, _, err = tx2.Get([]byte("a")); err == nil && string(v) != "1" {
				err = fmt.Errorf("the second writer sees a = %q, want 1", v)
			}
			tx2.Rollback()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("the second Begin returned (%v) while the first write transaction was open", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx1.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := tx1.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second Begin is still waiting after the first transaction committed")
	}
}

func TestBusyTimeout(t *testing.T) {
	d, _ := osDB(t, Options{NoSync: true, BusyTimeout: 30 * time.Millisecond})
	defer d.Close()
	tx1, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := d.Begin(); !errors.Is(err, ErrBusy) {
		t.Fatalf("Begin while a write transaction is open = %v, want ErrBusy", err)
	}
	if waited := time.Since(start); waited < 20*time.Millisecond {
		t.Fatalf("Begin gave up after %v, well before the 30ms busy timeout", waited)
	}
	r, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Upgrade(); !errors.Is(err, ErrBusy) {
		t.Fatalf("Upgrade while a write transaction is open = %v, want ErrBusy", err)
	}
	r.Rollback()
	tx1.Rollback()
	tx2, err := d.Begin()
	if err != nil {
		t.Fatalf("Begin once the writer ended: %v", err)
	}
	tx2.Rollback()
}

func TestUpgrade(t *testing.T) {
	d, _ := osDB(t, Options{NoSync: true})
	defer d.Close()
	if err := d.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	r1, _ := d.BeginRead()
	r2, _ := d.BeginRead()
	if err := r1.Upgrade(); err != nil {
		t.Fatalf("Upgrade with no commit since the reader began: %v", err)
	}
	if !r1.Writable() {
		t.Fatal("an upgraded transaction is not writable")
	}
	if err := r1.Put([]byte("a"), []byte("2")); err != nil {
		t.Fatal(err)
	}
	if err := r1.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := r2.Upgrade(); !errors.Is(err, ErrConflict) {
		t.Fatalf("Upgrade after another transaction committed = %v, want ErrConflict", err)
	}
	if r2.Writable() {
		t.Fatal("a transaction that failed to upgrade is writable")
	}
	if v, _, err := r2.Get([]byte("a")); err != nil || string(v) != "1" {
		t.Fatalf("after the failed upgrade the reader gets a = %q, %v, want its snapshot's 1", v, err)
	}
	if err := r2.Rollback(); err != nil {
		t.Fatal(err)
	}
	r3, _ := d.BeginRead()
	if err := r3.Upgrade(); err != nil {
		t.Fatal(err)
	}
	if err := r3.Put([]byte("b"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := r3.Commit(); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Get([]byte("b")); string(v) != "1" {
		t.Fatalf("b = %q after the upgraded transaction committed, want 1", v)
	}
}

func TestCloseWakesWaitingBegin(t *testing.T) {
	d, _ := osDB(t, Options{NoSync: true})
	tx1, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		_, err := d.Begin()
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("the second Begin returned (%v) while the first write transaction was open", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("a Begin waiting when the database closed = %v, want ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wake a goroutine waiting in Begin")
	}
	if err := tx1.Commit(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Commit of a transaction left open at Close = %v, want ErrClosed", err)
	}
	if err := tx1.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestReadAfterClose(t *testing.T) {
	d, _ := osDB(t, Options{NoSync: true})
	if err := d.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	r, err := d.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Get([]byte("a")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Get in a read transaction after Close = %v, want ErrClosed", err)
	}
	if err := r.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointDuringWriteTx(t *testing.T) {
	d, path := osDB(t, Options{NoSync: true})
	if err := d.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.Checkpoint() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Checkpoint waited for the open write transaction")
	}
	if n := d.log.Size(); n != wal.HeaderSize {
		t.Fatalf("the log is %d bytes after the checkpoint, want %d", n, wal.HeaderSize)
	}
	if v, _, err := tx.Get([]byte("a")); err != nil || string(v) != "1" {
		t.Fatalf("the writer gets a = %q, %v after the log started over, want 1", v, err)
	}
	if err := tx.Put([]byte("b"), []byte("2")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := Open(path, &Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	for k, want := range map[string]string{"a": "1", "b": "2"} {
		if v, _, _ := d2.Get([]byte(k)); string(v) != want {
			t.Fatalf("after reopening %s = %q, want %s", k, v, want)
		}
	}
}

func TestCloseDuringCommits(t *testing.T) {
	d, path := osDB(t, Options{NoSync: true, CheckpointSize: 16 << 10})
	acked := make([][]string, 3)
	ready := make(chan struct{}, len(acked))
	var wg sync.WaitGroup
	for g := range acked {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ; i++ {
				k := fmt.Sprintf("g%d-%05d", g, i)
				if err := d.Put([]byte(k), []byte("v")); err != nil {
					if !errors.Is(err, ErrClosed) {
						t.Errorf("Put %s: %v, want nil or ErrClosed", k, err)
					}
					return
				}
				acked[g] = append(acked[g], k)
				if i == 4 {
					ready <- struct{}{}
				}
			}
		}(g)
	}
	for range acked {
		<-ready
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close while goroutines commit: %v", err)
	}
	wg.Wait()
	d2, err := Open(path, &Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	for _, keys := range acked {
		for _, k := range keys {
			if _, found, err := d2.Get([]byte(k)); err != nil || !found {
				t.Fatalf("%s was acknowledged but is missing after reopening (err %v)", k, err)
			}
		}
	}
	if err := d2.Check(); err != nil {
		t.Fatal(err)
	}
}

// TestConcurrentTransfers moves money between accounts from several writer
// goroutines while reader goroutines add up the books. Every snapshot must
// hold the same total, and a reader must get the same balances when it
// reads them twice.
func TestConcurrentTransfers(t *testing.T) {
	const accounts, initial = 10, 1000
	const total = accounts * initial
	d, path := osDB(t, Options{PageSize: 512, CheckpointSize: 32 << 10, NoSync: true})
	acct := func(i int) []byte { return []byte(fmt.Sprintf("acct%02d", i)) }
	if err := d.Update(func(tx *Tx) error {
		for i := 0; i < accounts; i++ {
			if err := tx.Put(acct(i), []byte(strconv.Itoa(initial))); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	balances := func(tx *Tx) ([]int, int, error) {
		b := make([]int, accounts)
		sum := 0
		for i := range b {
			v, found, err := tx.Get(acct(i))
			if err != nil {
				return nil, 0, err
			}
			if !found {
				return nil, 0, fmt.Errorf("%s is missing", acct(i))
			}
			if b[i], err = strconv.Atoi(string(v)); err != nil {
				return nil, 0, err
			}
			sum += b[i]
		}
		return b, sum, nil
	}

	var writers, others sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < 4; w++ {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			rng := rand.New(rand.NewSource(int64(w)))
			for n := 0; n < 250; n++ {
				from, to := rng.Intn(accounts), rng.Intn(accounts)
				err := d.Update(func(tx *Tx) error {
					b, _, err := balances(tx)
					if err != nil {
						return err
					}
					amount := rng.Intn(b[from] + 1)
					b[from] -= amount
					b[to] += amount
					if err := tx.Put(acct(from), []byte(strconv.Itoa(b[from]))); err != nil {
						return err
					}
					return tx.Put(acct(to), []byte(strconv.Itoa(b[to])))
				})
				if err != nil {
					t.Errorf("writer %d, transfer %d: %v", w, n, err)
					return
				}
			}
		}(w)
	}
	var snapshots int64
	var countMu sync.Mutex
	for r := 0; r < 4; r++ {
		others.Add(1)
		go func(r int) {
			defer others.Done()
			for loop := 1; ; loop++ {
				select {
				case <-stop:
					return
				default:
				}
				err := d.View(func(tx *Tx) error {
					first, sum1, err := balances(tx)
					if err != nil {
						return err
					}
					second, sum2, err := balances(tx)
					if err != nil {
						return err
					}
					if sum1 != total || sum2 != total {
						return fmt.Errorf("the books add up to %d and %d, want %d", sum1, sum2, total)
					}
					for i := range first {
						if first[i] != second[i] {
							return fmt.Errorf("%s read as %d, then %d in the same snapshot", acct(i), first[i], second[i])
						}
					}
					return nil
				})
				if err == nil && loop%25 == 0 {
					err = d.Check()
				}
				if err != nil {
					t.Errorf("reader %d: %v", r, err)
					return
				}
				countMu.Lock()
				snapshots++
				countMu.Unlock()
			}
		}(r)
	}
	others.Add(1)
	go func() {
		defer others.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			if err := d.Checkpoint(); err != nil {
				t.Errorf("Checkpoint: %v", err)
				return
			}
		}
	}()
	writers.Wait()
	close(stop)
	others.Wait()
	if snapshots < 10 {
		t.Fatalf("only %d reader snapshots ran alongside the writers", snapshots)
	}

	check := func(d *DB) {
		t.Helper()
		if err := d.View(func(tx *Tx) error {
			_, sum, err := balances(tx)
			if err == nil && sum != total {
				err = fmt.Errorf("the books add up to %d, want %d", sum, total)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.Check(); err != nil {
			t.Fatal(err)
		}
	}
	check(d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := Open(path, &Options{PageSize: 512, NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	check(d2)
}
