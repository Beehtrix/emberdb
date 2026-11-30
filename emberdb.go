// Package emberdb is an embedded SQL database: tables of INTEGER and TEXT
// columns in a single crash-safe file, with no dependencies outside the
// standard library.
//
//	d, err := emberdb.Open("shop.db")
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer d.Close()
//	_, err = d.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL)")
//	_, err = d.Exec("INSERT INTO items (name) VALUES (?)", "lamp")
//	res, err := d.Exec("SELECT id, name FROM items WHERE id >= ?", 1)
//
// Statements are parsed by package sql and run on the transactions of
// package db. Each statement runs in a transaction of its own unless BEGIN
// has opened one. A DB is meant for one goroutine at a time.
package emberdb

import (
	"errors"
	"fmt"
	"math"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

// DB is an open database.
type DB struct {
	kv *db.DB
	tx *db.Tx // the transaction BEGIN opened, if any
}

// Result is what a statement gives back: the columns and rows of a SELECT,
// or the number of rows an INSERT, UPDATE or DELETE changed. Values are nil
// for NULL, int64 or string.
type Result struct {
	Columns      []string
	Rows         [][]interface{}
	RowsAffected int
}

// ErrLocked is returned by Open when the database is already open, in this
// process or another.
var ErrLocked = db.ErrLocked

// Open opens the database at path, creating it if it does not exist. It fails
// with ErrLocked while another DB, in this process or another, has it open.
func Open(path string) (*DB, error) {
	kv, err := db.Open(path, nil)
	if err != nil {
		return nil, err
	}
	return &DB{kv: kv}, nil
}

// Close rolls back an open transaction and closes the database.
func (d *DB) Close() error {
	d.tx = nil // closing the store rolls it back
	return d.kv.Close()
}

// Exec runs one statement. Each ? in it takes the next value from args: an
// integer, a string, or nil for NULL.
func (d *DB) Exec(query string, args ...interface{}) (*Result, error) {
	st, err := sql.Parse(query)
	if err != nil {
		return nil, err
	}
	params, err := bindParams(st, args)
	if err != nil {
		return nil, err
	}
	return d.run(st, params)
}

// ExecScript runs statements separated by semicolons, which take no
// parameters. It stops at the first error; the statements before it keep
// their effect.
func (d *DB) ExecScript(script string) error {
	stmts, err := sql.ParseAll(script)
	if err != nil {
		return err
	}
	for _, st := range stmts {
		if _, err := bindParams(st, nil); err != nil {
			return err
		}
		if _, err := d.run(st, nil); err != nil {
			return err
		}
	}
	return nil
}

// Tables returns the names of the tables, sorted.
func (d *DB) Tables() ([]string, error) {
	var names []string
	err := d.read(func(tx *db.Tx) error {
		tables, err := listTables(tx)
		for _, t := range tables {
			names = append(names, t.name)
		}
		return err
	})
	return names, err
}

// Schema returns the CREATE TABLE statement of a table.
func (d *DB) Schema(name string) (string, error) {
	var s string
	err := d.read(func(tx *db.Tx) error {
		t, err := getTable(tx, name)
		if err == nil {
			s = t.createSQL()
		}
		return err
	})
	return s, err
}

// read runs fn in the open transaction, or in a new one that is rolled back
// afterwards.
func (d *DB) read(fn func(tx *db.Tx) error) error {
	if d.tx != nil {
		return fn(d.tx)
	}
	tx, err := d.kv.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// run runs a statement in the open transaction, or in one of its own that
// is committed if the statement succeeds.
func (d *DB) run(st sql.Stmt, params []interface{}) (*Result, error) {
	switch st.(type) {
	case *sql.Begin:
		if d.tx != nil {
			return nil, errors.New("a transaction is already open")
		}
		tx, err := d.kv.Begin()
		if err != nil {
			return nil, err
		}
		d.tx = tx
		return &Result{}, nil
	case *sql.Commit, *sql.Rollback:
		if d.tx == nil {
			return nil, errors.New("no transaction is open")
		}
		tx := d.tx
		d.tx = nil
		if _, ok := st.(*sql.Commit); ok {
			return &Result{}, tx.Commit()
		}
		return &Result{}, tx.Rollback()
	}
	x := &executor{params: params, maxEntry: d.kv.MaxEntrySize()}
	if d.tx != nil {
		// A statement checks everything before it writes, so one that fails
		// leaves the transaction as it was. An error from storage aborts
		// the transaction instead, and it has to be rolled back.
		x.tx = d.tx
		return x.exec(st)
	}
	tx, err := d.kv.Begin()
	if err != nil {
		return nil, err
	}
	x.tx = tx
	res, err := x.exec(st)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

// bindParams checks that args has a value for every ? of the statement and
// converts the values to int64, string or nil.
func bindParams(st sql.Stmt, args []interface{}) ([]interface{}, error) {
	if n := countParams(st); n != len(args) {
		noun := "parameters"
		if n == 1 {
			noun = "parameter"
		}
		return nil, fmt.Errorf("statement needs %d %s, got %d", n, noun, len(args))
	}
	params := make([]interface{}, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case nil, string, int64:
			params[i] = v
		case int:
			params[i] = int64(v)
		case int8:
			params[i] = int64(v)
		case int16:
			params[i] = int64(v)
		case int32:
			params[i] = int64(v)
		case uint8:
			params[i] = int64(v)
		case uint16:
			params[i] = int64(v)
		case uint32:
			params[i] = int64(v)
		case uint:
			if uint64(v) > math.MaxInt64 {
				return nil, fmt.Errorf("parameter %d is too large", i+1)
			}
			params[i] = int64(v)
		case uint64:
			if v > math.MaxInt64 {
				return nil, fmt.Errorf("parameter %d is too large", i+1)
			}
			params[i] = int64(v)
		default:
			return nil, fmt.Errorf("unsupported parameter type %T (use an integer, a string or nil)", a)
		}
	}
	return params, nil
}

// countParams returns how many ? placeholders a statement has. They are
// numbered from 1 in order, so this is the highest number.
func countParams(st sql.Stmt) int {
	n := 0
	visit := func(e sql.Expr) {
		walkExpr(e, func(e sql.Expr) {
			if p, ok := e.(*sql.Param); ok && p.Index > n {
				n = p.Index
			}
		})
	}
	switch s := st.(type) {
	case *sql.Select:
		for _, item := range s.Items {
			visit(item.Expr)
		}
		visit(s.Where)
		for _, o := range s.OrderBy {
			visit(o.Expr)
		}
		visit(s.Limit)
		visit(s.Offset)
	case *sql.Insert:
		for _, row := range s.Rows {
			for _, e := range row {
				visit(e)
			}
		}
	case *sql.Update:
		for _, a := range s.Set {
			visit(a.Value)
		}
		visit(s.Where)
	case *sql.Delete:
		visit(s.Where)
	}
	// EXPLAIN does not run its statement, so it takes no values.
	return n
}

// walkExpr calls fn for e and every expression inside it.
func walkExpr(e sql.Expr, fn func(sql.Expr)) {
	if e == nil {
		return
	}
	fn(e)
	switch e := e.(type) {
	case *sql.Unary:
		walkExpr(e.X, fn)
	case *sql.Binary:
		walkExpr(e.L, fn)
		walkExpr(e.R, fn)
	case *sql.IsNull:
		walkExpr(e.X, fn)
	}
}
