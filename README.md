# emberdb

An embedded relational database written from scratch in Go, built to be read as
much as run. Each layer (the pager, the B+tree, the write-ahead log, the SQL
frontend) is small enough to hold in your head and comes with the tests that
pin its behaviour down.

This is phase one: the storage engine. It gives you a page-based file and a
B+tree over it with insert, search, ordered scan, and delete, including the
sibling borrow and node merge that most "build a database" tutorials stop short
of. Correctness is checked by a randomized test that replays thousands of
operations against an in-memory oracle and verifies the tree's invariants.

## What works today

- Fixed-size page storage on a single file (`pkg/pager`)
- A B+tree with `Insert`, `Search`, `Delete`, and ordered `Scan` (`pkg/btree`)
- Persistence across reopen (crash-safe durability arrives with the WAL, next phase)

## Deliberately out of scope (for now)

- No server; this is embedded, like SQLite
- No SQL yet; that is a later phase (this phase is the engine underneath)
- No query optimizer, no joins, no rich types
- Freed pages are not yet reclaimed (a merge leaves a dead page); a free list
  comes with the durability work

## Layout

    pkg/pager   fixed-size page I/O over a file
    pkg/btree   B+tree: nodes, split, delete/merge, scan, invariant checks

## Running the tests

    go test ./... -race

## Status

Phase 1 of a staged build. Each phase is documented as it lands.

## License

MIT, see [LICENSE](LICENSE).
