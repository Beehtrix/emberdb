# emberdb, part 2: surviving a crash

[Part 1](01-storage.md) ended with a problem. A single insert or delete in the
B+tree can rewrite several pages: a leaf, its sibling, their parent, maybe the
root. If the process dies, or the power goes out, after some of those writes
and before the rest, the file holds half a change and the tree is broken.

This part fixes that. emberdb gets transactions and a write-ahead log, and it
makes one promise: when `Commit` returns nil, the transaction survives a crash
or a power loss, and a crash never leaves part of a transaction behind. Most of
the work turned out to be not the code that keeps this promise but the tests
that try to break it.

The code is in `pkg/wal` (the log), `pkg/db` (transactions, commit and
recovery) and `internal/crashfs` (a file system that simulates crashes, for the
tests).

## What a crash can do

There are two kinds of crash, and they lose different things.

When a process is killed, the data it wrote is still in the operating system's
page cache. The kernel writes it to disk later, as if nothing had happened. A
kill loses only what the process had not yet handed to the kernel.

A power loss is worse. Everything in the page cache that had not reached the
disk is gone, and the disk does not lose it neatly. Writes can reach the disk
in a different order than they were made, and a write that was in progress can
land partly, leaving a page that is half old and half new. A file created a
moment earlier can vanish altogether, because its directory entry never reached
the disk.

The one tool a program has against all of this is `fsync`. When `fsync` on a
file returns, the file's data is on stable storage. Everything else is
negotiable. So the design question is: which writes have to be synced, in which
order, so that every possible crash leaves something we can recover from?

## Transactions in memory

The first piece is simple. A transaction never writes to the files before it
commits. Its B+tree runs on a page store that keeps every changed page in a map:

```go
type txPages struct {
	db        *DB
	seq       uint64 // the snapshot it reads, see part 5
	dirty     map[pager.PageID]pager.Page
	pageCount int
	freeHead  pager.PageID
}
```

Reads look in the map first and fall back to the committed database. Writes go
into the map. The tree from part 1 has no idea this is happening; it just sees
a `PageStore`. Rolling back means throwing the map away, and since nothing has
reached the files, there is nothing to undo.

The cost is that a transaction has to fit in memory, and there is only one
writer at a time. [Part 5](05-concurrency.md) lets any number of readers run
alongside it.

## Choosing a log

Committing means getting a set of dirty pages into the database file
atomically. There are three classic ways to do that:

- **A rollback journal.** Copy the old version of every page you are about to
  change into a separate file, sync it, then overwrite the pages in place. After
  a crash, copy the old versions back. This was SQLite's original design.
- **Copy-on-write.** Never overwrite a live page. Write new versions elsewhere,
  then switch one root pointer. LMDB and bbolt work this way. It needs no log at
  all, but every change copies the whole path from leaf to root, and freeing old
  pages safely takes careful bookkeeping.
- **A redo log.** Write the new version of every changed page to a log, sync
  the log, and only then touch the database file. After a crash, write the
  logged pages into the file again. This is SQLite's WAL mode and roughly what
  most server databases do.

emberdb uses a redo log of full page images. Logging whole pages, rather than
operations like "insert key k", makes recovery almost trivial. Replaying a page
image means writing it over whatever is in the file, and that is right whether
the old page is intact, missing, or torn in half. Replaying it twice gives the
same file as replaying it once, so a crash in the middle of recovery is harmless
too: the next start just does it again. The price is that every changed page is
written twice, once to the log and once to the file.

## The log format

The log is a file next to the database, named `<name>.wal`. It starts with a
32-byte header and then holds frames, one per page image:

```
header (32 bytes)
+-------+---------+----------+-------+------+----------+--------+
| magic | version | pageSize | flags | salt | checksum | unused |
|  4B   |   4B    |    4B    |  4B   |  8B  |    4B    |   4B   |
+-------+---------+----------+-------+------+----------+--------+

frame (24 bytes + one page)
+--------+-------+------+----------+--------+----------------------+
| pageID | flags | salt | checksum | unused | page image           |
|   4B   |  4B   |  8B  |    4B    |   4B   | pageSize bytes       |
+--------+-------+------+----------+--------+----------------------+
```

The layout is a simplified cousin of SQLite's WAL format, and each field earns
its place:

- The **commit flag** marks the last frame of a transaction. Frames without a
  commit frame after them belong to a transaction whose commit never finished,
  and recovery ignores them.
- The **checksum** is a CRC-32C over the frame header and the page. A frame that
  was torn by a power loss fails it, and the log ends there.
- The **salt** is a number in the header that every frame repeats. It starts
  out random, and every time the log is reset it is emptied and gets a new
  salt. If a power loss then brings back frames from before the reset, which
  can happen when the truncate had not reached the disk, those frames carry the
  old salt and are rejected.
  Without the salt, an old frame with a valid checksum would be replayed as if
  it were new.

Reading the log stops at the first frame that is short, damaged or carries the
wrong salt, and keeps only complete transactions:

```go
frame, commit, ok := l.parseFrame(buf)
if !ok {
	break
}
tx = append(tx, frame)
if commit {
	done = append(done, tx)
	tx = nil
}
```

## Commit, step by step

With the log in place, a commit runs in this order:

1. If the transaction changed the root of the tree or the head of the free list
   (more on that below), add a new meta page, page 0, to the dirty pages. The
   root pointer then changes in the same transaction as the nodes it points to.
2. Sort the dirty pages by page id.
3. Append them to the log as frames, with the commit flag on the last one, and
   `fsync` the log. **This is the moment the transaction becomes durable.**
4. Write the pages into the database file, without syncing.
5. If the log has grown past 4 MB (the default limit), checkpoint.

Step 4 looks reckless: the database file is changed and never synced. But it is
safe, because the log already holds every one of those pages. If the writes are
lost or torn, recovery writes them again.

[Part 5](05-concurrency.md) drops step 4. A commit now stops at the log, and
its pages reach the database file only at a checkpoint, which copies them out
of the log. That is what lets a reader keep the older versions of pages that
later commits changed. The rest of this page still holds: the log is synced
before a commit returns, and recovery replays it.

A checkpoint is what finally lets the log go. It syncs the database file, then
resets the log. The order matters. Resetting the log before the file is synced
would throw away the only durable copy of the latest transactions. A checkpoint
also runs on `Close`, so a cleanly closed database leaves an empty log.

The very first transaction of a new database goes through the same path.
Creating the meta page and an empty root leaf is an ordinary commit, so even
creation is crash-safe.

## Recovery

Every `Open` starts with recovery:

1. Read the committed transactions from the log.
2. Write their pages into the database file, in log order.
3. Sync the file and check its meta page.
4. Reset the log.

That is the whole algorithm. A crash at any point during it leaves the log
untouched, since the reset comes last, and the next `Open` starts over.

The details are in what can go wrong around it. If the meta page might be torn,
recovery must not trust the page size written in it, so while there are
transactions to replay it takes the page size from the log header instead. And
a log must not be replayed into a database it does not belong to. The header
has a "fresh" flag for this. It is set when the log started from an empty
database file, meaning the log holds the whole database. If the database file
is empty but the log is not fresh, the log only holds the latest changes of
some database, and replaying it would build a database out of fragments. Open
refuses with `ErrWALMismatch` instead.

## Files that vanish

One more thing is easy to forget. On Linux, creating a file and syncing it does
not make the file itself durable. The new name lives in the directory, and the
directory needs its own `fsync`. Without it, a power loss right after creating
a database can leave a log full of committed data and no file to replay it
into, or no log at all. emberdb syncs the directory whenever it creates either
file. On Windows it does not sync the directory and relies on NTFS, which
journals file system metadata.

## When fsync fails

In 2018 the PostgreSQL developers found out that they had been handling `fsync`
errors wrong for twenty years. On Linux, when writing dirty pages to disk
fails, the kernel can report the error once and then mark those pages clean. A
second `fsync` succeeds, and the data was never written. Retrying a failed
`fsync`, which is the obvious thing to do, can turn a loud error into silent
data loss.

emberdb never retries. Any I/O error puts the database handle into a failed
state, and every later call returns `ErrFailed`. The way out is to close the
handle and open the database again, which runs recovery from the log.

This also decides what `Commit`'s error means. If the error comes before the
log was synced, the transaction may or may not have reached the disk, and the
only way to find out is to reopen. If the log was synced and only writing the
pages into the database file failed (since part 5, in the checkpoint that a
commit can start), the transaction is durable, so `Commit` returns nil and
only the handle is marked failed.

## Reusing freed pages

Part 1's tree hands freed pages to its page store, and phase one simply leaked
them. Now they go on a free list. A free page holds a marker byte and the id of
the next free page, so the list is threaded through the free pages themselves,
and its head lives in the meta page. Allocating pops the head, freeing pushes a
page in front of it.

All of this happens inside the transaction's page store, so the free list is
crash-safe for free: its pages and its head are written in the same commit as
the tree changes that freed or used them. `DB.Check` walks the list, rejects a
cycle or a page past the end of the file, and makes sure no page is on the list
and in the tree at once.

The meta page gained two fields for this, the free list head and a format
version. Phase one files have zeros there, which read as version 0 with an
empty free list, so they open without any conversion.

## Trying to break it

The rules above are easy to state and easy to get subtly wrong, and the
failures happen only in crashes, which a normal test never has. So most of this
phase went into a test harness.

`internal/crashfs` is an in-memory file system that keeps two versions of every
file: what reads see right now, and what is durable, as of the last `fsync`.
Each write since the last sync is recorded, along with whether the file's
directory entry has been synced. A test runs code against it, picks one
operation as the crash point, and then asks for the file system as it would
look after a power loss. Five models decide what happens to writes that were
not synced:

- all of them are lost;
- all of them land, in order;
- all of them land, and the write in progress at the crash is torn;
- each one is lost, lands, or lands torn, at random;
- the same, plus a torn write at the crash.

A new file that was never covered by a directory sync disappears, unless the
model keeps it.

The main crash test runs a workload of 60 random transactions on 64-byte pages,
so the tree splits and merges constantly, with a checkpoint every 2 KB of log.
It first counts the file operations the workload makes: every write, truncate,
sync and directory sync. Then, for each of those operations in turn, it reruns
the workload from scratch, crashes at that operation, and recovers under each
of the five models. After every recovery the database must pass `Check`, must
have no leaked pages, and must hold exactly the state after the last commit
that returned nil, or the state of the commit that was in progress when the
crash hit. Four workloads give 888 crash points, so a single run recovers from
4,440 crashes. (Before part 5, when every commit also wrote the database file,
they gave 1,220.) A second test takes every fifth crash point, crashes again at
each operation of the recovery that follows, and checks that the recovery after
that still gets it right.

A harness like this is only worth something if it fails when the code is
wrong, so I broke the code on purpose. With replay turned off, the suite fails
at the earliest crash points. With the `fsync` of the log turned off, the same.

It also found a real bug. A new database is created by an ordinary commit, as
described above. When that commit reached the log but writing it into the
database file failed, `Commit` succeeded as designed and put the handle into
the failed state. But `Open` did not check, and handed back a database on
which every call failed. `Open` now reports the error, and the next `Open`
recovers the database from the log.

Simulated crashes are only as good as the simulation, so there is a test with
real ones too. It starts a writer process that moves money between ten bank
accounts, one transaction per transfer, and prints each transfer number after
its commit returns. The test kills the process at a random moment, reopens the
database, and checks two things: every transfer the writer reported is there,
and the money still adds up. You can watch it:

```
go run ./cmd/crashdemo
```

```
round 1: killed after 812 commits -> recovered 812, check ok, total 10000 ok
round 2: killed after 1329 commits -> recovered 1330, check ok, total 10000 ok
```

Recovery usually finds one transfer more than the writer reported. The writer
spends most of its time inside the log's `fsync`, so a kill usually lands there:
the frames are already in the page cache, which survives a kill, but the writer
never got to print the number. That transfer is committed as far as the disk is
concerned. This is also why the kill test cannot replace the simulated power
losses. A kill never loses the page cache, and a power loss does.

## What it does not do

- It trusts `fsync`. Some disks report writes as done while they are still in a
  volatile cache. No software can be crash-safe on such a disk.
- One process at a time. `Open` locks the database file, so a second `Open`,
  even from the same process, fails with `ErrLocked` instead of quietly losing
  commits.
- A transaction lives in memory until it commits, and only one can be open at a
  time.
- The file never shrinks. Freed pages are reused, but not given back.

Next comes SQL: a lexer, a parser and a query executor on top of this
key-value store, until `CREATE TABLE`, `INSERT` and `SELECT` work and survive
a crash just as well.
