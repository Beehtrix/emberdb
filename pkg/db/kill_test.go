package db_test

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/retgere5/emberdb/internal/bank"
	"github.com/retgere5/emberdb/pkg/db"
)

// killEnv makes the test binary act as a writer process for the database
// path it names, instead of running tests.
const killEnv = "EMBERDB_KILL_CHILD"

func TestMain(m *testing.M) {
	if path := os.Getenv(killEnv); path != "" {
		err := bank.RunWriter(path, os.Stdout)
		fmt.Fprintln(os.Stderr, err)
		os.Exit(bank.WriterFailed)
	}
	os.Exit(m.Run())
}

func TestKillDuringTransfers(t *testing.T) {
	rounds := 5
	if testing.Short() {
		rounds = 2
	}
	path := filepath.Join(t.TempDir(), "bank.db")
	rng := rand.New(rand.NewSource(1))
	var done uint64
	for round := 1; round <= rounds; round++ {
		done = killRound(t, path, time.Duration(50+rng.Intn(250))*time.Millisecond, done)
	}
}

// A writer killed before it acknowledges anything leaves the database as it
// was, and the transfers already there still count as acknowledged.
func TestKillBeforeFirstAck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bank.db")
	d, err := db.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := bank.Setup(d); err != nil {
		t.Fatal(err)
	}
	for n := uint64(1); n <= 10; n++ {
		if err := bank.Transfer(d, n); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	killRound(t, path, 0, 10)
}

// killRound runs a writer on the database at path, which holds transfers up
// to done, kills it after the given time, and checks that recovery kept every
// acknowledged transfer and at most one more. It returns the last transfer
// recovered.
func killRound(t *testing.T, path string, after time.Duration, done uint64) uint64 {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), killEnv+"="+path)
	last, err := bank.KillWriter(cmd, after, done)
	if err != nil {
		t.Fatalf("kill after %v: %v", after, err)
	}
	d, err := db.Open(path, nil)
	if err != nil {
		t.Fatalf("kill after %v: Open: %v", after, err)
	}
	seq, err := bank.Verify(d)
	d.Close()
	if err != nil {
		t.Fatalf("kill after %v: %v", after, err)
	}
	if seq != last && seq != last+1 {
		t.Fatalf("kill after %v: recovered transfer %d, but the last acknowledged one was %d", after, seq, last)
	}
	t.Logf("kill after %v: %d acknowledged, recovered %d", after, last, seq)
	return seq
}
