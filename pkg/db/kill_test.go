package db_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/retgere5/emberdb/internal/bank"
	"github.com/retgere5/emberdb/pkg/db"
)

// killEnv makes the test binary act as a writer process for the database
// path it names, instead of running tests.
const killEnv = "EMBERDB_KILL_CHILD"

// holdEnv makes the test binary open the database path it names and keep it
// open until it is killed or its stdin is closed.
const holdEnv = "EMBERDB_HOLD_CHILD"

func TestMain(m *testing.M) {
	if path := os.Getenv(killEnv); path != "" {
		err := bank.RunWriter(path, os.Stdout)
		fmt.Fprintln(os.Stderr, err)
		os.Exit(bank.WriterFailed)
	}
	if path := os.Getenv(holdEnv); path != "" {
		os.Exit(hold(path))
	}
	os.Exit(m.Run())
}

// hold opens the database at path, says "open" on stdout, and keeps the
// database open until stdin is closed or the process is killed.
func hold(path string) int {
	d, err := db.Open(path, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("open")
	io.Copy(io.Discard, os.Stdin)
	if err := d.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// requireLocking skips the test on systems where Open takes no lock.
func requireLocking(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd", "windows":
	default:
		t.Skipf("Open takes no lock on %s", runtime.GOOS)
	}
}

func TestSecondOpenIsLockedOnDisk(t *testing.T) {
	requireLocking(t)
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := db.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d2, err := db.Open(path, nil); !errors.Is(err, db.ErrLocked) {
		if err == nil {
			d2.Close()
		}
		d.Close()
		t.Fatalf("second Open in the same process = %v, want ErrLocked", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = db.Open(path, nil)
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	d.Close()
}

// While another process has the database open, Open fails with ErrLocked
// rather than letting the two lose each other's commits. Once that process
// is killed, the database opens again.
func TestLockedAcrossProcesses(t *testing.T) {
	requireLocking(t)
	path := filepath.Join(t.TempDir(), "held.db")
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), holdEnv+"="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		cmd.Process.Kill()
		cmd.Wait()
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "open\n" {
		stop()
		t.Fatalf("the other process did not open the database: %q, %v, %s", line, err, stderr.String())
	}
	if d, err := db.Open(path, nil); !errors.Is(err, db.ErrLocked) {
		if err == nil {
			d.Close()
		}
		stop()
		t.Fatalf("Open while another process has the database open = %v, want ErrLocked", err)
	}
	stop()
	d, err := db.Open(path, nil)
	if err != nil {
		t.Fatalf("Open after the other process was killed: %v", err)
	}
	d.Close()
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
