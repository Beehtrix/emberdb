package emberdb

import (
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func setupItems(t *testing.T, d execer) {
	t.Helper()
	mustExec(t, d, "CREATE TABLE items (id INTEGER PRIMARY KEY, kind TEXT, price INTEGER)")
	mustExec(t, d, "INSERT INTO items VALUES (1, 'fruit', 3), (2, 'fruit', 5), (3, 'tool', 20), (4, NULL, 7), (5, 'tool', NULL), (6, 'fruit', 1)")
}

func checkQueries(t *testing.T, d execer, cases []struct{ q, want string }) {
	t.Helper()
	for _, c := range cases {
		if got := query(t, d, c.q); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
}

func checkErrors(t *testing.T, d execer, cases []struct{ q, want string }) {
	t.Helper()
	for _, c := range cases {
		if got := execErr(d, c.q); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
}

func TestAggregatesWithoutGroupBy(t *testing.T) {
	d, _ := openSQL(t)
	setupItems(t, d)
	checkQueries(t, d, []struct{ q, want string }{
		{"SELECT count(*), count(price), sum(price), min(price), max(price) FROM items", "6|5|36|1|20"},
		{"SELECT min(kind), max(kind), count(kind) FROM items", "fruit|tool|5"},
		{"SELECT count(*), sum(price), min(price), max(kind) FROM items WHERE id > 100", "0|NULL|NULL|NULL"},
		{"SELECT sum(price) * 2, max(price) - min(price) FROM items WHERE kind = 'fruit'", "18|4"},
		{"SELECT count(*) FROM items WHERE id BETWEEN 2 AND 4", "3"},
		{"SELECT sum(price) / count(price) FROM items", "7"},
		{"SELECT count(*)", "1"},
		{"SELECT count(*) WHERE 0", "0"},
		{"SELECT count(*) AS n FROM items HAVING count(*) > 10", ""},
		{"SELECT 1 HAVING 1", "1"},
	})
}

func TestGroupBy(t *testing.T) {
	d, _ := openSQL(t)
	setupItems(t, d)
	checkQueries(t, d, []struct{ q, want string }{
		{"SELECT kind, count(*), sum(price) FROM items GROUP BY kind", "NULL|1|7, fruit|3|9, tool|2|20"},
		{"SELECT kind, count(*) AS n FROM items GROUP BY kind ORDER BY n DESC, kind", "fruit|3, tool|2, NULL|1"},
		{"SELECT kind FROM items GROUP BY kind HAVING sum(price) > 8", "fruit, tool"},
		{"SELECT kind, max(price) FROM items WHERE price IS NOT NULL GROUP BY kind ORDER BY 2 LIMIT 2", "fruit|5, NULL|7"},
		{"SELECT price > 4, count(*) FROM items GROUP BY price > 4", "NULL|1, 0|2, 1|3"},
		{"SELECT kind || '!', count(*) FROM items GROUP BY kind || '!'", "NULL|1, fruit!|3, tool!|2"},
		{"SELECT upper(kind) FROM items GROUP BY kind", "NULL, FRUIT, TOOL"},
		{"SELECT kind, count(*) FROM items WHERE id > 100 GROUP BY kind", ""},
		{"SELECT count(*) FROM items GROUP BY kind ORDER BY count(*)", "1, 2, 3"},
		{"SELECT kind, price FROM items GROUP BY kind, price HAVING kind = 'tool'", "tool|NULL, tool|20"},
	})
	// Parameters in GROUP BY and HAVING are counted and bound like any other.
	if got := query(t, d, "SELECT kind, count(*) FROM items GROUP BY kind HAVING count(*) > ? ORDER BY count(*) + ?", 1, 0); got != "tool|2, fruit|3" {
		t.Fatalf("with parameters: %s", got)
	}
}

func TestAggregatesInTransaction(t *testing.T) {
	d, _ := openSQL(t)
	setupItems(t, d)
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "DELETE FROM items WHERE kind = 'fruit'")
	if got := query(t, c, "SELECT count(*) FROM items"); got != "3" {
		t.Fatalf("count in the transaction = %s, want 3", got)
	}
	if got := query(t, d, "SELECT count(*) FROM items"); got != "6" {
		t.Fatalf("count outside it = %s, want 6", got)
	}
	mustExec(t, c, "ROLLBACK")
}

func TestAggregateErrors(t *testing.T) {
	d, _ := openSQL(t)
	setupItems(t, d)
	checkErrors(t, d, []struct{ q, want string }{
		{"SELECT kind, count(*) FROM items", "column kind must appear in GROUP BY or be used in an aggregate function"},
		{"SELECT price FROM items GROUP BY kind", "column price must appear in GROUP BY or be used in an aggregate function"},
		{"SELECT * FROM items GROUP BY kind", "column id must appear in GROUP BY or be used in an aggregate function"},
		{"SELECT kind FROM items GROUP BY kind ORDER BY price", "column price must appear in GROUP BY or be used in an aggregate function"},
		{"SELECT kind FROM items GROUP BY kind HAVING price > 1", "column price must appear in GROUP BY or be used in an aggregate function"},
		{"SELECT * FROM items WHERE count(*) > 1", "aggregate functions are not allowed in WHERE"},
		{"SELECT kind FROM items GROUP BY count(*)", "aggregate functions are not allowed in GROUP BY"},
		{"SELECT sum(count(*)) FROM items", "aggregate functions cannot be nested"},
		{"SELECT * FROM items LIMIT count(*)", "aggregate functions are not allowed in LIMIT"},
		{"UPDATE items SET price = max(price)", "aggregate functions are not allowed in UPDATE"},
		{"INSERT INTO items VALUES (9, 'x', count(*))", "aggregate functions are not allowed in INSERT"},
		{"DELETE FROM items WHERE sum(price) > 0", "aggregate functions are not allowed in WHERE"},
		{"SELECT sum(kind) FROM items", "cannot apply sum to TEXT"},
		{"SELECT nosuch(1)", "no such function: nosuch"},
		{"SELECT sum(*) FROM items", "only count can take *"},
		{"SELECT count(1, 2)", "count takes one argument, or *"},
		{"SELECT length('a', 'b')", "length takes one argument"},
		{"SELECT min(1, 2)", "min takes one argument"},
	})
	mustExec(t, d, "CREATE TABLE big (v INTEGER)")
	mustExec(t, d, "INSERT INTO big VALUES (9223372036854775807), (1)")
	checkErrors(t, d, []struct{ q, want string }{
		{"SELECT sum(v) FROM big", "integer overflow"},
	})
}

func TestScalarFunctions(t *testing.T) {
	d, _ := openSQL(t)
	checkQueries(t, d, []struct{ q, want string }{
		{"SELECT length('hello'), length(''), length(NULL)", "5|0|NULL"},
		{"SELECT length('h\u00e9llo')", "5"},
		{"SELECT lower('AbC'), upper('AbC'), lower(NULL)", "abc|ABC|NULL"},
		{"SELECT abs(-3), abs(4), abs(NULL)", "3|4|NULL"},
		{"SELECT coalesce(NULL, 2, 3), coalesce(NULL, NULL), coalesce('a')", "2|NULL|a"},
		{"SELECT COUNT(*) + Length('ab')", "3"},
	})
	checkErrors(t, d, []struct{ q, want string }{
		{"SELECT lower(1)", "cannot apply lower to INTEGER"},
		{"SELECT abs('x')", "cannot apply abs to TEXT"},
		{"SELECT length(1)", "cannot apply length to INTEGER"},
		{"SELECT abs(-9223372036854775807 - 1)", "integer overflow"},
		{"SELECT coalesce()", "line 1, column 17: expected an expression, found )"},
	})
	setupItems(t, d)
	mustExec(t, d, "UPDATE items SET kind = upper(kind) WHERE length(kind) = 4")
	if got := query(t, d, "SELECT kind FROM items WHERE id IN (3, 5)"); got != "TOOL, TOOL" {
		t.Fatalf("after UPDATE with functions: %s", got)
	}
}

func TestExplainAggregates(t *testing.T) {
	d, _ := openSQL(t)
	setupItems(t, d)
	for _, c := range []struct{ q, want string }{
		{"SELECT count(*) FROM items", "SCAN items; AGGREGATE"},
		{"SELECT kind, count(*) FROM items GROUP BY kind", "SCAN items; GROUP BY"},
		{"SELECT kind, count(*) FROM items WHERE id > 2 GROUP BY kind ORDER BY 2 LIMIT 1", "SEARCH items USING PRIMARY KEY (id > 2); GROUP BY; SORT; LIMIT"},
		{"SELECT count(*) FROM items ORDER BY 1", "SCAN items; AGGREGATE; SORT"},
		{"SELECT 1 HAVING 1", "CONSTANT ROW; AGGREGATE"},
	} {
		if got := explain(t, d, c.q); got != c.want {
			t.Errorf("EXPLAIN %s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
}

// TestGroupByMatchesModel groups random rows in SQL and in plain Go and
// compares the two.
func TestGroupByMatchesModel(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE r (id INTEGER PRIMARY KEY, g INTEGER, v INTEGER)")
	type row struct {
		g, v *int64
	}
	rng := rand.New(rand.NewSource(3))
	rows := map[int]row{}
	c := d.Conn()
	mustExec(t, c, "BEGIN")
	for id := 1; id <= 300; id++ {
		var r row
		var g, v interface{}
		if rng.Intn(6) != 0 {
			n := int64(rng.Intn(8) - 2)
			r.g, g = &n, n
		}
		if rng.Intn(5) != 0 {
			n := int64(rng.Intn(200) - 100)
			r.v, v = &n, n
		}
		rows[id] = r
		mustExec(t, c, "INSERT INTO r VALUES (?, ?, ?)", id, g, v)
	}
	mustExec(t, c, "COMMIT")

	cell := func(p *int64) string {
		if p == nil {
			return "NULL"
		}
		return strconv.FormatInt(*p, 10)
	}
	for i := 0; i < 60; i++ {
		lo := rng.Intn(320) - 10
		hi := lo + rng.Intn(150)
		type agg struct {
			g             *int64
			n, nv         int64
			sum, min, max *int64
		}
		groups := map[string]*agg{}
		for id, r := range rows {
			if id < lo || id > hi {
				continue
			}
			key := cell(r.g)
			a := groups[key]
			if a == nil {
				a = &agg{g: r.g}
				groups[key] = a
			}
			a.n++
			if r.v == nil {
				continue
			}
			v := *r.v
			a.nv++
			if a.sum == nil {
				s, mn, mx := v, v, v
				a.sum, a.min, a.max = &s, &mn, &mx
				continue
			}
			*a.sum += v
			if v < *a.min {
				*a.min = v
			}
			if v > *a.max {
				*a.max = v
			}
		}
		var list []*agg
		for _, a := range groups {
			list = append(list, a)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].g == nil || list[j].g == nil {
				return list[i].g == nil && list[j].g != nil
			}
			return *list[i].g < *list[j].g
		})
		var want []string
		for _, a := range list {
			want = append(want, fmt.Sprintf("%s|%d|%d|%s|%s|%s", cell(a.g), a.n, a.nv, cell(a.sum), cell(a.min), cell(a.max)))
		}
		q := fmt.Sprintf("SELECT g, count(*), count(v), sum(v), min(v), max(v) FROM r WHERE id BETWEEN %d AND %d GROUP BY g", lo, hi)
		if got := query(t, d, q); got != strings.Join(want, ", ") {
			t.Fatalf("%s\n got  %s\n want %s", q, got, strings.Join(want, ", "))
		}
	}
}
