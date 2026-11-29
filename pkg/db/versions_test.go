package db

import (
	"reflect"
	"testing"

	"github.com/retgere5/emberdb/pkg/pager"
)

func TestVersionIndex(t *testing.T) {
	vi := versionIndex{}
	vi.add(1, 3, 100)
	vi.add(2, 1, 200)
	vi.add(4, 3, 400)

	for _, c := range []struct {
		id    pager.PageID
		seq   uint64
		off   int64
		found bool
	}{
		{3, 0, 0, false},
		{3, 1, 100, true},
		{3, 3, 100, true},
		{3, 9, 400, true},
		{7, 9, 0, false},
	} {
		off, found := vi.lookup(c.id, c.seq)
		if found != c.found || off != c.off {
			t.Errorf("lookup(%d, %d) = %d, %v, want %d, %v", c.id, c.seq, off, found, c.off, c.found)
		}
	}

	if got, want := vi.newestUpTo(3), []pageVersion{{1, 200}, {3, 100}}; !reflect.DeepEqual(got, want) {
		t.Errorf("newestUpTo(3) = %v, want %v", got, want)
	}
	if got, want := vi.newestUpTo(9), []pageVersion{{1, 200}, {3, 400}}; !reflect.DeepEqual(got, want) {
		t.Errorf("newestUpTo(9) = %v, want %v", got, want)
	}

	vi.dropUpTo(2)
	if _, found := vi.lookup(3, 3); found {
		t.Error("a dropped version is still found")
	}
	if off, found := vi.lookup(3, 4); !found || off != 400 {
		t.Errorf("lookup(3, 4) after dropUpTo(2) = %d, %v, want 400, true", off, found)
	}
	if len(vi) != 1 {
		t.Errorf("%d pages left after dropUpTo(2), want 1", len(vi))
	}
}
