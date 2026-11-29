# emberdb

[![CI](https://github.com/retgere5/emberdb/actions/workflows/ci.yml/badge.svg)](https://github.com/retgere5/emberdb/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/retgere5/emberdb.svg)](https://pkg.go.dev/github.com/retgere5/emberdb)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A crash-safe embedded database, written from scratch in Go and built to be
read as much as run. A B+tree in a single file, a write-ahead log,
transactions, and a test suite that crashes the database at every single file
operation to prove that recovery works. On top of it sits a hand-written SQL
parser; running SQL against the store is the next phase. No dependencies
outside the standard library.

![A writer process is killed three times; each time recovery keeps every acknowledged transfer and the money still adds up.](docs/crashdemo.svg)

## How it works

Each phase comes with an article that walks through the code:

1. [Pages and a B+tree](docs/01-storage.md): the file format, search, splits
   and deletes, and a split bug that hid for months.
2. [Surviving a crash](docs/02-durability.md): the write-ahead log, commit and
   recovery, what to do when fsync fails, and the crash simulator that tests
   all of it.
3. [From SQL text to a tree](docs/03-sql.md): a hand-written lexer and parser,
   precedence climbing, error messages that point at the problem, and a fuzzer
   that checks every parsed statement prints back to itself.

## Use it

    go get github.com/retgere5/emberdb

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

## What works today

- Transactions: `Begin`, any number of `Put`, `Get`, `Delete` and `Scan`, then
  `Commit` or `Rollback`
- Crash safety: a write-ahead log of full page images, synced on every commit
- Recovery on open: committed transactions that had not fully reached the
  database file are written there again
- Checkpoints that keep the log small, and a free list that reuses the pages
  deletes give back
- Files written by phase one open as they are
- A SQL parser in `pkg/sql` for `CREATE TABLE`, `DROP TABLE`, `INSERT`,
  `SELECT`, `UPDATE`, `DELETE` and transactions, with `?` placeholders; the
  statements are parsed but not run yet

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
1,219 crash points under five power-loss models, reopens the database, and
requires that it passes an integrity check, has no leaked pages, and holds
exactly the last committed state (or the commit that was in flight). It also
crashes a second time in the middle of recovery.

The second runs a real writer process and kills it at random moments. The demo
at the top of this page does the same:

    go run ./cmd/crashdemo

It moves money between ten bank accounts, one transaction per transfer, kills
the writer, reopens the database, and checks that every acknowledged transfer
is there and that the money still adds up. A kill can land after a transfer
reached the log but before the writer reported it, so recovery may find one
more transfer than was acknowledged.

## Roadmap

- [x] Phase 1: pager and B+tree
- [x] Phase 2: write-ahead log, transactions and crash recovery
- [x] Phase 3: SQL frontend (lexer, parser, syntax tree)
- [ ] Phase 4: query planner and executor (`CREATE TABLE`, `INSERT`, `SELECT ... WHERE`, `DELETE`)
- [ ] Phase 5: concurrent transactions with MVCC
- [ ] Phase 6: SQL injection seen from the parser, parameterized queries, isolation

## Deliberately out of scope (for now)

- No server; this is embedded, like SQLite
- SQL is parsed but not executed yet; that is the next phase
- No concurrent transactions or snapshot reads; those come with MVCC
- The file never shrinks: freed pages are reused, not returned
- No overflow pages: a key and value together can take up to a third of a page
- No query optimizer, no joins, no rich types

## Contributing

Bug reports, questions and pull requests are welcome. Issues labelled
[good first issue](https://github.com/retgere5/emberdb/labels/good%20first%20issue)
are a good place to start, and [CONTRIBUTING.md](CONTRIBUTING.md) explains how
to run the tests and what a change needs.

## Layout

    pkg/vfs            file system interface the storage layers run on
    pkg/pager          fixed-size page I/O over a file
    pkg/btree          B+tree: nodes, split, delete/merge, scan, invariant checks
    pkg/wal            write-ahead log of full page images
    pkg/db             transactions, commit, checkpoints, recovery
    pkg/sql            SQL lexer, parser and syntax tree
    internal/crashfs   in-memory file system that simulates crashes, for tests
    internal/bank      bank transfer workload for the kill test and the demo
    cmd/crashdemo      kill-and-recover demo
    docs               one article per phase

## Running the tests

    go test ./... -race

## License

MIT, see [LICENSE](LICENSE).
