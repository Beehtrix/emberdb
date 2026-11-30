package emberdb

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/retgere5/emberdb/pkg/sql"
)

// function describes a function emberdb knows: how many arguments it takes
// (at least that many when atLeast is set), and whether it is an aggregate,
// computed over many rows rather than one.
type function struct {
	args      int
	atLeast   bool
	aggregate bool
}

var functions = map[string]function{
	"count": {args: 1, aggregate: true},
	"sum":   {args: 1, aggregate: true},
	"min":   {args: 1, aggregate: true},
	"max":   {args: 1, aggregate: true},

	"length":   {args: 1},
	"lower":    {args: 1},
	"upper":    {args: 1},
	"abs":      {args: 1},
	"coalesce": {args: 1, atLeast: true},
}

func isAggregate(e sql.Expr) bool {
	c, ok := e.(*sql.FuncCall)
	return ok && functions[c.Name].aggregate
}

// checkCalls checks every function call of a statement before anything
// runs: that the function exists, that it gets the arguments it takes, and
// that aggregates appear only where a SELECT can compute them.
func checkCalls(st sql.Stmt) error {
	if e, ok := st.(*sql.Explain); ok {
		st = e.Stmt
	}
	var err error
	eachExpr(st, func(e sql.Expr, place string) {
		if err == nil {
			err = checkExpr(e, place, false)
		}
	})
	return err
}

func checkExpr(e sql.Expr, place string, inAggregate bool) error {
	if c, ok := e.(*sql.FuncCall); ok {
		f, known := functions[c.Name]
		switch {
		case !known:
			return fmt.Errorf("no such function: %s", c.Name)
		case c.Star && c.Name != "count":
			return errors.New("only count can take *")
		case c.Star:
		case c.Name == "count" && len(c.Args) != 1:
			return errors.New("count takes one argument, or *")
		case len(c.Args) < f.args || !f.atLeast && len(c.Args) > f.args:
			if f.atLeast {
				return fmt.Errorf("%s takes at least one argument", c.Name)
			}
			return fmt.Errorf("%s takes one argument", c.Name)
		}
		if f.aggregate {
			if place != "" {
				return fmt.Errorf("aggregate functions are not allowed in %s", place)
			}
			if inAggregate {
				return errors.New("aggregate functions cannot be nested")
			}
			inAggregate = true
		}
	}
	for _, c := range children(e) {
		if err := checkExpr(c, place, inAggregate); err != nil {
			return err
		}
	}
	return nil
}

// evalScalar calls a function that is not an aggregate. COALESCE stops at
// its first argument that is not NULL, so the arguments after it are not
// evaluated, as with AND and OR.
func evalScalar(c *sql.FuncCall, en *env) (interface{}, error) {
	if c.Name == "coalesce" {
		for _, a := range c.Args {
			v, err := eval(a, en)
			if err != nil || v != nil {
				return v, err
			}
		}
		return nil, nil
	}
	x, err := eval(c.Args[0], en)
	if err != nil || x == nil {
		return nil, err
	}
	switch c.Name {
	case "length", "lower", "upper":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply %s to %s", c.Name, typeName(x))
		}
		switch c.Name {
		case "length":
			return int64(utf8.RuneCountInString(s)), nil
		case "lower":
			return strings.ToLower(s), nil
		}
		return strings.ToUpper(s), nil
	case "abs":
		n, ok := x.(int64)
		if !ok {
			return nil, fmt.Errorf("cannot apply abs to %s", typeName(x))
		}
		if n == math.MinInt64 {
			return nil, errOverflow
		}
		if n < 0 {
			return -n, nil
		}
		return n, nil
	}
	return nil, fmt.Errorf("no such function: %s", c.Name)
}

// isAggregateQuery reports whether a SELECT works on groups of rows: it has
// GROUP BY or HAVING, or an aggregate function in its results or ORDER BY.
// Without GROUP BY, all its rows form one group.
func isAggregateQuery(s *sql.Select) bool {
	if len(s.GroupBy) > 0 || s.Having != nil {
		return true
	}
	found := false
	visit := func(e sql.Expr) {
		walkExpr(e, func(e sql.Expr) {
			if isAggregate(e) {
				found = true
			}
		})
	}
	for _, item := range s.Items {
		visit(item.Expr)
	}
	for _, o := range s.OrderBy {
		visit(o.Expr)
	}
	return found
}

// checkGrouping checks that an aggregate query only uses columns in ways
// that have one value per group: inside an aggregate function, or as part of
// an expression that matches one of GROUP BY. Every expression of a group is
// then evaluated on the group's first row.
func checkGrouping(s *sql.Select, t *table) error {
	keys := map[string]bool{}
	for _, g := range s.GroupBy {
		keys[g.String()] = true
	}
	var check func(e sql.Expr) error
	check = func(e sql.Expr) error {
		if e == nil || keys[e.String()] || isAggregate(e) {
			return nil
		}
		if c, ok := e.(*sql.ColumnRef); ok {
			if t == nil {
				return fmt.Errorf("no such column: %s", c.Name)
			}
			if _, exists := t.column(c.Name); !exists {
				return fmt.Errorf("no such column: %s", c.Name)
			}
			return fmt.Errorf("column %s must appear in GROUP BY or be used in an aggregate function", c.Name)
		}
		for _, c := range children(e) {
			if err := check(c); err != nil {
				return err
			}
		}
		return nil
	}
	if s.Star {
		for _, c := range t.cols {
			if err := check(&sql.ColumnRef{Name: c.name}); err != nil {
				return err
			}
		}
	}
	for _, item := range s.Items {
		if err := check(item.Expr); err != nil {
			return err
		}
	}
	if err := check(s.Having); err != nil {
		return err
	}
	for _, o := range s.OrderBy {
		if _, ok := o.Expr.(*sql.IntLit); ok {
			continue // a position in the results, which are checked above
		}
		if c, ok := o.Expr.(*sql.ColumnRef); ok && aliasIndex(s, c.Name) >= 0 {
			continue
		}
		if err := check(o.Expr); err != nil {
			return err
		}
	}
	return nil
}

// aggregation sorts the rows of a SELECT into groups and computes the
// aggregate functions of each.
type aggregation struct {
	s      *sql.Select
	calls  []*sql.FuncCall // the aggregate calls of the results, HAVING and ORDER BY
	groups map[string]*group
}

type group struct {
	keys  []interface{} // the values of the GROUP BY expressions
	row   []interface{} // the group's first row
	state []aggState    // one per call
}

// aggState is one aggregate function partway through a group: the number of
// values it has counted, and the sum, minimum or maximum so far.
type aggState struct {
	n   int64
	val interface{}
}

func newAggregation(s *sql.Select) *aggregation {
	a := &aggregation{s: s, groups: map[string]*group{}}
	collect := func(e sql.Expr) {
		walkExpr(e, func(e sql.Expr) {
			if isAggregate(e) {
				a.calls = append(a.calls, e.(*sql.FuncCall))
			}
		})
	}
	for _, item := range s.Items {
		collect(item.Expr)
	}
	collect(s.Having)
	for _, o := range s.OrderBy {
		collect(o.Expr)
	}
	return a
}

// add puts a row into its group.
func (a *aggregation) add(en *env) error {
	keys := make([]interface{}, len(a.s.GroupBy))
	for i, g := range a.s.GroupBy {
		v, err := eval(g, en)
		if err != nil {
			return err
		}
		keys[i] = v
	}
	id := string(encodeRow(keys))
	g := a.groups[id]
	if g == nil {
		g = &group{keys: keys, row: en.row, state: make([]aggState, len(a.calls))}
		a.groups[id] = g
	}
	for i, c := range a.calls {
		if err := g.state[i].add(c, en); err != nil {
			return err
		}
	}
	return nil
}

func (s *aggState) add(c *sql.FuncCall, en *env) error {
	if c.Star {
		s.n++
		return nil
	}
	v, err := eval(c.Args[0], en)
	if err != nil || v == nil {
		return err // aggregates skip NULLs
	}
	s.n++
	switch c.Name {
	case "sum":
		n, ok := v.(int64)
		if !ok {
			return fmt.Errorf("cannot apply sum to %s", typeName(v))
		}
		if s.val == nil {
			s.val = n
			return nil
		}
		sum, err := arith(sql.OpAdd, s.val.(int64), n)
		if err != nil {
			return err
		}
		s.val = sum
	case "min", "max":
		if s.val == nil {
			s.val = v
			return nil
		}
		cmp, err := compareValues(v, s.val)
		if err != nil {
			return err
		}
		if c.Name == "min" && cmp < 0 || c.Name == "max" && cmp > 0 {
			s.val = v
		}
	}
	return nil
}

// result returns the groups ordered by their GROUP BY values, with NULL
// first, and each group's environment for evaluating expressions on it.
// Without GROUP BY there is always one group, even without rows, since
// SELECT count(*) of nothing is a row that says 0.
func (a *aggregation) result(t *table, params []interface{}) []*env {
	if len(a.s.GroupBy) == 0 && len(a.groups) == 0 {
		a.groups[""] = &group{state: make([]aggState, len(a.calls))}
	}
	list := make([]*group, 0, len(a.groups))
	for _, g := range a.groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		for k := range list[i].keys {
			if c := orderValues(list[i].keys[k], list[j].keys[k]); c != 0 {
				return c < 0
			}
		}
		return false
	})
	envs := make([]*env, len(list))
	for i, g := range list {
		vals := make(map[*sql.FuncCall]interface{}, len(a.calls))
		for k, c := range a.calls {
			if c.Name == "count" {
				vals[c] = g.state[k].n
			} else {
				vals[c] = g.state[k].val
			}
		}
		envs[i] = &env{t: t, row: g.row, params: params, aggs: vals}
	}
	return envs
}

// orderValues orders any two values: NULL first, then integers, then text.
func orderValues(a, b interface{}) int {
	rank := func(v interface{}) int {
		switch v.(type) {
		case nil:
			return 0
		case int64:
			return 1
		}
		return 2
	}
	if ra, rb := rank(a), rank(b); ra != rb || ra == 0 {
		return ra - rb
	}
	c, _ := compareValues(a, b)
	return c
}
