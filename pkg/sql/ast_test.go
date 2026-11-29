package sql

import "testing"

func col(name string) *ColumnRef { return &ColumnRef{Name: name} }

func num(v int64) *IntLit { return &IntLit{Value: v} }

func str(s string) *StrLit { return &StrLit{Value: s} }

func TestPrintExpressions(t *testing.T) {
	cases := []struct {
		e    Expr
		want string
	}{
		{&Binary{Op: OpOr, L: &Binary{Op: OpEq, L: col("a"), R: num(1)}, R: &IsNull{X: col("b"), Not: true}},
			"((a = 1) OR (b IS NOT NULL))"},
		{&Unary{Op: OpNeg, X: num(5)}, "(-5)"},
		{&Unary{Op: OpNot, X: col("a")}, "(NOT a)"},
		{&Binary{Op: OpSub, L: col("a"), R: &Unary{Op: OpNeg, X: num(1)}}, "(a - (-1))"},
		{&Binary{Op: OpMod, L: num(7), R: &Binary{Op: OpNe, L: col("x"), R: num(0)}}, "(7 % (x != 0))"},
		{&IsNull{X: col("b")}, "(b IS NULL)"},
		{str("it's"), "'it''s'"},
		{&Param{Index: 2}, "?"},
		{&NullLit{}, "NULL"},
		{col("Order"), `"Order"`},
	}
	for _, c := range cases {
		if got := c.e.String(); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func TestPrintStatements(t *testing.T) {
	cases := []struct {
		s    Stmt
		want string
	}{
		{&CreateTable{Name: "users", Columns: []ColumnDef{
			{Name: "id", Type: TypeInteger, PrimaryKey: true},
			{Name: "name", Type: TypeText, NotNull: true},
			{Name: "note", Type: TypeText, PrimaryKey: true, NotNull: true},
		}}, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT PRIMARY KEY NOT NULL)"},
		{&DropTable{Name: "users"}, "DROP TABLE users"},
		{&Insert{Table: "users", Columns: []string{"id", "name"}, Rows: [][]Expr{{num(1), str("a")}, {num(2), str("b")}}},
			"INSERT INTO users (id, name) VALUES (1, 'a'), (2, 'b')"},
		{&Insert{Table: "users", Rows: [][]Expr{{num(1)}}}, "INSERT INTO users VALUES (1)"},
		{&Select{Star: true, From: "users", Where: &Binary{Op: OpGt, L: col("id"), R: num(1)},
			OrderBy: []OrderItem{{Expr: col("name"), Desc: true}, {Expr: col("id")}}, Limit: num(10), Offset: num(5)},
			"SELECT * FROM users WHERE (id > 1) ORDER BY name DESC, id LIMIT 10 OFFSET 5"},
		{&Select{Items: []SelectItem{{Expr: &Binary{Op: OpAdd, L: num(1), R: num(2)}, Alias: "three"}, {Expr: col("b")}}},
			"SELECT (1 + 2) AS three, b"},
		{&Update{Table: "users", Set: []Assignment{
			{Column: "name", Value: str("x")},
			{Column: "id", Value: &Binary{Op: OpAdd, L: col("id"), R: num(1)}},
		}, Where: &Binary{Op: OpEq, L: col("id"), R: num(1)}},
			"UPDATE users SET name = 'x', id = (id + 1) WHERE (id = 1)"},
		{&Delete{Table: "users"}, "DELETE FROM users"},
		{&Delete{Table: "users", Where: &IsNull{X: col("name")}}, "DELETE FROM users WHERE (name IS NULL)"},
		{&Begin{}, "BEGIN"},
		{&Commit{}, "COMMIT"},
		{&Rollback{}, "ROLLBACK"},
	}
	for _, c := range cases {
		if got := c.s.String(); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
}

func TestQuoteIdent(t *testing.T) {
	cases := map[string]string{
		"users":  "users",
		"_x1":    "_x1",
		"Users":  `"Users"`,
		"order":  `"order"`,
		"my col": `"my col"`,
		`a"b`:    `"a""b"`,
		"1a":     `"1a"`,
	}
	for in, want := range cases {
		if got := QuoteIdent(in); got != want {
			t.Errorf("QuoteIdent(%q) = %s, want %s", in, got, want)
		}
	}
}
