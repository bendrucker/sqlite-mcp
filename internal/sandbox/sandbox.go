// Package sandbox sets up a snapshot connection, creating pack and config
// views, and then locks it down so that callers can only read.
//
// Apply works in this order:
//
//  1. Limits: no attached databases, bounded string, blob and SQL length.
//     PRAGMA trusted_schema=OFF.
//  2. A setup authorizer: the query allowlist, plus creating and dropping the
//     one temp view or table being set up, writes to the temp schema,
//     savepoints, and PRAGMA query_only=ON. Nothing in main can be written.
//  3. The pack's match query, requires check and views, in a savepoint that
//     rolls back as a whole if any of them fails.
//  4. Config views, in passes until a pass creates nothing new.
//  5. PRAGMA query_only=ON, then the query authorizer: a default-deny
//     authorizer that allows SELECT, column reads, recursive CTEs, an
//     allowlist of functions and a few schema pragmas.
//
// The authorizer is the boundary. The rest narrows what a gap in it would allow.
// Extension loading has no authorizer action, so the binary must be built with
// the sqlite_omit_load_extension tag; see require_omit_load_extension.go.
package sandbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mattn/go-sqlite3"

	"github.com/bendrucker/sqlite-mcp/internal/pack"
)

// View is a named SELECT from config, created as a TEMP VIEW on every snapshot.
type View struct {
	Name string
	SQL  string
}

// ViewStatus reports whether a config view could be created on a snapshot.
type ViewStatus struct {
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}

// PackStatus reports whether a pack applied to a snapshot.
type PackStatus struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Error       string     `json:"error,omitempty"`
	Views       []PackView `json:"views,omitempty"`
}

// PackView is a view a pack created.
type PackView struct {
	Name         string `json:"name"`
	Materialized bool   `json:"materialized,omitempty"`
	Rows         *int64 `json:"rows,omitempty"`
	Deprecated   string `json:"deprecated,omitempty"`
}

// Setup is what Apply creates on a snapshot.
type Setup struct {
	Pack  *pack.Pack
	Views []View
}

// Result reports what Apply created.
type Result struct {
	Pack  *PackStatus  `json:"pack,omitempty"`
	Views []ViewStatus `json:"views,omitempty"`
}

const (
	// MaxLength bounds any string or blob a query can produce.
	MaxLength = 16 << 20
	// MaxSQLLength bounds the text of a single statement.
	MaxSQLLength = 100 << 10
)

// Apply creates the pack's views and the config views, then locks down conn.
// A pack that fails creates none of its views; a config view that fails is
// dropped on its own. Neither prevents the rest of the snapshot from working,
// and both are reported in the result. Apply returns an error only when the
// connection itself can't be set up or ctx ends. After Apply returns, conn
// cannot write, attach, or change settings.
func Apply(ctx context.Context, conn *sql.Conn, s Setup) (Result, error) {
	auth := &setupAuthorizer{}
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF"); err != nil {
		return Result{}, fmt.Errorf("PRAGMA trusted_schema=OFF: %w", err)
	}
	if err := raw(conn, func(c *sqlite3.SQLiteConn) {
		c.SetLimit(sqlite3.SQLITE_LIMIT_ATTACHED, 0)
		c.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, MaxLength)
		c.SetLimit(sqlite3.SQLITE_LIMIT_SQL_LENGTH, MaxSQLLength)
		c.RegisterAuthorizer(auth.authorize)
	}); err != nil {
		return Result{}, err
	}

	var res Result
	if s.Pack != nil {
		st, err := applyPack(ctx, conn, auth, s.Pack)
		if err != nil {
			return Result{}, err
		}
		res.Pack = &st
	}
	res.Views = applyViews(ctx, conn, auth, s.Views)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return Result{}, fmt.Errorf("PRAGMA query_only=ON: %w", err)
	}
	if err := raw(conn, func(c *sqlite3.SQLiteConn) { c.RegisterAuthorizer(Authorize) }); err != nil {
		return Result{}, err
	}
	return res, nil
}

func raw(conn *sql.Conn, fn func(*sqlite3.SQLiteConn)) error {
	return conn.Raw(func(dc any) error {
		fn(dc.(*sqlite3.SQLiteConn))
		return nil
	})
}

const savepoint = "sqlite_mcp_pack"

// applyPack creates every pack view or none. A pack that doesn't fit the
// database is reported in the status; the error is for a connection that
// can no longer be trusted to be in a known state.
func applyPack(ctx context.Context, conn *sql.Conn, auth *setupAuthorizer, p *pack.Pack) (PackStatus, error) {
	st := PackStatus{Name: p.Name, Description: p.Description}
	if _, err := conn.ExecContext(ctx, "SAVEPOINT "+savepoint); err != nil {
		return st, err
	}
	views, err := createPack(ctx, conn, auth, p)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return st, ctxErr
		}
		if _, rbErr := conn.ExecContext(ctx, "ROLLBACK TO "+savepoint); rbErr != nil {
			return st, fmt.Errorf("rolling back pack %s: %w", p.Name, rbErr)
		}
		st.Error = err.Error()
	} else {
		st.Views = views
	}
	if _, err := conn.ExecContext(ctx, "RELEASE "+savepoint); err != nil {
		return st, err
	}
	return st, nil
}

func createPack(ctx context.Context, conn *sql.Conn, auth *setupAuthorizer, p *pack.Pack) ([]PackView, error) {
	if err := match(ctx, conn, p.Match); err != nil {
		return nil, err
	}
	if err := requires(ctx, conn, p.Requires); err != nil {
		return nil, err
	}
	views := make([]PackView, 0, len(p.Views))
	for _, v := range p.Views {
		pv, err := createPackView(ctx, conn, auth, v)
		if err != nil {
			return nil, fmt.Errorf("view %s: %w", v.Name, err)
		}
		views = append(views, pv)
	}
	return views, nil
}

func match(ctx context.Context, conn *sql.Conn, q string) error {
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return fmt.Errorf("match: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("match: %w", err)
		}
		return errors.New("did not match this database: the match query returned no rows")
	}
	return nil
}

func requires(ctx context.Context, conn *sql.Conn, tables map[string][]string) error {
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		cols := tables[table]
		if len(cols) == 0 {
			cols = []string{"rowid"}
		}
		for _, col := range cols {
			// Qualified, so a missing column is an error rather than a string:
			// SQLite reads an unresolved double-quoted name as a literal.
			q := "SELECT t." + Quote(col) + " FROM main." + Quote(table) + " AS t LIMIT 0"
			rows, err := conn.QueryContext(ctx, q)
			if err != nil {
				return fmt.Errorf("requires %s.%s: %w", table, col, err)
			}
			rows.Close()
		}
	}
	return nil
}

func createPackView(ctx context.Context, conn *sql.Conn, auth *setupAuthorizer, v pack.View) (PackView, error) {
	pv := PackView{Name: v.Name, Materialized: v.Materialize, Deprecated: v.Deprecated}
	if err := checkName(ctx, conn, v.Name); err != nil {
		return pv, err
	}
	if !v.Materialize {
		return pv, createView(ctx, conn, auth, View{Name: v.Name, SQL: v.SQL})
	}
	auth.allow(v.Name)
	defer auth.allow("")
	// The newline keeps a trailing line comment in the view from swallowing
	// the closing parenthesis.
	q := "CREATE TEMP TABLE " + Quote(v.Name) + " AS SELECT * FROM (\n" + v.SQL + "\n) LIMIT " + strconv.Itoa(v.MaxRows+1)
	if _, err := conn.ExecContext(ctx, q); err != nil {
		return pv, err
	}
	var n int64
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM temp."+Quote(v.Name)).Scan(&n); err != nil {
		return pv, err
	}
	if n > int64(v.MaxRows) {
		return pv, fmt.Errorf("exceeded %d rows; raise max_rows in its materialize header if the data really is that large", v.MaxRows)
	}
	pv.Rows = &n
	return pv, nil
}

// applyViews creates config views in passes, so a view can select from
// another whatever their names. A view that still fails when a pass creates
// nothing new is reported with its last error.
func applyViews(ctx context.Context, conn *sql.Conn, auth *setupAuthorizer, views []View) []ViewStatus {
	pending := slices.Clone(views)
	slices.SortFunc(pending, func(a, b View) int { return strings.Compare(a.Name, b.Name) })
	errs := map[string]error{}
	for len(pending) > 0 && ctx.Err() == nil {
		var next []View
		for _, v := range pending {
			err := checkName(ctx, conn, v.Name)
			if err == nil {
				err = createView(ctx, conn, auth, v)
			}
			if err != nil {
				errs[v.Name] = err
				next = append(next, v)
				continue
			}
			delete(errs, v.Name)
		}
		if len(next) == len(pending) {
			break
		}
		pending = next
	}
	statuses := make([]ViewStatus, 0, len(views))
	for _, v := range views {
		st := ViewStatus{Name: v.Name}
		if err := errs[v.Name]; err != nil {
			st.Error = err.Error()
		}
		statuses = append(statuses, st)
	}
	slices.SortFunc(statuses, func(a, b ViewStatus) int { return strings.Compare(a.Name, b.Name) })
	return statuses
}

// createView creates v and checks it, dropping it if the check fails.
func createView(ctx context.Context, conn *sql.Conn, auth *setupAuthorizer, v View) error {
	auth.allow(v.Name)
	defer auth.allow("")
	if _, err := conn.ExecContext(ctx, "CREATE TEMP VIEW "+Quote(v.Name)+" AS "+v.SQL); err != nil {
		return err
	}
	// CREATE VIEW does not resolve every column, so query it once.
	rows, err := conn.QueryContext(ctx, "SELECT * FROM temp."+Quote(v.Name)+" LIMIT 0")
	if err == nil {
		return rows.Close()
	}
	_, _ = conn.ExecContext(ctx, "DROP VIEW IF EXISTS temp."+Quote(v.Name))
	return err
}

// checkName rejects a view whose name matches a table or view in the
// database's own schema. SQLite resolves names case-insensitively and looks
// in temp first, so such a view would silently replace the app's own.
func checkName(ctx context.Context, conn *sql.Conn, name string) error {
	var existing string
	err := conn.QueryRowContext(ctx,
		"SELECT name FROM main.sqlite_schema WHERE type IN ('table', 'view') AND name = ? COLLATE NOCASE", name).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return fmt.Errorf("name matches %q in the database; pick another name", existing)
	}
}

// Quote returns name as a double-quoted SQL identifier.
func Quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
