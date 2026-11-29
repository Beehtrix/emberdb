package db

import (
	"encoding/binary"
	"testing"
)

func TestMetaRoundTrip(t *testing.T) {
	p := encodeMeta(meta{pageSize: 128, root: 7, freeHead: 9})
	if len(p) != 128 {
		t.Fatalf("meta page is %d bytes, want 128", len(p))
	}
	got, err := decodeMeta(p)
	if err != nil {
		t.Fatalf("decodeMeta: %v", err)
	}
	want := meta{pageSize: 128, root: 7, freeHead: 9, version: formatVersion}
	if got != want {
		t.Fatalf("decodeMeta = %+v, want %+v", got, want)
	}
}

func TestDecodePhase1Meta(t *testing.T) {
	b := make([]byte, 4096)
	binary.LittleEndian.PutUint32(b[0:], metaMagic)
	binary.LittleEndian.PutUint32(b[4:], 4096)
	binary.LittleEndian.PutUint32(b[8:], 1)
	got, err := decodeMeta(b)
	if err != nil {
		t.Fatalf("decodeMeta of a phase 1 meta page: %v", err)
	}
	want := meta{pageSize: 4096, root: 1, freeHead: 0, version: 0}
	if got != want {
		t.Fatalf("decodeMeta = %+v, want %+v", got, want)
	}
}

func TestDecodeMetaRejects(t *testing.T) {
	good := encodeMeta(meta{pageSize: 128, root: 1})
	cases := []struct {
		name   string
		mutate func(b []byte)
	}{
		{"bad magic", func(b []byte) { b[0] ^= 0xFF }},
		{"page size 32", func(b []byte) { binary.LittleEndian.PutUint32(b[4:], 32) }},
		{"version 3", func(b []byte) { binary.LittleEndian.PutUint32(b[16:], 3) }},
	}
	for _, c := range cases {
		b := append([]byte(nil), good...)
		c.mutate(b)
		if _, err := decodeMeta(b); err == nil {
			t.Errorf("%s: decodeMeta accepted it", c.name)
		}
	}
	if _, err := decodeMeta(good[:10]); err == nil {
		t.Error("decodeMeta accepted a 10-byte slice")
	}
}
