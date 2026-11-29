package db

import (
	"fmt"
	"testing"

	"github.com/retgere5/emberdb/pkg/pager"
)

// memRW is a map-backed pageRW for tests.
type memRW struct {
	pageSize int
	pages    map[pager.PageID]pager.Page
}

func newMemRW(pageSize int) *memRW {
	return &memRW{pageSize: pageSize, pages: map[pager.PageID]pager.Page{}}
}

func (m *memRW) PageSize() int { return m.pageSize }

func (m *memRW) ReadPage(id pager.PageID) (pager.Page, error) {
	p, ok := m.pages[id]
	if !ok {
		return nil, fmt.Errorf("no page %d", id)
	}
	return p, nil
}

func (m *memRW) WritePage(id pager.PageID, data pager.Page) error {
	m.pages[id] = append(pager.Page(nil), data...)
	return nil
}

func TestFreeListPushPop(t *testing.T) {
	rw := newMemRW(64)
	head, err := pushFree(rw, 0, 3)
	if err != nil || head != 3 {
		t.Fatalf("push 3 = (%d, %v), want head 3", head, err)
	}
	head, err = pushFree(rw, head, 5)
	if err != nil || head != 5 {
		t.Fatalf("push 5 = (%d, %v), want head 5", head, err)
	}
	id, head, err := popFree(rw, head)
	if err != nil || id != 5 || head != 3 {
		t.Fatalf("pop = (%d, %d, %v), want page 5 and head 3", id, head, err)
	}
	id, head, err = popFree(rw, head)
	if err != nil || id != 3 || head != 0 {
		t.Fatalf("pop = (%d, %d, %v), want page 3 and an empty list", id, head, err)
	}
}

func TestPopRejectsNonFreePage(t *testing.T) {
	rw := newMemRW(64)
	rw.pages[4] = make(pager.Page, 64) // byte 0 is 0: a B+tree internal node, not a free page
	if _, _, err := popFree(rw, 4); err == nil {
		t.Fatal("popFree took a page that is not a free page")
	}
}

func TestWalkFreeDetectsCycleAndRange(t *testing.T) {
	visit := func(pager.PageID) error { return nil }

	rw := newMemRW(64)
	rw.pages[3] = encodeFree(64, 5)
	rw.pages[5] = encodeFree(64, 3)
	if err := walkFree(rw, 3, 10, visit); err == nil {
		t.Fatal("walkFree accepted the cycle 3 -> 5 -> 3")
	}

	rw.pages[6] = encodeFree(64, 99)
	if err := walkFree(rw, 6, 10, visit); err == nil {
		t.Fatal("walkFree accepted a next pointer past the end of the file")
	}

	good := newMemRW(64)
	var head pager.PageID
	for _, id := range []pager.PageID{2, 4, 7} {
		head, _ = pushFree(good, head, id)
	}
	var order []pager.PageID
	if err := walkFree(good, head, 10, func(id pager.PageID) error {
		order = append(order, id)
		return nil
	}); err != nil {
		t.Fatalf("walkFree on a good list: %v", err)
	}
	if fmt.Sprint(order) != "[7 4 2]" {
		t.Fatalf("walk order = %v, want [7 4 2]", order)
	}
}
