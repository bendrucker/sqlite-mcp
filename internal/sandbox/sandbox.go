// Package sandbox locks down a snapshot connection so that callers can only read.
//
// The layers, in the order they are applied:
//
//  1. Configured views are created as TEMP VIEWs while the connection is still open.
//  2. PRAGMA trusted_schema=OFF and PRAGMA query_only=ON.
//  3. Limits: no attached databases, bounded string, blob and SQL length.
//  4. A default-deny authorizer that allows SELECT, column reads, recursive
//     CTEs, an allowlist of functions and a few schema pragmas.
//
// The authorizer is the boundary. The rest narrows what a gap in it would allow.
// Extension loading has no authorizer action, so the binary must be built with
// the sqlite_omit_load_extension tag; see require_omit_load_extension.go.
package sandbox

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/mattn/go-sqlite3"
)

// View is a named SELECT created as a TEMP VIEW on every snapshot.
type View struct {
	Name string
	SQL  string
}

// ViewStatus reports whether a view could be created on a snapshot.
type ViewStatus struct {
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}

const (
	// MaxLength bounds any string or blob a query can produce.
	MaxLength = 16 << 20
	// MaxSQLLength bounds the text of a single statement.
	MaxSQLLength = 100 << 10
)

// Apply creates views and then locks down conn. A view that fails is dropped
// and reported; it does not prevent the rest of the snapshot from working.
// After Apply returns, conn cannot write, attach, or change settings.
func Apply(ctx context.Context, conn *sql.Conn, views []View) ([]ViewStatus, error) {
	slices.SortFunc(views, func(a, b View) int { return strings.Compare(a.Name, b.Name) })
	statuses := make([]ViewStatus, 0, len(views))
	for _, v := range views {
		status := ViewStatus{Name: v.Name}
		if err := createView(ctx, conn, v); err != nil {
			status.Error = err.Error()
			_, _ = conn.ExecContext(ctx, "DROP VIEW IF EXISTS temp."+Quote(v.Name))
		}
		statuses = append(statuses, status)
	}

	for _, pragma := range []string{"PRAGMA trusted_schema=OFF", "PRAGMA query_only=ON"} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}

	err := conn.Raw(func(dc any) error {
		c := dc.(*sqlite3.SQLiteConn)
		c.SetLimit(sqlite3.SQLITE_LIMIT_ATTACHED, 0)
		c.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, MaxLength)
		c.SetLimit(sqlite3.SQLITE_LIMIT_SQL_LENGTH, MaxSQLLength)
		c.RegisterAuthorizer(Authorize)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return statuses, nil
}

func createView(ctx context.Context, conn *sql.Conn, v View) error {
	if _, err := conn.ExecContext(ctx, "CREATE TEMP VIEW "+Quote(v.Name)+" AS "+v.SQL); err != nil {
		return err
	}
	// CREATE VIEW does not resolve every column, so query it once.
	rows, err := conn.QueryContext(ctx, "SELECT * FROM temp."+Quote(v.Name)+" LIMIT 0")
	if err != nil {
		return err
	}
	return rows.Close()
}

// Quote returns name as a double-quoted SQL identifier.
func Quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
