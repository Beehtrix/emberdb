// Package wal is a write-ahead log of full page images.
//
// The log is a header followed by frames. Each frame holds one page image; the
// last frame of a transaction carries the commit flag, and a transaction
// counts only once its commit frame is in the log intact. Every frame carries
// the header's salt and a checksum, so a torn write at the tail, a damaged
// frame, or a frame left over from before the last reset ends the log there.
// The log knows nothing about what the pages mean.
package wal

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"

	"github.com/retgere5/emberdb/pkg/pager"
	"github.com/retgere5/emberdb/pkg/vfs"
)

// Sizes of the on-disk structures.
const (
	HeaderSize      = 32
	FrameHeaderSize = 24
)

// Header layout: magic(4) version(4) pageSize(4) flags(4) salt(8) checksum(4) unused(4).
// Frame layout:  pageID(4) flags(4) salt(8) checksum(4) unused(4), then the page.
const (
	magic      = 0xE3B0DB57
	version    = 1
	flagFresh  = 1 // header: the log started from an empty database file
	flagCommit = 1 // frame: last frame of a transaction
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// randUint64 picks a salt when the previous one is unknown. Tests may replace it.
var randUint64 = func() (uint64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b[:]), nil
}

// Frame is one page image.
type Frame struct {
	PageID pager.PageID
	Data   pager.Page
}

// Log is an open write-ahead log file.
type Log struct {
	f        vfs.File
	noSync   bool
	valid    bool // the header is intact
	pageSize int
	fresh    bool
	salt     uint64
	ready    bool  // Reset has run in this session, so Append may write
	end      int64 // offset where the next frame goes
}

// Open reads the header of f. An empty, short or damaged header gives an
// empty log rather than an error. With noSync the log never calls Sync, which
// gives up durability across power loss.
func Open(f vfs.File, noSync bool) (*Log, error) {
	l := &Log{f: f, noSync: noSync}
	size, err := f.Size()
	if err != nil {
		return nil, err
	}
	l.end = size
	h := make([]byte, HeaderSize)
	n, err := f.ReadAt(h, 0)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if n == HeaderSize {
		l.parseHeader(h)
	}
	return l, nil
}

func (l *Log) parseHeader(h []byte) {
	if binary.LittleEndian.Uint32(h[0:]) != magic || binary.LittleEndian.Uint32(h[4:]) != version {
		return
	}
	if crc32.Checksum(h[:24], crcTable) != binary.LittleEndian.Uint32(h[24:]) {
		return
	}
	pageSize := int(binary.LittleEndian.Uint32(h[8:]))
	if pageSize < 64 {
		return
	}
	l.valid = true
	l.pageSize = pageSize
	l.fresh = binary.LittleEndian.Uint32(h[12:])&flagFresh != 0
	l.salt = binary.LittleEndian.Uint64(h[16:])
}

// Valid reports whether the log has an intact header.
func (l *Log) Valid() bool { return l.valid }

// PageSize returns the page size in the header, or 0 when the header is not valid.
func (l *Log) PageSize() int {
	if !l.valid {
		return 0
	}
	return l.pageSize
}

// Fresh reports whether the log started from an empty database file, which
// means it holds the whole database.
func (l *Log) Fresh() bool { return l.valid && l.fresh }

// Size returns the length of the log in bytes.
func (l *Log) Size() int64 { return l.end }

// FrameSize returns the length of one frame: its header and a page.
func (l *Log) FrameSize() int { return FrameHeaderSize + l.pageSize }

// ReadPage returns the page image of the frame that starts at off. Append
// returns the offset of a transaction's first frame; the others follow it,
// FrameSize bytes apart.
func (l *Log) ReadPage(off int64) (pager.Page, error) {
	p := make(pager.Page, l.pageSize)
	n, err := l.f.ReadAt(p, off+FrameHeaderSize)
	if n < len(p) {
		if err == nil || err == io.EOF {
			err = fmt.Errorf("wal: no frame at offset %d", off)
		}
		return nil, err
	}
	return p, nil
}

// Committed returns the frames of every complete transaction, in log order.
// Scanning stops at the first frame that is short, damaged, or has another
// salt; a transaction without its commit frame is left out.
func (l *Log) Committed() ([][]Frame, error) {
	if !l.valid {
		return nil, nil
	}
	frameSize := FrameHeaderSize + l.pageSize
	buf := make([]byte, frameSize)
	var done [][]Frame
	var tx []Frame
	for off := int64(HeaderSize); ; off += int64(frameSize) {
		n, err := l.f.ReadAt(buf, off)
		if n < frameSize {
			if err != nil && err != io.EOF {
				return nil, err
			}
			break
		}
		frame, commit, ok := l.parseFrame(buf)
		if !ok {
			break
		}
		tx = append(tx, frame)
		if commit {
			done = append(done, tx)
			tx = nil
		}
	}
	return done, nil
}

func (l *Log) parseFrame(b []byte) (frame Frame, commit, ok bool) {
	if binary.LittleEndian.Uint64(b[8:]) != l.salt {
		return Frame{}, false, false
	}
	if frameChecksum(b) != binary.LittleEndian.Uint32(b[16:]) {
		return Frame{}, false, false
	}
	frame = Frame{
		PageID: pager.PageID(binary.LittleEndian.Uint32(b[0:])),
		Data:   append(pager.Page(nil), b[FrameHeaderSize:]...),
	}
	return frame, binary.LittleEndian.Uint32(b[4:])&flagCommit != 0, true
}

// frameChecksum covers the frame header before the checksum field and the page.
func frameChecksum(b []byte) uint32 {
	sum := crc32.Checksum(b[:16], crcTable)
	return crc32.Update(sum, crcTable, b[FrameHeaderSize:])
}

// Reset empties the log and writes a new header with a new salt, then syncs.
// fresh records that the database file is empty at this point.
func (l *Log) Reset(pageSize int, fresh bool) error {
	salt, err := l.nextSalt()
	if err != nil {
		return err
	}
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	h := make([]byte, HeaderSize)
	binary.LittleEndian.PutUint32(h[0:], magic)
	binary.LittleEndian.PutUint32(h[4:], version)
	binary.LittleEndian.PutUint32(h[8:], uint32(pageSize))
	if fresh {
		binary.LittleEndian.PutUint32(h[12:], flagFresh)
	}
	binary.LittleEndian.PutUint64(h[16:], salt)
	binary.LittleEndian.PutUint32(h[24:], crc32.Checksum(h[:24], crcTable))
	if _, err := l.f.WriteAt(h, 0); err != nil {
		return err
	}
	if err := l.sync(); err != nil {
		return err
	}
	l.valid, l.pageSize, l.fresh, l.salt = true, pageSize, fresh, salt
	l.ready, l.end = true, HeaderSize
	return nil
}

// nextSalt returns a salt that differs from the current header's.
func (l *Log) nextSalt() (uint64, error) {
	if l.valid {
		return l.salt + 1, nil
	}
	return randUint64()
}

// Append writes the frames of one transaction, marks the last one as the
// commit frame, and syncs. The transaction is durable once Append returns
// nil. It returns the offset of the first frame.
func (l *Log) Append(frames []Frame) (int64, error) {
	if !l.ready {
		return 0, errors.New("wal: append before reset")
	}
	if len(frames) == 0 {
		return 0, errors.New("wal: empty transaction")
	}
	frameSize := l.FrameSize()
	buf := make([]byte, len(frames)*frameSize)
	for i, fr := range frames {
		if len(fr.Data) != l.pageSize {
			return 0, fmt.Errorf("wal: page %d has %d bytes, want %d", fr.PageID, len(fr.Data), l.pageSize)
		}
		b := buf[i*frameSize : (i+1)*frameSize]
		binary.LittleEndian.PutUint32(b[0:], uint32(fr.PageID))
		if i == len(frames)-1 {
			binary.LittleEndian.PutUint32(b[4:], flagCommit)
		}
		binary.LittleEndian.PutUint64(b[8:], l.salt)
		copy(b[FrameHeaderSize:], fr.Data)
		binary.LittleEndian.PutUint32(b[16:], frameChecksum(b))
	}
	first := l.end
	if _, err := l.f.WriteAt(buf, first); err != nil {
		return 0, err
	}
	if err := l.sync(); err != nil {
		return 0, err
	}
	l.end += int64(len(buf))
	return first, nil
}

func (l *Log) sync() error {
	if l.noSync {
		return nil
	}
	return l.f.Sync()
}

// Close closes the log file.
func (l *Log) Close() error { return l.f.Close() }
