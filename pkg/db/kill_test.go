package db_test

import (
	"bufio"
	"bytes"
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

// writerFailed is the exit code of a writer that stopped on its own.
const writerFailed = 3

func TestMain(m *testing.M) {
	if path := os.Getenv(killEnv); path != "" {
		err := bank.RunWriter(path, os.Stdout)
		fmt.Fprintln(os.Stderr, err)
		os.Exit(writerFailed)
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
		last := killWriter(t, path, time.Duration(50+rng.Intn(250))*time.Millisecond)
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

// killWriter starts a writer process on path, kills it after the given time,
// and returns the last transfer it acknowledged (0 if none). The acks are read
// to the end of the pipe, after the process is gone, so none is missed.
func killWriter(t *testing.T, path string, after time.Duration) uint64 {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), killEnv+"="+path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	acks := make(chan uint64, 1)
	go func() {
		var last uint64
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			var n uint64
			if _, err := fmt.Sscanf(sc.Text(), "ack %d", &n); err == nil {
				last = n
			}
		}
		acks <- last
	}()
	time.Sleep(after)
	cmd.Process.Kill() // an error here means it already exited; the exit code tells
	last := <-acks
	cmd.Wait()
	if cmd.ProcessState.ExitCode() == writerFailed {
		t.Fatalf("the writer stopped on its own: %s", stderr.String())
	}
	return last
}
