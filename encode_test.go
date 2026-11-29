package emberdb

import (
	"bytes"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

func TestIntKeyOrder(t *testing.T) {
	vals := []int64{math.MinInt64, math.MinInt64 + 1, -256, -1, 0, 1, 255, 256, math.MaxInt64 - 1, math.MaxInt64}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 500; i++ {
		vals = append(vals, rng.Int63()-rng.Int63())
	}
	for _, a := range vals {
		for _, b := range vals {
			want := 0
			if a < b {
				want = -1
			} else if a > b {
				want = 1
			}
			if got := bytes.Compare(rowKey(1, a), rowKey(1, b)); got != want {
				t.Fatalf("keys of %d and %d compare as %d, want %d", a, b, got, want)
			}
		}
	}
}

func TestTextKeyOrder(t *testing.T) {
	vals := []string{"", "a", "ab", "abc", "b", "\x00", "\x00\x00", "\xff", "a\x00", "a\xff", "Z", "zz"}
	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 300; i++ {
		b := make([]byte, rng.Intn(6))
		for j := range b {
			b[j] = byte(rng.Intn(256))
		}
		vals = append(vals, string(b))
	}
	for _, a := range vals {
		for _, b := range vals {
			if got, want := bytes.Compare(rowKey(1, a), rowKey(1, b)), strings.Compare(a, b); got != want {
				t.Fatalf("keys of %q and %q compare as %d, want %d", a, b, got, want)
			}
		}
	}
}

func TestKeysOfTablesDoNotMix(t *testing.T) {
	low := [][]byte{rowKey(1, int64(math.MaxInt64)), rowKey(1, strings.Repeat("\xff", 20)), rowKey(255, int64(0))}
	high := [][]byte{rowKey(2, int64(math.MinInt64)), rowKey(2, ""), rowKey(256, int64(0))}
	for i, k := range low {
		if bytes.Compare(k, high[i]) >= 0 {
			t.Fatalf("key %x of a lower table sorts after %x", k, high[i])
		}
	}
	if !bytes.HasPrefix(rowKey(7, "x"), tablePrefix(7)) || !bytes.HasPrefix(rowKey(7, int64(3)), tablePrefix(7)) {
		t.Fatal("row keys do not start with their table prefix")
	}
}

func TestRowRoundTrip(t *testing.T) {
	vals := []interface{}{nil, int64(-5), "it's", "", int64(math.MaxInt64), int64(math.MinInt64), strings.Repeat("x", 300)}
	got, err := decodeRow(encodeRow(vals))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, vals) {
		t.Fatalf("got %v, want %v", got, vals)
	}
	if got, err := decodeRow(encodeRow(nil)); err != nil || len(got) != 0 {
		t.Fatalf("empty row = %v, %v", got, err)
	}
}

func TestDecodeRowRejectsGarbage(t *testing.T) {
	good := encodeRow([]interface{}{int64(300), "hello", nil})
	for n := 0; n < len(good); n++ {
		if _, err := decodeRow(good[:n]); err == nil {
			t.Fatalf("a row cut to %d of %d bytes decoded without error", n, len(good))
		}
	}
	if _, err := decodeRow(append(append([]byte(nil), good...), 0)); err == nil {
		t.Fatal("trailing bytes were accepted")
	}
	bad := append([]byte(nil), good...)
	bad[1] = 9 // the tag of the first value
	if _, err := decodeRow(bad); err == nil {
		t.Fatal("an unknown tag was accepted")
	}
	huge := []byte{1, tagText, 0xff, 0xff, 0xff, 0xff, 0x0f, 'a'}
	if _, err := decodeRow(huge); err == nil {
		t.Fatal("a string longer than the row was accepted")
	}
	if _, err := decodeRow([]byte{0xff, 0xff, 0xff, 0xff, 0x0f}); err == nil {
		t.Fatal("a value count larger than the row was accepted")
	}
}
