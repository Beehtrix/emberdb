package db

import (
	"fmt"
	"io"

	"github.com/retgere5/emberdb/pkg/vfs"
	"github.com/retgere5/emberdb/pkg/wal"
)

// recoverFiles brings the database file up to date with the log before the
// pager opens it, then resets the log for new transactions. It returns the
// page size and, for a non-empty file, the meta page.
//
// Every committed transaction still in the log is written to the database
// file again, in log order. Repeating this is harmless: the log holds full
// page images, so writing them twice gives the same file, and a crash in the
// middle of recovery just means the next open starts over. The log is reset
// only after the file has been synced and checked.
func recoverFiles(dbf vfs.File, log *wal.Log, o Options) (int, meta, error) {
	size, err := dbf.Size()
	if err != nil {
		return 0, meta{}, err
	}
	txs, err := log.Committed()
	if err != nil {
		return 0, meta{}, err
	}
	pageSize, err := choosePageSize(dbf, size, log, len(txs) > 0, o.PageSize)
	if err != nil {
		return 0, meta{}, err
	}
	if len(txs) > 0 {
		if err := checkOwnership(dbf, size, log, txs); err != nil {
			return 0, meta{}, err
		}
		for _, tx := range txs {
			for _, fr := range tx {
				if _, err := dbf.WriteAt(fr.Data, int64(fr.PageID)*int64(pageSize)); err != nil {
					return 0, meta{}, err
				}
			}
		}
		if !o.NoSync {
			if err := dbf.Sync(); err != nil {
				return 0, meta{}, err
			}
		}
		if size, err = dbf.Size(); err != nil {
			return 0, meta{}, err
		}
	}
	var m meta
	if size > 0 {
		if m, err = readMeta(dbf, pageSize, size); err != nil {
			return 0, meta{}, err
		}
	}
	if err := log.Reset(pageSize, size == 0); err != nil {
		return 0, meta{}, err
	}
	return pageSize, m, nil
}

// checkOwnership refuses a log that cannot belong to this database file. A
// log that does not start from an empty file only holds the latest changes,
// so writing it into an empty file would build a database out of fragments.
// A log without a meta page frame must use the file's page size.
func checkOwnership(dbf vfs.File, size int64, log *wal.Log, txs [][]wal.Frame) error {
	if size == 0 {
		if !log.Fresh() {
			return fmt.Errorf("%w: the database file is empty but the log was written for an existing database", ErrWALMismatch)
		}
		return nil
	}
	for _, tx := range txs {
		for _, fr := range tx {
			if fr.PageID == 0 {
				// The log rewrites the meta page, which may be torn right now.
				return nil
			}
		}
	}
	b := make([]byte, metaSize)
	n, err := dbf.ReadAt(b, 0)
	if err != nil && err != io.EOF {
		return err
	}
	if n < metaSize {
		return nil // no meta page to compare with; the checks after replay decide
	}
	if m, err := decodeMeta(b); err == nil && m.pageSize != log.PageSize() {
		return fmt.Errorf("%w: the log uses page size %d but the database file uses %d", ErrWALMismatch, log.PageSize(), m.pageSize)
	}
	return nil
}
