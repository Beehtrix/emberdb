package sql

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, src string) string {
	t.Helper()
	s, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return s.String()
}

func parseError(src string) string {
	if _, err := Parse(src); err != nil {
		return err.Error()
	}
	return "<no error>"
}

func TestParsePrecedence(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT 1 + 2 * 3", "SELECT (1 + (2 * 3))"},
		{"SELECT (1 + 2) * 3", "SELECT ((1 + 2) * 3)"},
		{"SELECT 1 - 2 - 3", "SELECT ((1 - 2) - 3)"},
		{"SELECT -a * b", "SELECT ((-a) * b)"},
		{"SELECT a OR b AND c", "SELECT (a OR (b AND c))"},
		{"SELECT NOT a = b", "SELECT (NOT (a = b))"},
		{"SELECT a = 1 AND b <> 2", "SELECT ((a = 1) AND (b != 2))"},
		{"SELECT a IS NOT NULL OR b IS NULL", "SELECT ((a IS NOT NULL) OR (b IS NULL))"},
		{"SELECT 7 % 3 / 2", "SELECT ((7 % 3) / 2)"},
		{"SELECT NOT NOT a", "SELECT (NOT (NOT a))"},
		{"SELECT - - 1", "SELECT (-(-1))"},
		{"SELECT a + 1 IS NULL", "SELECT ((a + 1) IS NULL)"},
		{"SELECT a = b IS NULL", "SELECT ((a = b) IS NULL)"},
		{"SELECT NOT a IS NULL", "SELECT (NOT (a IS NULL))"},
		{"SELECT (1 < 2) < 3", "SELECT ((1 < 2) < 3)"},
	}
	for _, c := range cases {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseSelect(t *testing.T) {
	cases := []struct{ in, want string }{
		{"select * from Users where id >= ? and name = ? order by name desc, id limit ? offset 3",
			"SELECT * FROM users WHERE ((id >= ?) AND (name = ?)) ORDER BY name DESC, id LIMIT ? OFFSET 3"},
		{"SELECT a AS x, b FROM t", "SELECT a AS x, b FROM t"},
		{`SELECT "Order" FROM t`, `SELECT "Order" FROM t`},
		{"SELECT a FROM t ORDER BY a ASC LIMIT 1", "SELECT a FROM t ORDER BY a LIMIT 1"},
		{"SELECT 'x' AS \"from\";", `SELECT 'x' AS "from"`},
	}
	for _, c := range cases {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseNumbersParams(t *testing.T) {
	s, err := Parse("SELECT ? FROM t WHERE a = ? LIMIT ?")
	if err != nil {
		t.Fatal(err)
	}
	sel := s.(*Select)
	got := []int{
		sel.Items[0].Expr.(*Param).Index,
		sel.Where.(*Binary).R.(*Param).Index,
		sel.Limit.(*Param).Index,
	}
	if got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("param indexes = %v, want [1 2 3]", got)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT", "line 1, column 7: expected an expression, found end of input"},
		{"SELECT a FROM", "line 1, column 14: expected a table name, found end of input"},
		{"SELECT a b FROM t", "line 1, column 10: expected end of statement, found b"},
		{"SELECT 1 < 2 < 3", "line 1, column 14: comparison operators cannot be chained"},
		{"SELECT (1", "line 1, column 10: expected ), found end of input"},
		{"SELECT *, a FROM t", "line 1, column 9: SELECT * cannot be combined with other result columns"},
		{"SELECT a AS 1", "line 1, column 13: expected an alias, found 1"},
		{"SELECT a FROM t ORDER a", "line 1, column 23: expected BY, found a"},
		{"SELECT a IS 1", "line 1, column 13: expected NULL, found 1"},
		{"SELECT 'abc", "line 1, column 8: unterminated string"},
	}
	for _, c := range cases {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseKeywordAsNameHint(t *testing.T) {
	want := `line 1, column 15: expected a table name, found keyword ORDER (write "order" to use it as a name)`
	if got := parseError("SELECT * FROM order"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestParseRejectsDeepNesting(t *testing.T) {
	deep := "SELECT " + strings.Repeat("(", 10000) + "1" + strings.Repeat(")", 10000)
	if got := parseError(deep); !strings.Contains(got, "nested too deeply") {
		t.Fatalf("error = %s", got)
	}
	shallow := "SELECT " + strings.Repeat("(", 100) + "1" + strings.Repeat(")", 100)
	if got := mustParse(t, shallow); got != "SELECT 1" {
		t.Fatalf("got %s", got)
	}
}
