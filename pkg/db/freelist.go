package db

import (
	"encoding/binary"
	"fmt"

	"github.com/retgere5/emberdb/pkg/pager"
)

// The free list is a singly linked list of unused pages. A free page holds
// freePageFlag in byte 0 and the id of the next free page in bytes 1-4, where
// 0 ends the list. Its head lives in the meta page. Page 0 is never free, so 0
// can mean "none".

// pageRW is the page access the free list needs.
type pageRW interface {
	ReadPage(id pager.PageID) (pager.Page, error)
	WritePage(id pager.PageID, data pager.Page) error
	PageSize() int
}

// encodeFree builds a free page that points to next.
func encodeFree(pageSize int, next pager.PageID) pager.Page {
	p := make(pager.Page, pageSize)
	p[0] = freePageFlag
	binary.LittleEndian.PutUint32(p[1:], uint32(next))
	return p
}

func decodeFree(p pager.Page, id pager.PageID) (next pager.PageID, err error) {
	if len(p) < 5 || p[0] != freePageFlag {
		return 0, fmt.Errorf("emberdb: page %d is on the free list but is not a free page", id)
	}
	return pager.PageID(binary.LittleEndian.Uint32(p[1:])), nil
}

// pushFree puts page id at the front of the list and returns the new head.
func pushFree(rw pageRW, head, id pager.PageID) (pager.PageID, error) {
	if err := rw.WritePage(id, encodeFree(rw.PageSize(), head)); err != nil {
		return head, err
	}
	return id, nil
}

// popFree takes the first page off the list.
func popFree(rw pageRW, head pager.PageID) (id, newHead pager.PageID, err error) {
	p, err := rw.ReadPage(head)
	if err != nil {
		return 0, head, err
	}
	next, err := decodeFree(p, head)
	if err != nil {
		return 0, head, err
	}
	return head, next, nil
}

// walkFree calls fn for every page on the list, failing on a page id past the
// end of the file, a page that is not a free page, or a cycle.
func walkFree(rw pageRW, head pager.PageID, pageCount int, fn func(pager.PageID) error) error {
	seen := map[pager.PageID]bool{}
	for id := head; id != 0; {
		if int(id) >= pageCount {
			return fmt.Errorf("emberdb: free list points to page %d, past the last page %d", id, pageCount-1)
		}
		if seen[id] {
			return fmt.Errorf("emberdb: free list has a cycle at page %d", id)
		}
		seen[id] = true
		if err := fn(id); err != nil {
			return err
		}
		p, err := rw.ReadPage(id)
		if err != nil {
			return err
		}
		next, err := decodeFree(p, id)
		if err != nil {
			return err
		}
		id = next
	}
	return nil
}
