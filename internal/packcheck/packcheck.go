// Package packcheck tests a view pack against a database: its fixture by
// default, or a real database. It is what `sqlite-mcp check-pack` runs, so a
// pack's own repository can run it in CI.
package packcheck

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mattn/go-sqlite3"

	"github.com/bendrucker/sqlite-mcp/internal/pack"
	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
	"github.com/bendrucker/sqlite-mcp/internal/snapshot"
)

// Report is the result of checking a pack.
type Report struct {
	Pack     string `json:"pack"`
	Database string `json:"database"`
	// Status is what the server would report for the pack on this database.
	Status *sandbox.PackStatus `json:"status"`
	// Unrequired lists table.column pairs that the match query or a view
	// reads but requires doesn't list.
	Unrequired []string `json:"unrequired_reads,omitempty"`
	// Unread lists required table.column pairs that nothing reads. They are
	// allowed, but usually mean requires has drifted from the views.
	Unread []string `json:"unread_requires,omitempty"`
}

// OK reports whether the pack applied and requires covers every read.
func (r Report) OK() bool {
	return r.Status != nil && r.Status.Error == "" && len(r.Unrequired) == 0
}

// Check applies p to a snapshot of db. With db empty, it builds a database
// from the pack's testdata/schema.sql and, if present, testdata/seed.sql.
func Check(ctx context.Context, p *pack.Pack, db string) (Report, error) {
	r := Report{Pack: p.Name, Database: db}
	if db == "" {
		fixture, cleanup, err := Fixture(p.Dir)
		if err != nil {
			return r, err
		}
		defer cleanup()
		db, r.Database = fixture, filepath.Join(p.Dir, "testdata")
	}

	// Two snapshots: one set up exactly as the server would, one with plain
	// views and a recording authorizer. Neither touches db itself.
	applied, err := snapshot.Take(ctx, db)
	if err != nil {
		return r, err
	}
	defer applied.Close()
	res, err := sandbox.Apply(ctx, applied.Conn, sandbox.Setup{Pack: p})
	if err != nil {
		return r, err
	}
	r.Status = res.Pack

	recorded, err := snapshot.Take(ctx, db)
	if err != nil {
		return r, err
	}
	defer recorded.Close()
	reads, err := recordReads(ctx, recorded.Conn, p)
	if err != nil {
		return r, err
	}

	required := map[string]bool{}
	for table, cols := range p.Requires {
		for _, c := range cols {
			required[strings.ToLower(table+"."+c)] = true
		}
	}
	for _, read := range slices.Sorted(maps.Keys(reads)) {
		if !required[read] {
			r.Unrequired = append(r.Unrequired, read)
		}
	}
	for _, req := range slices.Sorted(maps.Keys(required)) {
		if !reads[req] {
			r.Unread = append(r.Unread, req)
		}
	}
	return r, nil
}

// recordReads creates the pack's views as plain temp views and records every
// column of main that the match query and each view read. SQLite reports a
// read through a view as a read of the table beneath it, so views built on
// other views resolve to base columns.
func recordReads(ctx context.Context, conn *sql.Conn, p *pack.Pack) (map[string]bool, error) {
	for _, v := range p.Views {
		if _, err := conn.ExecContext(ctx, "CREATE TEMP VIEW "+sandbox.Quote(v.Name)+" AS "+v.SQL); err != nil {
			// Apply reports why; reads of the views that did create still count.
			continue
		}
	}

	reads := map[string]bool{}
	record := func(action int, table, column, db string) int {
		// The schema table is always there; reading it needs no entry.
		if action == sqlite3.SQLITE_READ && db == "main" && column != "" && !strings.HasPrefix(strings.ToLower(table), "sqlite_") {
			reads[strings.ToLower(table+"."+column)] = true
		}
		return sqlite3.SQLITE_OK
	}
	if err := conn.Raw(func(dc any) error {
		dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(record)
		return nil
	}); err != nil {
		return nil, err
	}
	defer conn.Raw(func(dc any) error {
		dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil)
		return nil
	})

	queries := []string{p.Match}
	for _, v := range p.Views {
		queries = append(queries, "SELECT * FROM temp."+sandbox.Quote(v.Name))
	}
	for _, q := range queries {
		// Preparing is enough: the authorizer runs at prepare time.
		stmt, err := conn.PrepareContext(ctx, q)
		if err != nil {
			continue
		}
		stmt.Close()
	}
	return reads, nil
}

// Fixture builds a database file from dir/testdata/schema.sql and, if it
// exists, dir/testdata/seed.sql. The cleanup function removes it.
func Fixture(dir string) (string, func(), error) {
	schema, err := os.ReadFile(filepath.Join(dir, "testdata", "schema.sql"))
	if err != nil {
		return "", nil, fmt.Errorf("fixture: %w", err)
	}
	seed, err := os.ReadFile(filepath.Join(dir, "testdata", "seed.sql"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", nil, fmt.Errorf("fixture: %w", err)
	}
	tmp, err := os.MkdirTemp("", "sqlite-mcp-pack-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(tmp) }
	path := filepath.Join(tmp, "fixture.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	defer db.Close()
	for _, f := range []struct {
		name string
		text []byte
	}{{"schema.sql", schema}, {"seed.sql", seed}} {
		if len(f.text) == 0 {
			continue
		}
		if _, err := db.Exec(string(f.text)); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("fixture: testdata/%s: %w", f.name, err)
		}
	}
	return path, cleanup, nil
}
