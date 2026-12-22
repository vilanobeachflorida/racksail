// Package storetest helps test what the panel's database keeps.
package storetest

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// Reader runs queries, as the panel's database does.
type Reader interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Plan returns what SQLite does for a query, a line for each step, so a test
// can tell that it uses the index made for it. A query that doesn't still
// finds the right rows, and is slow only on a server that has kept many.
func Plan(t testing.TB, db Reader, query string, args ...any) string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var step string
		if err := rows.Scan(&id, &parent, &unused, &step); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(steps, "\n")
}
