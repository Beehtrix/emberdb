package emberdb

import (
	"strings"

	"github.com/retgere5/emberdb/pkg/sql"
)

// The planner decides how a statement reaches the rows of its table. Rows
// are stored in primary key order, so a WHERE clause that pins the key to
// one value needs a single lookup, and one that bounds the key needs only
// the rows between the bounds. Anything else scans the whole table.
//
// The planner only narrows down which rows to look at. The executor still
// checks the whole WHERE clause on every row it gets, so a plan never
// changes which rows come back, only how much work it takes. It can decide
// whether an expression that fails, such as a division by zero, is evaluated
// at all, since expressions only see the rows the plan reads.

// Access paths.
const (
	accessScan   = iota // every row of the table
	accessPoint         // the row whose key equals eq
	accessPoints        // the rows whose keys are in the list
	accessRange         // the rows whose key lies between lo and hi
)

type access struct {
	kind           int
	eq, lo, hi     sql.Expr   // constants; lo and hi may be nil for an open end
	list           []sql.Expr // constants
	loIncl, hiIncl bool
}

// chooseAccess picks the access path for a WHERE clause. It looks at the
// terms joined by AND at the top of the clause, and uses those that compare
// the primary key column itself with constants: expressions without column
// references, such as 5, ? or ? + 1. One key is best, then a list of keys
// from IN, then a range from comparisons and BETWEEN.
func chooseAccess(t *table, where sql.Expr) access {
	a := access{kind: accessScan}
	if t.pk < 0 {
		return a
	}
	key := t.cols[t.pk].name
	var list []sql.Expr
	for _, term := range conjuncts(where) {
		switch e := term.(type) {
		case *sql.In:
			if list == nil && !e.Not && isColumn(e.X, key) && constants(e.List...) {
				list = e.List
			}
		case *sql.Between:
			if !e.Not && isColumn(e.X, key) && constants(e.Lo, e.Hi) {
				if a.lo == nil {
					a.lo, a.loIncl = e.Lo, true
				}
				if a.hi == nil {
					a.hi, a.hiIncl = e.Hi, true
				}
			}
		case *sql.Binary:
			op, val, ok := keyComparison(e, key)
			if !ok {
				continue
			}
			switch op {
			case sql.OpEq:
				return access{kind: accessPoint, eq: val}
			case sql.OpGt, sql.OpGe:
				if a.lo == nil {
					a.lo, a.loIncl = val, op == sql.OpGe
				}
			case sql.OpLt, sql.OpLe:
				if a.hi == nil {
					a.hi, a.hiIncl = val, op == sql.OpLe
				}
			}
		}
	}
	if list != nil {
		return access{kind: accessPoints, list: list}
	}
	if a.lo != nil || a.hi != nil {
		a.kind = accessRange
	}
	return a
}

// constants reports whether none of the expressions refers to a column.
func constants(es ...sql.Expr) bool {
	for _, e := range es {
		if hasColumnRef(e) {
			return false
		}
	}
	return true
}

// conjuncts splits a WHERE clause at its top-level ANDs.
func conjuncts(e sql.Expr) []sql.Expr {
	if b, ok := e.(*sql.Binary); ok && b.Op == sql.OpAnd {
		return append(conjuncts(b.L), conjuncts(b.R)...)
	}
	if e == nil {
		return nil
	}
	return []sql.Expr{e}
}

// mirrored gives the operator that holds with the operands swapped: 5 < id
// is id > 5.
var mirrored = map[sql.Op]sql.Op{
	sql.OpEq: sql.OpEq, sql.OpLt: sql.OpGt, sql.OpLe: sql.OpGe, sql.OpGt: sql.OpLt, sql.OpGe: sql.OpLe,
}

// keyComparison recognises key OP constant and constant OP key, and returns
// the comparison as key OP constant.
func keyComparison(b *sql.Binary, key string) (sql.Op, sql.Expr, bool) {
	flipped, ok := mirrored[b.Op]
	if !ok {
		return 0, nil, false
	}
	switch {
	case isColumn(b.L, key) && !hasColumnRef(b.R):
		return b.Op, b.R, true
	case isColumn(b.R, key) && !hasColumnRef(b.L):
		return flipped, b.L, true
	}
	return 0, nil, false
}

func isColumn(e sql.Expr, name string) bool {
	c, ok := e.(*sql.ColumnRef)
	return ok && c.Name == name
}

// describe writes the access path the way EXPLAIN shows it.
func (a access) describe(t *table) string {
	switch a.kind {
	case accessPoint:
		return "SEARCH " + t.name + " USING PRIMARY KEY (" + sql.QuoteIdent(t.cols[t.pk].name) + " = " + a.eq.String() + ")"
	case accessPoints:
		items := make([]string, len(a.list))
		for i, e := range a.list {
			items[i] = e.String()
		}
		return "SEARCH " + t.name + " USING PRIMARY KEY (" + sql.QuoteIdent(t.cols[t.pk].name) + " IN (" + strings.Join(items, ", ") + "))"
	case accessRange:
		key := sql.QuoteIdent(t.cols[t.pk].name)
		var parts []string
		if a.lo != nil {
			op := " > "
			if a.loIncl {
				op = " >= "
			}
			parts = append(parts, key+op+a.lo.String())
		}
		if a.hi != nil {
			op := " < "
			if a.hiIncl {
				op = " <= "
			}
			parts = append(parts, key+op+a.hi.String())
		}
		return "SEARCH " + t.name + " USING PRIMARY KEY (" + strings.Join(parts, " AND ") + ")"
	}
	return "SCAN " + t.name
}

// needsSort reports whether a SELECT has to sort its rows. Every access path
// yields rows in primary key order, so ORDER BY the key, ascending, comes
// for free, unless the name is the alias of some other result column.
func needsSort(s *sql.Select, t *table) bool {
	if len(s.OrderBy) == 0 {
		return false
	}
	if t == nil || t.pk < 0 || len(s.OrderBy) != 1 || s.OrderBy[0].Desc {
		return true
	}
	c, ok := s.OrderBy[0].Expr.(*sql.ColumnRef)
	if !ok || c.Name != t.cols[t.pk].name {
		return true
	}
	if i := aliasIndex(s, c.Name); i >= 0 && !isColumn(s.Items[i].Expr, c.Name) {
		return true
	}
	return false
}

// keyValue checks that a constant can be a key of t. NULL matches no row;
// a value of the wrong type leaves the plan to a scan, so that evaluating
// the WHERE clause reports the error.
func keyValue(t *table, v interface{}) (ok, none bool) {
	if v == nil {
		return false, true
	}
	_, isInt := v.(int64)
	return isInt == (t.cols[t.pk].typ == sql.TypeInteger), false
}
