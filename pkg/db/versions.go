package db

import (
	"sort"

	"github.com/retgere5/emberdb/pkg/pager"
)

// version is one image of a page in the log.
type version struct {
	seq uint64 // the commit that wrote this image of the page
	off int64  // where its frame starts in the log
}

// pageVersion names the frame that holds an image of a page.
type pageVersion struct {
	id  pager.PageID
	off int64
}

// versionIndex lists, for every page that has images in the log, those
// images in commit order. A reader at commit seq uses the newest image that
// commit seq or an earlier one wrote; a page without one is read from the
// database file.
type versionIndex map[pager.PageID][]version

// add records that commit seq wrote an image of page id at offset off.
// Commits add their images in increasing seq order.
func (vi versionIndex) add(seq uint64, id pager.PageID, off int64) {
	vi[id] = append(vi[id], version{seq: seq, off: off})
}

// lookup returns where the newest image of page id that commit seq or an
// earlier one wrote starts in the log.
func (vi versionIndex) lookup(id pager.PageID, seq uint64) (int64, bool) {
	vs := vi[id]
	for i := len(vs) - 1; i >= 0; i-- {
		if vs[i].seq <= seq {
			return vs[i].off, true
		}
	}
	return 0, false
}

// newestUpTo returns, in page order, the newest image of every page that
// commit seq or an earlier one wrote. A checkpoint copies these images into
// the database file.
func (vi versionIndex) newestUpTo(seq uint64) []pageVersion {
	var out []pageVersion
	for id := range vi {
		if off, ok := vi.lookup(id, seq); ok {
			out = append(out, pageVersion{id, off})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// dropUpTo forgets the images that commit seq and earlier ones wrote, once
// the database file holds them.
func (vi versionIndex) dropUpTo(seq uint64) {
	for id, vs := range vi {
		i := 0
		for i < len(vs) && vs[i].seq <= seq {
			i++
		}
		switch {
		case i == len(vs):
			delete(vi, id)
		case i > 0:
			vi[id] = vs[i:]
		}
	}
}
