package emberdb

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

func explain(t *testing.T, d *DB, q string) string {
	t.Helper()
	var lines []string
	for _, row := range mustExec(t, d, "EXPLAIN "+q).Rows {
		lines = append(lines, row[0].(string))
	}
	return strings.Join(lines, "; ")
}

func TestExplain(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	for _, c := range []struct{ q, want string }{
		{"SELECT * FROM users", "SCAN users"},
		{"SELECT * FROM users WHERE id = 5", "SEARCH users USING PRIMARY KEY (id = 5)"},
		{"SELECT * FROM users WHERE 5 = id", "SEARCH users USING PRIMARY KEY (id = 5)"},
		{"SELECT * FROM users WHERE id >= ? AND id < 10", "SEARCH users USING PRIMARY KEY (id >= ? AND id < 10)"},
		{"SELECT * FROM users WHERE 10 > id", "SEARCH users USING PRIMARY KEY (id < 10)"},
		{"SELECT * FROM users WHERE id > 1 AND name = 'x'", "SEARCH users USING PRIMARY KEY (id > 1)"},
		{"SELECT * FROM users WHERE id = 1 OR id = 2", "SCAN users"},
		{"SELECT * FROM users WHERE name = 'x'", "SCAN users"},
		{"SELECT * FROM users WHERE id + 0 = 1", "SCAN users"},
		{"SELECT * FROM users ORDER BY id", "SCAN users"},
		{"SELECT id AS id FROM users ORDER BY id LIMIT 1", "SCAN users; LIMIT"},
		{"SELECT age AS id FROM users ORDER BY id", "SCAN users; SORT"},
		{"SELECT * FROM users ORDER BY id DESC LIMIT 1", "SCAN users; SORT; LIMIT"},
		{"SELECT 1", "CONSTANT ROW"},
		{"UPDATE users SET age = 1 WHERE id = 2", "SEARCH users USING PRIMARY KEY (id = 2)"},
		{"DELETE FROM users WHERE id < 3", "SEARCH users USING PRIMARY KEY (id < 3)"},
	} {
		if got := explain(t, d, c.q); got != c.want {
			t.Errorf("EXPLAIN %s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
	if got := execErr(d, "EXPLAIN INSERT INTO users VALUES (9, 'x', 1)"); got != "EXPLAIN works for SELECT, UPDATE and DELETE" {
		t.Fatalf("EXPLAIN INSERT: %s", got)
	}
}

// TestPlansMatchScan runs random WHERE clauses on the primary key twice:
// once as written, which lets the planner use the key, and once with the key
// written as (id + 0), which the planner does not recognise, so it scans.
// Both must return the same rows.
func TestPlansMatchScan(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE t (id INTEGER PRIMARY KEY, v INTEGER)")
	c := d.Conn()
	mustExec(t, c, "BEGIN")
	for id := -50; id <= 400; id++ {
		if id%4 != 0 {
			mustExec(t, c, "INSERT INTO t VALUES (?, ?)", id, id%7)
		}
	}
	mustExec(t, c, "COMMIT")

	rng := rand.New(rand.NewSource(11))
	ops := []string{"=", "<", "<=", ">", ">="}
	searches := 0
	for i := 0; i < 500; i++ {
		var terms []string
		for j := 0; j < 1+rng.Intn(3); j++ {
			n := rng.Intn(500) - 75
			if rng.Intn(2) == 0 {
				terms = append(terms, fmt.Sprintf("%%[1]s %s %d", ops[rng.Intn(len(ops))], n))
			} else {
				terms = append(terms, fmt.Sprintf("%d %s %%[1]s", n, ops[rng.Intn(len(ops))]))
			}
		}
		if rng.Intn(4) == 0 {
			terms = append(terms, fmt.Sprintf("v = %d", rng.Intn(7)))
		}
		cond := strings.Join(terms, " AND ")
		planned := "SELECT id, v FROM t WHERE " + fmt.Sprintf(cond, "id")
		scanned := "SELECT id, v FROM t WHERE " + fmt.Sprintf(cond, "(id + 0)")
		if got, want := query(t, d, planned), query(t, d, scanned); got != want {
			t.Fatalf("%s\n planned %s\n scanned %s", planned, got, want)
		}
		if strings.HasPrefix(explain(t, d, planned), "SEARCH") {
			searches++
		}
	}
	if searches < 300 {
		t.Fatalf("only %d of 500 queries used the primary key", searches)
	}
	// The same with parameters, including a NULL bound, which matches nothing.
	for _, args := range [][]interface{}{{int64(10), int64(20)}, {int64(-5), nil}, {nil, int64(3)}} {
		got := query(t, d, "SELECT id FROM t WHERE id >= ? AND id < ?", args...)
		want := query(t, d, "SELECT id FROM t WHERE (id + 0) >= ? AND (id + 0) < ?", args...)
		if got != want {
			t.Fatalf("with %v: planned %s, scanned %s", args, got, want)
		}
	}
}

func TestPlanKeepsTypeErrors(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	if got := execErr(d, "SELECT * FROM users WHERE id = 'x'"); got != "cannot compare INTEGER with TEXT" {
		t.Fatalf("error = %s", got)
	}
}

func TestTextKeyRange(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE tags (name TEXT PRIMARY KEY, n INTEGER)")
	mustExec(t, d, "INSERT INTO tags VALUES ('d', 4), ('a', 1), ('c', 3), ('b', 2)")
	if got := query(t, d, "SELECT name FROM tags WHERE name >= 'b' AND name < 'd'"); got != "b, c" {
		t.Fatalf("got %s", got)
	}
	if got := explain(t, d, "SELECT name FROM tags WHERE name > 'a'"); got != "SEARCH tags USING PRIMARY KEY (name > 'a')" {
		t.Fatalf("got %s", got)
	}
	if got := query(t, d, "SELECT n FROM tags WHERE name = ?", "c"); got != "3" {
		t.Fatalf("got %s", got)
	}
}
