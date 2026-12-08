// Package fakedb is a sql.DB without a database. It returns the rows that it
// is given, and records what it was asked.
package fakedb

import (
	"context"
	"fmt"
	"reflect"

	"example.com/sql"
)

// A DB returns Rows, or Err, for every query.
type DB struct {
	Rows [][]any
	Err  error

	LastQuery string // the last query
	Args      []any  // and its arguments
	Closed    bool   // whether its result was closed
}

// Query implements sql.DB.
func (db *DB) Query(ctx context.Context, query string, args ...any) (sql.Rows, error) {
	db.LastQuery, db.Args, db.Closed = query, args, false
	if db.Err != nil {
		return nil, db.Err
	}
	return &rows{db: db, next: db.Rows}, ctx.Err()
}

type rows struct {
	db   *DB
	row  []any
	next [][]any
}

func (r *rows) Next() bool {
	if len(r.next) == 0 {
		return false
	}
	r.row, r.next = r.next[0], r.next[1:]
	return true
}

func (r *rows) Scan(dest ...any) error {
	if len(dest) != len(r.row) {
		return fmt.Errorf("scanning %d columns into %d variables", len(r.row), len(dest))
	}
	for i, d := range dest {
		to := reflect.ValueOf(d).Elem()
		if r.row[i] == nil {
			to.SetZero()
			continue
		}
		from := reflect.ValueOf(r.row[i])
		if to.Kind() == reflect.Pointer {
			to.Set(reflect.New(to.Type().Elem()))
			to = to.Elem()
		}
		if from.Type() != to.Type() {
			return fmt.Errorf("cannot scan %s into %s", from.Type(), to.Type())
		}
		to.Set(from)
	}
	return nil
}

func (r *rows) Err() error { return nil }

func (r *rows) Close() error { r.db.Closed = true; return nil }
