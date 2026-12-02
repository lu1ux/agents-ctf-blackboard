package store

import (
	"context"
	"database/sql"
)

// Querier is satisfied by both *sql.DB and *sql.Tx so every query helper
// can run standalone or inside a service transaction.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// nullID maps an int64 that may be NULL (0 → NULL).
func nullID(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// idFromNull reads a nullable INTEGER FK into int64 (NULL → 0).
func idFromNull(ns sql.NullInt64) int64 {
	if !ns.Valid {
		return 0
	}
	return ns.Int64
}

// strFromNull reads a nullable TEXT column into string.
func strFromNull(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return ns.String
}
