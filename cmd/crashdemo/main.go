// Command crashdemo shows emberdb surviving crashes. It starts a writer
// process that moves money between bank accounts, one transaction per
// transfer, and kills it at a random moment. Then it reopens the database and
// checks that recovery kept every acknowledged transfer and that the money
// still adds up. It does this for several rounds on the same database.
package main

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/retgere5/emberdb/internal/bank"
	"github.com/retgere5/emberdb/pkg/db"
)

func main() { os.Exit(run()) }

func run() int {
	rounds := flag.Int("rounds", 5, "number of kill-and-recover rounds")
	path := flag.String("db", "", "database file (default: a temporary file, removed at the end)")
	seed := flag.Int64("seed", time.Now().UnixNano(), "seed for the kill times")
	child := flag.Bool("child", false, "run as the writer process (used by crashdemo itself)")
	flag.Parse()

	if *child {
		err := bank.RunWriter(*path, os.Stdout)
		fmt.Fprintln(os.Stderr, err)
		return bank.WriterFailed
	}
	if *path == "" {
		dir, err := os.MkdirTemp("", "crashdemo")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		*path = filepath.Join(dir, "bank.db")
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	fmt.Printf("crashdemo: %d accounts holding %d in total, database %s\n", bank.Accounts, bank.Total, *path)
	// Transfers already in the database count as acknowledged.
	done, err := verify(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rng := rand.New(rand.NewSource(*seed))
	for round := 1; round <= *rounds; round++ {
		after := time.Duration(100+rng.Intn(400)) * time.Millisecond
		acked, err := bank.KillWriter(exec.Command(exe, "-child", "-db", *path), after, done)
		if err == nil {
			done, err = verify(*path)
		}
		if err == nil && done != acked && done != acked+1 {
			err = fmt.Errorf("recovered %d transfers, but %d were acknowledged", done, acked)
		}
		if err != nil {
			fmt.Printf("round %d: FAILED: %v\n", round, err)
			return 1
		}
		fmt.Printf("round %d: killed after %d commits -> recovered %d, check ok, total %d ok\n", round, acked, done, bank.Total)
	}
	return 0
}

// verify opens the database, which runs recovery, checks it with
// bank.Verify, and returns the last transfer it holds.
func verify(path string) (uint64, error) {
	d, err := db.Open(path, nil)
	if err != nil {
		return 0, err
	}
	defer d.Close()
	return bank.Verify(d)
}
