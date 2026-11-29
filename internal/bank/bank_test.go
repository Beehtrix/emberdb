package bank

import (
	"path/filepath"
	"testing"

	"github.com/retgere5/emberdb/pkg/db"
)

func openBank(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "bank.db"), &db.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := Setup(d); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := Setup(d); err != nil {
		t.Fatalf("second Setup: %v", err)
	}
	return d
}

func TestTransfersKeepTotal(t *testing.T) {
	d := openBank(t)
	if seq, err := Verify(d); err != nil || seq != 0 {
		t.Fatalf("Verify after Setup = (%d, %v), want (0, nil)", seq, err)
	}
	for n := uint64(1); n <= 500; n++ {
		if err := Transfer(d, n); err != nil {
			t.Fatalf("Transfer %d: %v", n, err)
		}
	}
	if seq, err := Verify(d); err != nil || seq != 500 {
		t.Fatalf("Verify = (%d, %v), want (500, nil)", seq, err)
	}
}

func TestVerifyCatchesBrokenBooks(t *testing.T) {
	d := openBank(t)
	for n := uint64(1); n <= 20; n++ {
		Transfer(d, n)
	}
	// Money appears out of nowhere: the total and the replay both disagree.
	if err := d.Put(accountKey(0), []byte("999999")); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(d); err == nil {
		t.Fatal("Verify accepted books that do not add up")
	}
}
