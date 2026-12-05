package memories

import (
	"context"
	"database/sql"
)

// rowQueryer is what a database, a connection and a transaction share.
type rowQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// collect runs a query and scans every row. The rows are closed before it
// returns, so a transaction can run its next statement, and an error that ended
// the iteration early is reported instead of passing for a short result.
func collect[T any](ctx context.Context, q rowQueryer, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanString(rows *sql.Rows) (string, error) {
	var s string
	err := rows.Scan(&s)
	return s, err
}

// hasTable reports whether a SQLite database has a table of that name.
func hasTable(ctx context.Context, q rowQueryer, name string) (bool, error) {
	found, err := collect(ctx, q, scanString, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name)
	return len(found) > 0, err
}
