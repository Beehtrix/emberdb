package wal

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/vfs"
)

const testPageSize = 64

var frameSize = FrameHeaderSize + testPageSize

// frames builds one frame per id; page id i is filled with byte i.
func frames(ids ...int) []Frame {
	var out []Frame
	for _, id := range ids {
		out = append(out, Frame{PageID: pager.PageID(id), Data: bytes.Repeat([]byte{byte(id)}, testPageSize)})
	}
	return out
}

func openLog(t *testing.T, fs vfs.FS, name string, noSync bool) *Log {
	t.Helper()
	f, _, err := fs.OpenFile(name)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Open(f, noSync)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return l
}

// committedIDs returns the page ids of every committed transaction and checks
// each frame's data matches what frames() builds.
func committedIDs(t *testing.T, l *Log) [][]int {
	t.Helper()
	txs, err := l.Committed()
	if err != nil {
		t.Fatalf("Committed: %v", err)
	}
	var out [][]int
	for _, tx := range txs {
		var ids []int
		for _, fr := range tx {
			if !bytes.Equal(fr.Data, frames(int(fr.PageID))[0].Data) {
				t.Fatalf("frame for page %d has the wrong data", fr.PageID)
			}
			ids = append(ids, int(fr.PageID))
		}
		out = append(out, ids)
	}
	return out
}

func sameTxs(a, b [][]int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i]) != len(b[i]) {
			return false
		}
		for j := range a[i] {
			if a[i][j] != b[i][j] {
				return false
			}
		}
	}
	return true
}

func mustAppend(t *testing.T, l *Log, ids ...int) {
	t.Helper()
	if _, err := l.Append(frames(ids...)); err != nil {
		t.Fatalf("Append: %v", err)
	}
}

func mustReset(t *testing.T, l *Log, fresh bool) {
	t.Helper()
	if err := l.Reset(testPageSize, fresh); err != nil {
		t.Fatalf("Reset: %v", err)
	}
}

// logWith returns an in-memory file system holding a log with the given
// transactions, plus the raw bytes of that log.
func logWith(t *testing.T, txs ...[]int) (*crashfs.FS, []byte) {
	t.Helper()
	fs := crashfs.New()
	l := openLog(t, fs, "db.wal", false)
	mustReset(t, l, false)
	for _, tx := range txs {
		mustAppend(t, l, tx...)
	}
	b, _ := fs.ReadFile("db.wal")
	return fs, b
}

func TestEmptyFileIsEmptyLog(t *testing.T) {
	l := openLog(t, crashfs.New(), "db.wal", false)
	if l.Valid() || l.PageSize() != 0 {
		t.Fatalf("empty file: Valid=%v PageSize=%d, want false and 0", l.Valid(), l.PageSize())
	}
	if got := committedIDs(t, l); len(got) != 0 {
		t.Fatalf("empty file has transactions %v", got)
	}
}

func TestAppendThenCommitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.wal")
	l := openLog(t, vfs.OS, path, false)
	mustReset(t, l, false)
	mustAppend(t, l, 1, 2)
	mustAppend(t, l, 3)
	if want := int64(HeaderSize + 3*frameSize); l.Size() != want {
		t.Fatalf("Size = %d, want %d", l.Size(), want)
	}
	l.Close()

	l = openLog(t, vfs.OS, path, false)
	defer l.Close()
	if !l.Valid() || l.PageSize() != testPageSize {
		t.Fatalf("reopened: Valid=%v PageSize=%d", l.Valid(), l.PageSize())
	}
	if got := committedIDs(t, l); !sameTxs(got, [][]int{{1, 2}, {3}}) {
		t.Fatalf("Committed = %v, want [[1 2] [3]]", got)
	}
}

// Append says where each transaction's frames start, so pages can be read
// back from the log later.
func TestAppendReturnsOffsets(t *testing.T) {
	l := openLog(t, crashfs.New(), "db.wal", false)
	mustReset(t, l, false)
	first, err := l.Append(frames(1, 2))
	if err != nil {
		t.Fatal(err)
	}
	second, err := l.Append(frames(3))
	if err != nil {
		t.Fatal(err)
	}
	if first != HeaderSize || second != int64(HeaderSize+2*l.FrameSize()) {
		t.Fatalf("offsets %d and %d, want %d and %d", first, second, HeaderSize, HeaderSize+2*l.FrameSize())
	}
	for i, off := range []int64{first, first + int64(l.FrameSize()), second} {
		p, err := l.ReadPage(off)
		if err != nil {
			t.Fatalf("ReadPage(%d): %v", off, err)
		}
		if !bytes.Equal(p, frames(i + 1)[0].Data) {
			t.Fatalf("ReadPage(%d) does not hold page %d", off, i+1)
		}
	}
	if _, err := l.ReadPage(l.Size()); err == nil {
		t.Fatal("ReadPage past the end of the log succeeded")
	}
}

func TestTornTailDropsLastTransaction(t *testing.T) {
	fs, b := logWith(t, []int{1, 2}, []int{3})
	fs.WriteFile("db.wal", b[:HeaderSize+2*frameSize+frameSize/2])
	if got := committedIDs(t, openLog(t, fs, "db.wal", false)); !sameTxs(got, [][]int{{1, 2}}) {
		t.Fatalf("Committed = %v, want [[1 2]]", got)
	}
}

func TestMissingCommitFrameDropsTransaction(t *testing.T) {
	fs, b := logWith(t, []int{1, 2}, []int{3, 4})
	fs.WriteFile("db.wal", b[:HeaderSize+3*frameSize])
	if got := committedIDs(t, openLog(t, fs, "db.wal", false)); !sameTxs(got, [][]int{{1, 2}}) {
		t.Fatalf("Committed = %v, want [[1 2]]", got)
	}
}

func TestCorruptFrameStopsScan(t *testing.T) {
	fs, b := logWith(t, []int{1}, []int{2})
	b[HeaderSize+FrameHeaderSize+10] ^= 0xFF
	fs.WriteFile("db.wal", b)
	if got := committedIDs(t, openLog(t, fs, "db.wal", false)); len(got) != 0 {
		t.Fatalf("Committed = %v, want none: scanning must stop at the damaged frame", got)
	}
}

func TestResetClearsAndChangesSalt(t *testing.T) {
	fs, before := logWith(t, []int{1})
	oldFrame := append([]byte(nil), before[HeaderSize:HeaderSize+frameSize]...)

	l := openLog(t, fs, "db.wal", false)
	mustReset(t, l, false)
	if l.Size() != HeaderSize {
		t.Fatalf("Size after Reset = %d, want %d", l.Size(), HeaderSize)
	}
	if got := committedIDs(t, l); len(got) != 0 {
		t.Fatalf("Committed after Reset = %v, want none", got)
	}
	after, _ := fs.ReadFile("db.wal")
	if bytes.Equal(before[16:24], after[16:24]) {
		t.Fatal("Reset kept the old salt")
	}

	// A frame left over from the previous generation must not be accepted.
	fs.WriteFile("db.wal", append(after[:HeaderSize:HeaderSize], oldFrame...))
	if got := committedIDs(t, openLog(t, fs, "db.wal", false)); len(got) != 0 {
		t.Fatalf("a stale frame from before the reset was accepted: %v", got)
	}
}

func TestFreshFlagRoundTrip(t *testing.T) {
	fs := crashfs.New()
	l := openLog(t, fs, "db.wal", false)
	mustReset(t, l, true)
	if !openLog(t, fs, "db.wal", false).Fresh() {
		t.Fatal("fresh flag lost")
	}
	mustReset(t, l, false)
	if openLog(t, fs, "db.wal", false).Fresh() {
		t.Fatal("fresh flag stuck after a reset without it")
	}
}

func TestCorruptHeaderIsEmptyLog(t *testing.T) {
	fs, b := logWith(t, []int{1})
	b[8] ^= 0xFF
	fs.WriteFile("db.wal", b)
	l := openLog(t, fs, "db.wal", false)
	if l.Valid() {
		t.Fatal("a damaged header was accepted")
	}
	if got := committedIDs(t, l); len(got) != 0 {
		t.Fatalf("Committed = %v, want none", got)
	}
}

func TestAppendBeforeResetFails(t *testing.T) {
	fs, _ := logWith(t, []int{1})
	l := openLog(t, fs, "db.wal", false)
	if _, err := l.Append(frames(2)); err == nil {
		t.Fatal("Append before Reset in this session should fail")
	}
}

func TestAppendIsDurable(t *testing.T) {
	for _, noSync := range []bool{false, true} {
		fs := crashfs.New()
		l := openLog(t, fs, "db.wal", noSync)
		fs.SyncDir(".")
		mustReset(t, l, false)
		mustAppend(t, l, 1)
		got := committedIDs(t, openLog(t, fs.Restart(crashfs.Model{Unsynced: crashfs.LoseUnsynced}), "db.wal", false))
		if !noSync && !sameTxs(got, [][]int{{1}}) {
			t.Fatalf("synced Append lost after power loss: %v", got)
		}
		if noSync && len(got) != 0 {
			t.Fatalf("NoSync log kept unsynced data through a power loss: %v", got)
		}
	}
}

func TestResetIsDurable(t *testing.T) {
	fs, _ := logWith(t, []int{1})
	fs.SyncDir(".")
	l := openLog(t, fs, "db.wal", false)
	mustReset(t, l, false)
	r := openLog(t, fs.Restart(crashfs.Model{Unsynced: crashfs.LoseUnsynced}), "db.wal", false)
	if !r.Valid() {
		t.Fatal("header lost after a synced Reset")
	}
	if got := committedIDs(t, r); len(got) != 0 {
		t.Fatalf("frames from before the reset came back: %v", got)
	}
}
