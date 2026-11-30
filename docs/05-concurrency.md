# emberdb, part 5: readers that never wait

[Part 4](04-executor.md) ended with emberdb running SQL for one goroutine at a
time. That is a real limit for an embedded database. A web server that keeps
one handle open wants to answer many requests at once, and most of those
requests only read.

This part lets any number of goroutines share a database. A read sees the
database as the last commit before it began left it, however many commits
happen while it runs, and it never waits for a writer. Writers still take
turns. The surprise was how little new machinery that needed. The write-ahead
log from [part 2](02-durability.md) already kept the old versions of pages
around; the work was in deciding who may read which version, and when an old
one can go.

The code is in `pkg/db` (`versions.go`, `snapshot.go`, and the locking in
`db.go` and `tx.go`) and in `conn.go` for SQL.

## A reader in the middle of a commit

Since part 2, a commit has gone like this: append the changed pages to the
log, sync it, then write the same pages into the database file in place. With
one goroutine that is fine. With a reader running at the same time, it is not.

Take the bank workload from the crash tests. Money moves between accounts, one
transfer per transaction, so the books always add up. A transfer changes two
leaves, and maybe their parent. A reader adding up the balances walks the tree
while the commit writes those pages into the file. If it reads the account
that paid after the write and the account that was paid before it, the books
come out short by the amount in flight. Nothing was lost; the reader saw half
a commit.

The usual fix is a lock that readers share and the writer takes alone. It
works, and it means every read waits for the commit in progress, while a long
report holds off every writer. I wanted readers that never wait at all.

## The old pages are already in the log

Look at what the log holds. Every commit appends full images of the pages it
changed, and until a checkpoint, the database file still has the version from
before. So for every page a commit touches, two versions already exist: the
old one in the file and the new one in the log.

That suggests the design, which is also how SQLite's WAL mode works. A commit
stops at the log and no longer writes the database file. A reader decides
which version to use by remembering where it started: its snapshot is just
the number of the last commit before it began. To read a page, it takes the
newest image in the log that this commit or an earlier one wrote, and if there
is none, the page in the file.

## The version index

The log is a file of frames, and scanning it for the right image on every read
would be slow. So the database keeps an index in memory: for each page that
has images in the log, which commits wrote them and where each frame starts.

```go
type versionIndex map[pager.PageID][]version

type version struct {
	seq uint64 // the commit that wrote this image of the page
	off int64  // where its frame starts in the log
}
```

Commits add versions in increasing order, so finding the image for a snapshot
is a short walk back from the end of a page's list. Every page read in the
database goes through one function:

```go
func (d *DB) readPage(id pager.PageID, seq uint64) (pager.Page, error) {
	d.idx.RLock()
	defer d.idx.RUnlock()
	if err := d.usable(); err != nil {
		return nil, err
	}
	if off, ok := d.versions.lookup(id, seq); ok {
		return d.log.ReadPage(off)
	}
	return d.pager.ReadPage(id)
}
```

A read transaction's B+tree runs on a page store that calls it with the
transaction's snapshot. A write transaction looks at its own dirty pages first
and then calls it with the commit it started from. The tree from part 1 still
has no idea any of this is going on.

The index lives only in memory and does not need to survive a crash. After
one, recovery copies every committed transaction from the log into the file,
exactly as before, and the log starts empty.

## Publishing a commit

A commit appends its frames and syncs the log, just as in part 2. Then it
tells the rest of the database, in this order:

```go
seq := tx.snap.seq + 1
d.idx.Lock()
for i, fr := range frames {
	d.versions.add(seq, fr.PageID, first+int64(i*d.log.FrameSize()))
}
d.idx.Unlock()
d.mu.Lock()
d.latest = snapshot{seq: seq, root: root, freeHead: s.freeHead, pageCount: s.pageCount}
d.mu.Unlock()
```

The order is the whole point. A transaction that begins once `latest` has
changed uses commit `seq` as its snapshot, so every page that commit wrote has
to be in the index by then. The other way round, a reader could take snapshot
`seq`, look for a page the commit changed, find nothing, and read the old
version from the file. Readers that began earlier keep their smaller snapshot,
and the new versions do not exist for them.

## Checkpoints wait for the oldest reader

The log cannot grow forever. A checkpoint used to sync the file and reset the
log, because the file already had every page. Now it has to copy the pages
over first, and it can no longer copy all of them.

Suppose a reader is at commit 7, and page 12 has an image only from commit 9.
The reader finds nothing for page 12 in the log that it may use, so it reads
the page from the file, and it must find the old version there. Copying the
image from commit 9 into the file would hand it the future. So a checkpoint
copies, for every page, the newest image up to the snapshot of the oldest open
reader, and nothing past it:

```go
target := d.oldestReader()
images := d.versions.newestUpTo(target)
for _, img := range images {
	p, err := d.log.ReadPage(img.off)
	...
	if err := d.pager.WritePage(img.id, p); err != nil {
		return err
	}
}
...
d.versions.dropUpTo(target)
if target == latest && d.log.Size() > wal.HeaderSize {
	return d.log.Reset(d.pageSize, false)
}
```

Every reader has a snapshot at least as new as the target, so the version the
checkpoint writes into the file is one that every reader may see. While the
copying runs, readers still find that version in the log. Once it is done and
the copied images leave the index, they find it in the file instead. When the
copies reach the latest commit, which happens once no older reader is left,
the file holds the whole database and the log starts over.

This has a cost that SQLite users will recognize. A read transaction that
stays open holds the checkpoint back, and the log grows until it ends. emberdb
does not fight that, and the README says so.

One thing needed no change at all: the free list. A page that commit 8 frees
and commit 10 reuses gets a new image in commit 10, and a reader at commit 7
still finds the old content, in the log or in the file. Copy-on-write
databases like bbolt and LMDB have to keep freed pages away from new writers
until every reader that could still see them is gone. Here the log does that
by itself. A test
deletes most of a table under an open reader, refills it until the freed pages
are reused, and checks that the reader's scan has not changed.

## One writer at a time

Readers never wait. Writers do: one write transaction is open at a time, and
`Begin` waits for the open one to end. The reason is the versions themselves.
Two writers starting from the same snapshot could both change the same page,
and there is no way to merge two images of one page. Running writers side by
side would mean versioning rows instead of pages, which is a different
database.

Waiting forever has a nasty failure mode, though. A goroutine that holds a
write transaction and calls `Put` on the side would wait for itself. So the
writer role is a channel with room for one token, and `Begin` gives up after
a timeout, five seconds unless the options say otherwise:

```go
select {
case d.wlock <- struct{}{}:
	return nil
case <-d.closing:
	return ErrClosed
case <-timeout:
	return ErrBusy
}
```

A read transaction can become a writer with `Upgrade`. It waits for the role
like `Begin` does, then checks one thing: whether anyone committed after its
snapshot. If someone did, what it read may be out of date, and writing now
could undo that other commit's work without noticing. So `Upgrade` fails with
`ErrConflict`, and the caller rolls back and tries again.

That check is what makes every transaction behave as if it ran alone. A write
transaction holds the role from its first write to its commit, and when it
starts writing, its snapshot is the latest commit: everything it read is still
current, and nobody else can commit until it is done. A read transaction sees
a prefix of the commits, as if it ran right after the last one. Together that
is serializable isolation, the strongest kind, at the price of a retry now and
then.

## Four locks

Making all this safe for goroutines took four locks, always taken in the same
order:

- The writer role, held from `Begin` to `Commit` or `Rollback`.
- `walWrite`, so that one commit, checkpoint or `Close` writes the files at a
  time.
- `idx`, a read-write lock around the version index. A reader holds it while
  it reads a frame, so the log cannot start over under it. The only exclusive
  users are a commit adding its versions and a checkpoint dropping them or
  resetting the log.
- `mu`, for the latest snapshot, the count of readers on each snapshot, and
  the closed and failed flags.

A checkpoint never needs the writer role, so it runs fine while a write
transaction is open. `Close` marks the database closed, which wakes everyone
waiting in `Begin`. It then waits for a commit in progress, and for page reads
in flight, by taking `idx` once. After that, any read finds the database
closed, so the final checkpoint can copy everything without caring about
snapshots.

## Sessions in SQL

Up to part 4, `BEGIN` was a statement on the `DB` handle. With goroutines
sharing that handle, one goroutine's `BEGIN` would drag everyone else's
statements into its transaction. So transactions moved onto a `Conn`, a
session that each goroutine opens for itself:

```go
c := d.Conn()
defer c.Close()
for {
	if _, err := c.Exec("BEGIN"); err != nil {
		return err
	}
	_, err := c.Exec("UPDATE accounts SET balance = balance - ? WHERE id = ?", amount, from)
	if errors.Is(err, emberdb.ErrConflict) {
		c.Exec("ROLLBACK")
		continue
	}
	...
}
```

`BEGIN` starts a read transaction, and the first statement that writes
upgrades it. Statements run on the `DB` itself are still transactions of their
own: a SELECT reads a snapshot without waiting, and an INSERT, UPDATE or
DELETE waits for its turn. `DB.Exec("BEGIN")` now fails with a message that
points to `Conn`.

## Testing it

The test I trust most is the obvious one. Four goroutines move money between
ten accounts, 250 transfers each, while four others keep adding up the books
in read transactions, twice in each, and another runs checkpoints in a loop.
Every snapshot must add up to the same total, and the two passes in one
transaction must agree account by account. On Linux, CI runs every test under
Go's race detector, which reports any two accesses to shared memory that no
lock puts in order.

The SQL version does the same through four `Conn`s with the retry loop above,
fighting over five rows. The 200 transfers run into hundreds of conflicts
between them, every one is retried, and the total never moves.

The crash tests from part 2 run as before, and once more with a reader that
holds a snapshot from the tenth transaction to the fortieth, so that the
checkpoints in between stop short and the log grows. That adds 725 crash
points under five power-loss models, and every one recovers to exactly the
last acknowledged commit. Recovery itself did not change, because the log
still holds every committed page.

`Close` gets a test of its own: three goroutines commit as fast as they can
while the main one closes the database. Every commit that returned nil must
be there after reopening, and the others must have failed with `ErrClosed`.

## What it costs

On my machine the numbers barely moved. A commit that syncs still takes about
half a millisecond, because the fsync of the log is most of the cost. A commit
no longer writes the database file, but a checkpoint does that work later, so
nothing is saved overall. Reads pay a little for the bookkeeping, a snapshot
registered per transaction and a lock and an index lookup per page: single
lookups and full scans of a 100,000-key table came out the same to about ten
percent slower. Every page read is still a system call, since there is no page
cache yet, and a cache would buy back far more than the locks cost.

The limits are the ones the design implies. Writers take turns. A long read
transaction keeps the log from starting over. And the version index lives in
the memory of one process, so a second process opening the same file would
not see it. That is why `Open` locks the database file: a second `Open`, from
another process or the same one, fails with `ErrLocked`.
