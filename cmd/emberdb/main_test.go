package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/retgere5/emberdb"
)

func runScript(t *testing.T, script string) string {
	t.Helper()
	d, err := emberdb.Open(filepath.Join(t.TempDir(), "shell.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var out strings.Builder
	if err := run(d.Conn(), strings.NewReader(script), &out, false); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestShellScript(t *testing.T) {
	script := `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, age INTEGER);
INSERT INTO users (name, age) VALUES ('ada', 36), ('grace;hopper', NULL);
SELECT * FROM users;
SELECT id,
  name FROM users WHERE id = 2;
SELEC 1;
.tables
.schema users
DELETE FROM users WHERE id = 99; SELECT 'two' AS a, 'on one line' AS b;
EXPLAIN SELECT * FROM users WHERE id = 1;
INSERT INTO users (name) VALUES ('multi
line');
SELECT count FROM users;
-- a comment at the end
`
	want := `OK
OK (2 rows affected)
+----+--------------+------+
| id | name         | age  |
+----+--------------+------+
|  1 | ada          |   36 |
|  2 | grace;hopper | NULL |
+----+--------------+------+
(2 rows)
+----+--------------+
| id | name         |
+----+--------------+
|  2 | grace;hopper |
+----+--------------+
(1 row)
Error: line 1, column 1: expected a statement, found selec
users
CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, age INTEGER);
OK (0 rows affected)
+-----+-------------+
| a   | b           |
+-----+-------------+
| two | on one line |
+-----+-------------+
(1 row)
+-----------------------------------------+
| plan                                    |
+-----------------------------------------+
| SEARCH users USING PRIMARY KEY (id = 1) |
+-----------------------------------------+
(1 row)
OK (1 row affected)
Error: no such column: count
`
	if got := runScript(t, script); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestShellCommands(t *testing.T) {
	got := runScript(t, ".tables\n.schema\n.nope\n.quit\nSELECT 1;\n")
	want := "(no tables)\nError: unknown command .nope (try .help)\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if help := runScript(t, ".help\n"); !strings.Contains(help, ".schema") || !strings.Contains(help, ".quit") {
		t.Fatalf("help = %q", help)
	}
}

func TestShellZeroRowsAndLastStatement(t *testing.T) {
	got := runScript(t, "CREATE TABLE t (a INTEGER);\nSELECT a FROM t;\nSELECT 1 AS x")
	want := "OK\n+---+\n| a |\n+---+\n(0 rows)\n+---+\n| x |\n+---+\n| 1 |\n+---+\n(1 row)\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A statement waits for its semicolon, even when it holds a token the parser
// will reject, such as the dot in 1.5. A line that starts with a dot inside a
// statement is part of it, not a command. At the end of the input, the last
// statement runs anyway.
func TestShellWaitsForSemicolon(t *testing.T) {
	got := runScript(t, "SELECT 1.5\n.tables\n;\nSELECT 2 AS x;\nSELECT 3.5")
	decimal := "Error: line 1, column 8: decimal numbers are not supported, only integers\n"
	want := decimal + "+---+\n| x |\n+---+\n| 2 |\n+---+\n(1 row)\n" + decimal
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// The prompts are what the demo in the README shows.
func TestShellInteractivePrompts(t *testing.T) {
	d, err := emberdb.Open(filepath.Join(t.TempDir(), "shell.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var out strings.Builder
	if err := run(d.Conn(), strings.NewReader("SELECT 1 AS a;\nSELECT\n2 AS b;\n"), &out, true); err != nil {
		t.Fatal(err)
	}
	want := "emberdb> +---+\n| a |\n+---+\n| 1 |\n+---+\n(1 row)\n" +
		"emberdb>    ...> +---+\n| b |\n+---+\n| 2 |\n+---+\n(1 row)\n" +
		"emberdb> "
	if got := out.String(); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
