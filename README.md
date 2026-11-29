# emberdb

An embedded relational database written from scratch in Go, built to be read as
much as run. Each layer (the pager, the B+tree, the write-ahead log, the SQL
frontend) is small enough to hold in your head and comes with the tests that
pin its behaviour down.

This is phase two: durability. On top of the phase one storage engine, a
page-based file with a B+tree, emberdb now has transactions and a write-ahead
log. Kill the process or lose power at any moment, and the next open finds
every committed transaction and nothing of the ones that were not.

## What works today

- Transactions: `Begin`, any number of `Put`, `Get`, `Delete` and `Scan`, then
  `Commit` or `Rollback`
- Crash safety: a write-ahead log of full page images, synced on every commit
- Recovery on open: committed transactions that had not fully reached the
  database file are written there again
- Checkpoints that keep the log small, and a free list that reuses the pages
  deletes give back
- Files written by phase one open as they are

The API lives in `pkg/db`:

    d, err := db.Open("bank.db", nil)
    if err != nil {
        log.Fatal(err)
    }
    defer d.Close()

    // Both writes land together, or neither does.
    err = d.Update(func(tx *db.Tx) error {
        if err := tx.Put([]byte("alice"), []byte("90")); err != nil {
            return err
        }
        return tx.Put([]byte("bob"), []byte("110"))
    })

    balance, found, err := d.Get([]byte("alice"))

## Guarantees and assumptions

- When `Commit` returns nil, the transaction survives a crash or a power loss.
- A crash never leaves part of a transaction behind.
- When `Commit` returns an error, the outcome is unknown until the database is
  reopened. After an I/O error the handle stops working (`ErrFailed`): close
  it and open the database again, which runs recovery. A failed fsync is never
  retried.
- All of this relies on fsync reaching stable storage. Some disks report
  writes as done while they are still in a volatile cache; no database can be
  crash-safe on those.
- On Windows a directory cannot be synced, so emberdb relies on NTFS to make a
  new file's directory entry durable when the file itself is flushed.
- One process at a time, and one goroutine per `DB`. Only one transaction can
  be open at a time, and its changes are kept in memory until `Commit`.
- `Options.NoSync` skips fsync. It is meant for tests and benchmarks and gives
  no guarantee across a power loss.
- The log lives next to the database as `<name>.wal`. Do not delete it after a
  crash, and do not mix the files of different databases.

## How it is tested

Besides the unit tests of each layer, two tests go after the durability claim
directly.

The first runs workloads of random transactions on an in-memory file system
that can simulate a power loss at any file operation: writes that were not
synced are lost, kept, or torn, and a new file vanishes unless its directory
was synced. The test crashes the workload at every single operation in turn,
reopens the database, and requires that it passes an integrity check, has no
leaked pages, and holds exactly the last committed state (or the commit that
was in flight). It also crashes a second time in the middle of recovery.

The second runs a real writer process and kills it at random moments.

## See it

    go run ./cmd/crashdemo

The demo moves money between ten bank accounts, one transaction per transfer.
It kills the writer at a random moment, reopens the database, and checks that
every acknowledged transfer is there and that the money still adds up:

    round 1: killed after 812 commits -> recovered 812, check ok, total 10000 ok
    round 2: killed after 1329 commits -> recovered 1330, check ok, total 10000 ok

A kill can land after a transfer reached the log but before the writer
reported it, so recovery may find one more transfer than was acknowledged.

## Deliberately out of scope (for now)

- No server; this is embedded, like SQLite
- No SQL yet; that is a later phase
- No concurrent transactions or snapshot reads; those come with MVCC
- The file never shrinks: freed pages are reused, not returned
- No query optimizer, no joins, no rich types

## Layout

    pkg/vfs            file system interface the storage layers run on
    pkg/pager          fixed-size page I/O over a file
    pkg/btree          B+tree: nodes, split, delete/merge, scan, invariant checks
    pkg/wal            write-ahead log of full page images
    pkg/db             transactions, commit, checkpoints, recovery
    internal/crashfs   in-memory file system that simulates crashes, for tests
    internal/bank      bank transfer workload for the kill test and the demo
    cmd/crashdemo      kill-and-recover demo

## Running the tests

    go test ./... -race

## Status

Phase 2 of a staged build. Each phase is documented as it lands.

## License

MIT, see [LICENSE](LICENSE).
