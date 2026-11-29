# emberdb, part 1: pages and a B+tree

This is the first part of a series about emberdb, an embedded database written
from scratch in Go. Each part covers one layer and points into the code, so you
can read the two side by side. This part is about the bottom of the stack: a
file made of fixed-size pages, and a B+tree that keeps sorted key/value pairs
in those pages. Everything above it, from the write-ahead log in
[part 2](02-durability.md) to the SQL layer that comes later, is built on these
two pieces.

The code is in `pkg/pager` and `pkg/btree`, a little under a thousand lines
together, comments included.

## A file of pages

A database could treat its file as one long stream of bytes and put records
wherever they fit. Almost none do. Disks and operating systems move data in
blocks, and a database that works in fixed blocks of its own gets simple
addressing and predictable I/O in return.

emberdb divides its file into pages of one size, 4096 bytes by default. A page
is known by its position in the file, so page `n` starts at byte
`n * pageSize`. The pager reads and writes whole pages and nothing else:

```go
func (p *Pager) ReadPage(id PageID) (Page, error)
func (p *Pager) WritePage(id PageID, data Page) error
```

Writing the page just past the last one appends it, which is how the file
grows. The pager has no idea what a page contains. It does refuse to open a
file whose length is not a whole number of pages, which catches one kind of
damage early.

Page 0 is the meta page. It starts with a magic number, so emberdb can tell its
own files from anything else, then the page size and the id of the B+tree's
root page. Part 2 adds two more fields. Every other page holds a node of the
tree.

The tree does not use the pager directly. It talks to a five-method interface:

```go
type PageStore interface {
	PageSize() int
	ReadPage(id pager.PageID) (pager.Page, error)
	WritePage(id pager.PageID, data pager.Page) error
	AllocatePage() (pager.PageID, error)
	FreePage(id pager.PageID) error
}
```

In the tree's tests this is a map in memory. In part 2 it is a transaction
that keeps every changed page in memory until commit. The tree cannot tell the
difference, which turns out to matter a great deal.

## A node on a page

A B+tree has two kinds of nodes. Leaves hold the keys and their values, in
order. Internal nodes hold only keys, called separators, and pointers to their
children. All leaves are at the same depth.

This is a leaf as emberdb lays it out in a page:

```
+------+-------+----------+------+-----+------+-------+------+-----+-----
| type | count | nextLeaf | klen | key | vlen | value | klen | key | ...
|  1B  |  2B   |    4B    |  2B  |     |  2B  |       |  2B  |     |
+------+-------+----------+------+-----+------+-------+------+-----+-----
```

The first seven bytes are a header: a type byte (1 for a leaf, 0 for an
internal node), the number of entries, and the page id of the next leaf to the
right. That last field lets a scan walk from leaf to leaf without climbing back
up the tree. The entries follow, each a length-prefixed key and a
length-prefixed value. Integers are little-endian.

An internal node uses the same header, except that the four bytes after the
count hold the id of its first child. Each entry is then a key and the child to
its right:

```
+------+-------+--------+------+-----+-------+------+-----+-------+-----
| type | count | child0 | klen | key | child | klen | key | child | ...
+------+-------+--------+------+-----+-------+------+-----+-------+-----
```

An internal node with `n` keys has `n + 1` children, and the keys under child
`i` lie between key `i - 1` and key `i`.

Keys are compared as raw bytes with `bytes.Compare`. The tree knows nothing
about types. A higher layer can encode integers or strings into byte strings
that sort the right way.

The page has no offset table. To work with a node, emberdb decodes the whole
page into Go slices, changes them, and encodes the node into a fresh page.
Production engines avoid this: SQLite keeps an array of cell pointers at the
start of each page, so it can insert a record by moving a few bytes. Decoding a
whole page costs some CPU, but the node code stays short. `node.go` is about
160 lines, and that includes the bounds checks that make a damaged page return
an error instead of crashing the program.

## Finding a key

A search starts at the root and goes down until it reaches a leaf. In an
internal node it has to pick a child, and the pick depends on one convention: a
separator equals the first key of the subtree on its right. A key equal to a
separator therefore lives on the right, and the child to follow is the one left
of the first separator that is strictly greater than the key:

```go
func childIndex(n *node, key []byte) int {
	i := sort.Search(len(n.keys), func(i int) bool {
		return bytes.Compare(n.keys[i], key) > 0
	})
	return i
}
```

In the leaf, a binary search finds the key or the place it would go. A node in
a 4 KB page holds a few hundred short keys, so even millions of keys fit in a
tree three or four levels deep, and a lookup reads that many pages.

## Inserting, and what happens when a page fills up

Insert goes down the same way, puts the new entry into the leaf in sorted order
(or replaces the value if the key is already there), and then measures the
node. If the encoded node still fits in a page, the leaf is written back and
that is all.

If it does not fit, the leaf splits. Its entries are divided between the old
page and a newly allocated one, the leaf chain is relinked so the new page
comes right after the old one, and the first key of the new right leaf becomes
a separator for the parent:

```go
func (t *Tree) splitLeaf(id pager.PageID, n *node) (bool, []byte, pager.PageID, error) {
	mid := leafSplitPoint(n)
	right := &node{
		isLeaf:   true,
		keys:     append([][]byte(nil), n.keys[mid:]...),
		values:   append([][]byte(nil), n.values[mid:]...),
		nextLeaf: n.nextLeaf,
	}
	rightID, err := t.store.AllocatePage()
	// ... error handling
	n.keys = n.keys[:mid]
	n.values = n.values[:mid]
	n.nextLeaf = rightID
	// ... store both nodes
	sep := append([]byte(nil), right.keys[0]...)
	return true, sep, rightID, nil
}
```

The new separator can make the parent overflow in turn. An internal node splits
a little differently: rather than copying a key up, it moves one of its keys up
to its own parent and keeps the keys on either side. The recursion in `insert`
carries a split back up the path until some node has room. If the root splits,
a new root is made with one separator and two children. That is the only way
the tree gets taller, and it is why every leaf stays at the same depth: the
tree grows at the top, never at the bottom.

One limit makes all of this work. An entry may take at most a third of a page,
`(pageSize - 7) / 3` bytes, which is a little over 1.3 KB at the default size.
`Insert` rejects anything larger before it changes anything. With room for at
least three entries in every page, an overfull node always has enough entries
to divide. Larger values would need overflow pages, a chain of extra pages per
value, and emberdb does not have those yet.

## The bug in the textbook split

The usual advice is to split a node in the middle. My first version did exactly
that. It passed every test for months, and it was wrong.

The middle by count is not the middle by size. Entries in emberdb have variable
length, and nothing stops small and large ones from sharing a leaf. Take a
64-byte page, where an entry can be up to 19 bytes, and a leaf with entries of
5, 5, 5, 19, 15 and 6 bytes. With the 7-byte header that is 62 bytes, so it
fits. Now insert another 19-byte entry that sorts after the first one:

```
entry sizes:  5  5  5 | 19 19 15  6     split by count: 3 left, 4 right
left:         7 + 15 = 22 bytes
right:        7 + 59 = 66 bytes         does not fit in 64
```

The four entries on the right include all the large ones, so the right half is
bigger than a page and the insert fails with `leaf overflow during serialize`.
Nothing is lost, because the error comes before anything reaches the disk (part
2 explains why), but the value cannot be stored at all.

This is not a small-page curiosity. At the default page size the same pattern
needs only a few values of about 1.3 KB next to some small ones, and a
randomized test that mixes the two hits it within 52 operations. The older
randomized tests never did, because their entries were all about the same size,
and for equal sizes the middle by count is the middle by size.

The fix is to split by bytes. A leaf splits at the boundary between entries
that comes closest to half its bytes:

```go
func leafSplitPoint(n *node) int {
	total := n.sizeBytes() - headerSize
	best, bestDiff, left := 1, -1, 0
	for i := 1; i < len(n.keys); i++ {
		left += entrySize(n, i-1)
		diff := 2*left - total
		if diff < 0 {
			diff = -diff
		}
		if bestDiff < 0 || diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	return best
}
```

This is where the one-third limit earns its keep. An overfull leaf holds at
most a page's worth of entries plus the one just added. Walking the entries
from the left, the running total moves in steps of at most one entry, so some
boundary lies within half an entry of the middle. Each half then holds at most
half the node plus half an entry. Even in the worst case that is five sixths of
a page, so both halves fit. An internal node promotes the key whose entry holds
the middle byte, and the same reasoning applies.

`TestOracleUnevenEntrySizes` now runs a mixed workload of tiny and huge entries
at four page sizes.

## Deleting

Removing an entry from a leaf is easy. Keeping the tree in shape afterwards is
the hard part of a B+tree, and plenty of tutorials stop before it.

After a delete, a node can be underfull. emberdb measures that in bytes too: a
child is underfull when it takes less than half a page. Its parent then repairs
it, trying these in order:

1. If the child and a neighbouring sibling fit together in one page, merge
   them. For leaves that means appending the right node's entries to the left
   one. For internal nodes the separator between them comes down from the
   parent and joins the merged node. Either way the parent loses a separator
   and a child, and the emptied page is freed.
2. Otherwise, borrow one entry from a sibling that can spare it, and update the
   separator in the parent.
3. If neither is possible, leave the child underfull.

The third rule looks odd. Textbook B-trees guarantee a minimum fill, but the
guarantee assumes entries of one size. With variable-length keys, both repairs
can fail. A merge can come out bigger than a page. A borrow can overflow the
parent, because the key that moves up to become the new separator may be longer
than the one it replaces. An early version of emberdb merged and borrowed
without checking either, and a review found the result: a delete could build a
node larger than a page, and a key quietly disappeared. Both repairs are now
checked before they happen:

```go
if mergedSizeBytes(left, child, parent.keys[ci-1]) <= pageSize {
	// merge child into its left sibling
}
// ...
if spareAfterGive(left) && parentSizeAfterBorrowLeft(parent, left, ci) <= pageSize {
	// borrow the last entry of the left sibling
}
```

An underfull node is still a valid node. It wastes some space and maybe costs
an extra page read, a fair price for never writing a page that does not fit.

When the root is left as an internal node with a single child, that child
becomes the new root and the tree loses a level. Deletion is the only way the
tree gets shorter, just as a root split is the only way it gets taller.

## Scanning

Because the leaves are linked from left to right, a scan finds the leftmost
leaf and follows the `nextLeaf` links, visiting every key in order without
touching an internal node again:

```go
func (t *Tree) Scan(fn func(key, value []byte) bool) error
```

The callback returns false to stop early. Range queries in the SQL layer will
start from a search instead of the leftmost leaf and walk the same chain.

## Knowing that it works

A B+tree can be broken in ways that only show up much later, so emberdb has a
checker. `Tree.Check` walks the whole tree and verifies that:

- keys strictly increase inside every node;
- every key lies within the bounds set by the separators above it, with the
  lower bound inclusive and the upper bound exclusive;
- every internal node has one more child than it has keys;
- every leaf is at the same depth;
- the leaf chain visits all keys in strictly increasing order.

The checker had a bug of its own at first. Its upper bound was inclusive, so it
accepted a tree with a key equal to the separator on the left side of it. A
test now builds such a tree by hand and makes sure the checker rejects it. A
checker that accepts broken trees is worse than none, because it makes every
other test look stronger than it is.

The main tests are oracle tests: thousands of random inserts and deletes,
applied both to the tree and to a Go map, with the checker running along the
way and the final contents compared. Most of them use 64-byte pages. A page
that small holds two or three entries, so the tree is deep and every split,
merge and borrow path runs all the time. An early lesson was that the same tests with
realistic page sizes looked thorough and never split an internal node at all.

## What this part leaves open

Look at what one delete can do: change a leaf, merge it into a sibling, free a
page, rewrite the parent and shrink the root. That is several page writes. If
the process dies after some of them, the file holds half a delete and the tree
is broken.

The tree hands freed pages back to its page store, but reusing them is the
store's job, and so is making a multi-page change all-or-nothing. Both belong
to [part 2](02-durability.md), which adds transactions, a write-ahead log and
crash recovery, and then tries very hard to break them.
