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
	for round := 1; round <= rounds; round++ {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), killEnv+"="+path)
		last, err := bank.KillWriter(cmd, time.Duration(50+rng.Intn(250))*time.Millisecond)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		d, err := db.Open(path, nil)
		if err != nil {
			t.Fatalf("round %d: Open after the kill: %v", round, err)
		}
		seq, err := bank.Verify(d)
		d.Close()
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if seq != last && seq != last+1 {
			t.Fatalf("round %d: recovered transfer %d, but the last acknowledged one was %d", round, seq, last)
		}
		t.Logf("round %d: killed after %d acknowledged transfers, recovered %d", round, last, seq)
	}
}
