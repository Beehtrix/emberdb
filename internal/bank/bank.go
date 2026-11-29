// Package bank is a small workload for crash tests and the crash demo. Money
// moves between accounts, one transfer per transaction, so the total never
// changes: a transfer that was only half applied shows up as books that do
// not add up.
package bank

import (
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/retgere5/emberdb/pkg/db"
)

// The bank has Accounts accounts that start with Initial each.
const (
	Accounts = 10
	Initial  = 1000
	Total    = Accounts * Initial
)

var seqKey = []byte("seq") // number of the last transfer applied

func accountKey(i int) []byte { return []byte(fmt.Sprintf("acct%02d", i)) }

// Setup creates the accounts and the transfer counter in one transaction,
// unless they already exist.
func Setup(d *db.DB) error {
	return d.Update(func(tx *db.Tx) error {
		if _, found, err := tx.Get(seqKey); err != nil || found {
			return err
		}
		for i := 0; i < Accounts; i++ {
			if err := tx.Put(accountKey(i), []byte(strconv.Itoa(Initial))); err != nil {
				return err
			}
		}
		return tx.Put(seqKey, []byte("0"))
	})
}

// move describes transfer n: who pays, who receives, and how much is asked.
func move(n uint64) (from, to int, amount int64) {
	from = int(n % Accounts)
	to = int((n*7 + 3) % Accounts)
	if to == from {
		to = (from + 1) % Accounts
	}
	return from, to, int64(1 + n%50)
}

// apply performs transfer n on balances. A payer short of money pays what it has.
func apply(balances []int64, n uint64) {
	from, to, amount := move(n)
	if balances[from] < amount {
		amount = balances[from]
	}
	balances[from] -= amount
	balances[to] += amount
}

// Transfer runs transfer number seq in one transaction and records seq.
func Transfer(d *db.DB, seq uint64) error {
	return d.Update(func(tx *db.Tx) error {
		balances := make([]int64, Accounts)
		from, to, _ := move(seq)
		for _, i := range []int{from, to} {
			b, err := readInt(tx.Get, accountKey(i))
			if err != nil {
				return err
			}
			balances[i] = b
		}
		apply(balances, seq)
		for _, i := range []int{from, to} {
			if err := tx.Put(accountKey(i), []byte(strconv.FormatInt(balances[i], 10))); err != nil {
				return err
			}
		}
		return tx.Put(seqKey, []byte(strconv.FormatUint(seq, 10)))
	})
}

func readInt(get func([]byte) ([]byte, bool, error), key []byte) (int64, error) {
	v, found, err := get(key)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, fmt.Errorf("bank: %s is missing", key)
	}
	return strconv.ParseInt(string(v), 10, 64)
}

// Verify checks the database and the books: the structure must be sound, the
// money must add up to Total, and every balance must match a replay of
// transfers 1 to seq. It returns seq, or 0 for a database never set up.
func Verify(d *db.DB) (uint64, error) {
	if err := d.Check(); err != nil {
		return 0, err
	}
	v, found, err := d.Get(seqKey)
	if err != nil {
		return 0, err
	}
	if !found {
		empty := true
		if err := d.Scan(func(k, v []byte) bool { empty = false; return false }); err != nil {
			return 0, err
		}
		if !empty {
			return 0, errors.New("bank: accounts exist without a transfer counter")
		}
		return 0, nil
	}
	seq, err := strconv.ParseUint(string(v), 10, 64)
	if err != nil {
		return 0, err
	}
	want := make([]int64, Accounts)
	for i := range want {
		want[i] = Initial
	}
	for n := uint64(1); n <= seq; n++ {
		apply(want, n)
	}
	var total int64
	for i := 0; i < Accounts; i++ {
		got, err := readInt(d.Get, accountKey(i))
		if err != nil {
			return 0, err
		}
		if got != want[i] {
			return 0, fmt.Errorf("bank: after transfer %d account %d holds %d, want %d", seq, i, got, want[i])
		}
		total += got
	}
	if total != Total {
		return 0, fmt.Errorf("bank: accounts add up to %d, want %d", total, Total)
	}
	return seq, nil
}

// RunWriter opens the database at path and runs transfers without end,
// writing "ack N" to out after transfer N commits. It returns only on an
// error; a caller stops it by killing the process.
func RunWriter(path string, out io.Writer) error {
	d, err := db.Open(path, nil)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := Setup(d); err != nil {
		return err
	}
	v, _, err := d.Get(seqKey)
	if err != nil {
		return err
	}
	seq, err := strconv.ParseUint(string(v), 10, 64)
	if err != nil {
		return err
	}
	for {
		seq++
		if err := Transfer(d, seq); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "ack %d\n", seq); err != nil {
			return err
		}
	}
}
