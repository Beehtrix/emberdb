package db

import (
	"errors"
	"fmt"
	"math/rand"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
)

// The crash workload: small pages so the tree splits and merges a lot, and a
// small checkpoint size so checkpoints run often.
const (
	crashPageSize       = 64
	crashCheckpointSize = 2048
	crashTxs            = 60
)

var crashModels = []crashfs.Model{
	{Unsynced: crashfs.LoseUnsynced},
	{Unsynced: crashfs.KeepUnsynced},
	{Unsynced: crashfs.KeepUnsynced, Tear: true},
	{Unsynced: crashfs.RandomUnsynced},
	{Unsynced: crashfs.RandomUnsynced, Tear: true},
}

func crashOptions(fs *crashfs.FS) *Options {
	return &Options{PageSize: crashPageSize, CheckpointSize: crashCheckpointSize, fs: fs}
}

// crashRun is what a workload run tells the checker about the states a
// recovered database may be in.
type crashRun struct {
	acked    map[string]string // state after the last commit that returned nil
	inFlight map[string]string // state if the commit running at the crash lands (== acked when none)
}

func copyMap(m map[string]string) map[string]string {
	c := make(map[string]string, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

// runWorkload opens a database on fs and runs the seeded workload until it
// ends or hits the simulated crash. Any error other than the crash fails the
// test. Because the random choices do not depend on the crash point, every
// run performs the same file operations up to its crash. With pin, a read
// transaction stays open from transaction 10 to 40, so the checkpoints in
// between cannot empty the log.
func runWorkload(t *testing.T, fs *crashfs.FS, seed int64, pin bool) crashRun {
	t.Helper()
	run := crashRun{acked: map[string]string{}, inFlight: map[string]string{}}
	crashed := func(err error) bool {
		t.Helper()
		if err != nil && !errors.Is(err, crashfs.ErrCrashed) {
			t.Fatalf("workload error that is not the simulated crash: %v", err)
		}
		return err != nil
	}
	d, err := Open(memPath, crashOptions(fs))
	if crashed(err) {
		return run
	}
	rng := rand.New(rand.NewSource(seed))
	var reader *Tx
	for n := 1; n <= crashTxs; n++ {
		switch {
		case pin && n == 10:
			if reader, err = d.BeginRead(); crashed(err) {
				return run
			}
		case pin && n == 40:
			if crashed(reader.Rollback()) {
				return run
			}
		}
		tx, err := d.Begin()
		if crashed(err) {
			return run
		}
		staged := copyMap(run.acked)
		for i, ops := 0, 1+rng.Intn(6); i < ops; i++ {
			k := fmt.Sprintf("%c%c", 'a'+rng.Intn(10), '0'+rng.Intn(10))
			if rng.Intn(3) == 0 {
				_, err = tx.Delete([]byte(k))
				delete(staged, k)
			} else {
				v := make([]byte, 1+rng.Intn(8))
				for j := range v {
					v[j] = byte('A' + rng.Intn(26))
				}
				err = tx.Put([]byte(k), v)
				staged[k] = string(v)
			}
			if crashed(err) {
				return run
			}
		}
		if n%6 == 0 {
			if crashed(tx.Rollback()) {
				return run
			}
			continue
		}
		run.inFlight = staged
		if crashed(tx.Commit()) {
			return run
		}
		run.acked = staged
	}
	crashed(d.Close())
	return run
}

// checkRecovered opens a crashed file system and checks that recovery
// succeeds, the database is consistent with no leaked pages, and it holds the
// last acknowledged state or the state of the commit that was in progress.
func checkRecovered(t *testing.T, fs *crashfs.FS, run crashRun, where string) {
	t.Helper()
	d, err := Open(memPath, crashOptions(fs))
	if err != nil {
		t.Fatalf("%s: Open after the crash: %v", where, err)
	}
	defer d.Close()
	if err := d.Check(); err != nil {
		t.Fatalf("%s: Check: %v", where, err)
	}
	if err := leakCheck(d); err != nil {
		t.Fatalf("%s: %v", where, err)
	}
	got := dump(t, d)
	if !sameMap(got, run.acked) && !sameMap(got, run.inFlight) {
		t.Fatalf("%s: recovered %v\nwant the last acknowledged state %v\nor the in-flight commit %v", where, got, run.acked, run.inFlight)
	}
}

func TestCrashAtEveryOperation(t *testing.T) { crashAtEveryOperation(t, false) }

// The same with a read transaction open through part of the workload, so
// that checkpoints stop short of the latest commit.
func TestCrashAtEveryOperationWithReader(t *testing.T) { crashAtEveryOperation(t, true) }

func crashAtEveryOperation(t *testing.T, pin bool) {
	seeds, step := 4, 1
	if testing.Short() {
		seeds, step = 1, 7
	}
	for seed := int64(1); seed <= int64(seeds); seed++ {
		dry := crashfs.New()
		final := runWorkload(t, dry, seed, pin)
		total := dry.Ops() // before checkRecovered below adds operations of its own
		resets := 0
		for _, op := range dry.Log() {
			if op.Kind == crashfs.OpTruncate && op.Name == walPath {
				resets++
			}
		}
		// One reset at open and one at close; the rest are automatic checkpoints.
		if resets < 4 {
			t.Fatalf("seed %d: the workload reset the log %d times; checkpoints are not exercised", seed, resets)
		}
		t.Logf("seed %d: %d crash points, %d log resets", seed, total, resets)
		checkRecovered(t, dry, final, fmt.Sprintf("seed %d, no crash", seed))

		for n := 1; n <= total; n += step {
			fs := crashfs.New()
			fs.CrashAfter(n)
			run := runWorkload(t, fs, seed, pin)
			for i, m := range crashModels {
				m.Seed = int64(n*10 + i)
				checkRecovered(t, fs.Restart(m), run, fmt.Sprintf("seed %d, crash at op %d of %d, model %d", seed, n, total, i))
			}
		}
	}
}

func TestCrashDuringRecovery(t *testing.T) {
	seeds, every := 2, 5
	if testing.Short() {
		seeds, every = 1, 15
	}
	for seed := int64(1); seed <= int64(seeds); seed++ {
		recoverAfterEveryCrash(t, seed, every)
	}
}

// recoverAfterEveryCrash crashes the workload at every few operations, then
// crashes again at every operation of the recovery that follows.
func recoverAfterEveryCrash(t *testing.T, seed int64, every int) {
	t.Helper()
	dry := crashfs.New()
	runWorkload(t, dry, seed, false)
	for n := 1; n <= dry.Ops(); n += every {
		fs := crashfs.New()
		fs.CrashAfter(n)
		run := runWorkload(t, fs, seed, false)
		m := crashfs.Model{Unsynced: crashfs.KeepUnsynced, Tear: true, Seed: int64(n)}

		// Count the file operations an uninterrupted Open does on this state.
		probe := fs.Restart(m)
		d, err := Open(memPath, crashOptions(probe))
		if err != nil {
			t.Fatalf("seed %d, crash at op %d: Open: %v", seed, n, err)
		}
		openOps := probe.Ops()
		d.Close()

		for k := 1; k <= openOps; k++ {
			r := fs.Restart(m)
			r.CrashAfter(k)
			if _, err := Open(memPath, crashOptions(r)); !errors.Is(err, crashfs.ErrCrashed) {
				t.Fatalf("seed %d, crash at op %d, then at op %d of Open: Open = %v, want ErrCrashed", seed, n, k, err)
			}
			second := crashfs.Model{Unsynced: crashfs.LoseUnsynced}
			if k%2 == 1 {
				second = crashfs.Model{Unsynced: crashfs.KeepUnsynced, Tear: true, Seed: int64(k)}
			}
			checkRecovered(t, r.Restart(second), run, fmt.Sprintf("seed %d, crash at op %d, then at op %d of recovery", seed, n, k))
		}
	}
}
