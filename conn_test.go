package emberdb

import (
	"errors"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDBExecNeedsConnForTransactions(t *testing.T) {
	d, _ := openSQL(t)
	want := "BEGIN, COMMIT and ROLLBACK need a Conn: use DB.Conn"
	for _, q := range []string{"BEGIN", "COMMIT", "ROLLBACK"} {
		if got := execErr(d, q); got != want {
			t.Errorf("%s on a DB: %s, want %s", q, got, want)
		}
	}
}

func TestConnConflict(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	c1, c2 := d.Conn(), d.Conn()
	defer c1.Close()
	defer c2.Close()
	mustExec(t, c1, "BEGIN")
	mustExec(t, c2, "BEGIN")
	query(t, c1, "SELECT age FROM users WHERE id = 1")
	query(t, c2, "SELECT age FROM users WHERE id = 1")
	mustExec(t, c1, "UPDATE users SET age = 99 WHERE id = 1")
	mustExec(t, c1, "COMMIT")
	if _, err := c2.Exec("UPDATE users SET age = 1 WHERE id = 1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("UPDATE after another connection committed = %v, want ErrConflict", err)
	}
	if got := query(t, c2, "SELECT age FROM users WHERE id = 1"); got != "36" {
		t.Fatalf("the transaction that lost the race sees age %s, want its snapshot's 36", got)
	}
	mustExec(t, c2, "ROLLBACK")
	mustExec(t, c2, "UPDATE users SET age = 1 WHERE id = 1")
	if got := query(t, d, "SELECT age FROM users WHERE id = 1"); got != "1" {
		t.Fatalf("age = %s after the retry, want 1", got)
	}
}

func TestReadsDoNotWaitForWriter(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "INSERT INTO users VALUES (4, 'x', 1)") // c now holds the writer role
	start := time.Now()
	if got := query(t, d, "SELECT id FROM users WHERE id >= 3"); got != "3" {
		t.Fatalf("a SELECT during the transaction sees %s, want only the committed row 3", got)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("the SELECT took %v: it waited for the write transaction", waited)
	}
	mustExec(t, c, "COMMIT")
	if got := query(t, d, "SELECT id FROM users WHERE id = 4"); got != "4" {
		t.Fatalf("after COMMIT: %s", got)
	}
}

func TestScriptEndingInsideTransaction(t *testing.T) {
	d, _ := openSQL(t)
	err := d.ExecScript("CREATE TABLE t (a INTEGER); BEGIN; INSERT INTO t VALUES (1)")
	if want := "the script ended inside a transaction, which was rolled back"; err == nil || err.Error() != want {
		t.Fatalf("ExecScript = %v, want %q", err, want)
	}
	if got := query(t, d, "SELECT a FROM t"); got != "" {
		t.Fatalf("rows from the rolled back transaction: %s", got)
	}
	if err := d.ExecScript("BEGIN; INSERT INTO t VALUES (2); COMMIT"); err != nil {
		t.Fatal(err)
	}
	if got := query(t, d, "SELECT a FROM t"); got != "2" {
		t.Fatalf("after a script with its own COMMIT: %s", got)
	}
}

func TestConnTablesSeeOpenTransaction(t *testing.T) {
	d, _ := openSQL(t)
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "CREATE TABLE z (a INTEGER)")
	if names, err := c.Tables(); err != nil || strings.Join(names, ",") != "z" {
		t.Fatalf("Conn.Tables in the transaction = %v, %v, want [z]", names, err)
	}
	if s, err := c.Schema("z"); err != nil || s != "CREATE TABLE z (a INTEGER)" {
		t.Fatalf("Conn.Schema = %q, %v", s, err)
	}
	if names, err := d.Tables(); err != nil || len(names) != 0 {
		t.Fatalf("DB.Tables sees %v, %v before the commit", names, err)
	}
	mustExec(t, c, "ROLLBACK")
	if names, _ := c.Tables(); len(names) != 0 {
		t.Fatalf("after ROLLBACK: %v", names)
	}
}

// transfer moves half of one account's balance to another in a transaction
// of its own, on c.
func transfer(c *Conn, from, to int) error {
	if _, err := c.Exec("BEGIN"); err != nil {
		return err
	}
	r, err := c.Exec("SELECT balance FROM accounts WHERE id = ?", from)
	if err != nil {
		return err
	}
	amount := r.Rows[0][0].(int64) / 2
	if _, err := c.Exec("UPDATE accounts SET balance = balance - ? WHERE id = ?", amount, from); err != nil {
		return err
	}
	if _, err := c.Exec("UPDATE accounts SET balance = balance + ? WHERE id = ?", amount, to); err != nil {
		return err
	}
	_, err = c.Exec("COMMIT")
	return err
}

func TestConcurrentConns(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE accounts (id INTEGER PRIMARY KEY, balance INTEGER NOT NULL)")
	for i := 1; i <= 5; i++ {
		mustExec(t, d, "INSERT INTO accounts VALUES (?, 100)", i)
	}
	sum := func() (int64, error) {
		r, err := d.Exec("SELECT id, balance FROM accounts")
		if err != nil {
			return 0, err
		}
		var s int64
		for _, row := range r.Rows {
			s += row[1].(int64)
		}
		return s, nil
	}

	var writers sync.WaitGroup
	conflicts := make([]int, 4)
	for w := range conflicts {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			c := d.Conn()
			defer c.Close()
			rng := rand.New(rand.NewSource(int64(w)))
			for n := 0; n < 50; n++ {
				from, to := 1+rng.Intn(5), 1+rng.Intn(5)
				for {
					err := transfer(c, from, to)
					if err == nil {
						break
					}
					if !errors.Is(err, ErrConflict) {
						t.Errorf("writer %d: %v", w, err)
						return
					}
					conflicts[w]++
					if _, err := c.Exec("ROLLBACK"); err != nil {
						t.Errorf("writer %d: ROLLBACK after a conflict: %v", w, err)
						return
					}
				}
			}
		}(w)
	}
	done := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-done:
				return
			default:
			}
			if s, err := sum(); err != nil || s != 500 {
				t.Errorf("a snapshot adds up to %d (err %v), want 500", s, err)
				return
			}
		}
	}()
	writers.Wait()
	close(done)
	<-readerDone
	if s, err := sum(); err != nil || s != 500 {
		t.Fatalf("the accounts add up to %d (err %v) at the end, want 500", s, err)
	}
	total := 0
	for _, n := range conflicts {
		total += n
	}
	t.Logf("%d conflicts, each followed by a retry", total)
}
