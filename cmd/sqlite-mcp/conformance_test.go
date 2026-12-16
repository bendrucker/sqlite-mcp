package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	sqlitemcp "github.com/bendrucker/sqlite-mcp/examples/clients/go"
	"github.com/bendrucker/sqlite-mcp/internal/catalog"
	"github.com/bendrucker/sqlite-mcp/internal/config"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

// TestGoClient runs the real server on a socket and calls it with the Go
// client: the wire protocol, error codes and caller scopes end to end.
func TestGoClient(t *testing.T) {
	dir, err := os.MkdirTemp("", "conf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg := &config.Config{
		Socket:       filepath.Join(dir, "run", "s.sock"),
		QueryTimeout: config.Duration{Duration: time.Second},
		MaxRows:      100,
		MaxBytes:     1 << 20,
		Databases: []config.Database{
			{Name: "app", Path: testdb.Create(t)},
			{Name: "hidden", Path: testdb.Create(t)},
		},
		// The test process matches the only caller, which sees one database.
		Callers: []config.Caller{{Name: "test", Databases: []string{"app"}}},
	}
	cat := catalog.New(cfg.Databases)
	t.Cleanup(func() { cat.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, cat, true) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})

	var c *sqlitemcp.Client
	for deadline := time.Now().Add(5 * time.Second); ; {
		if c, err = sqlitemcp.Connect(t.Context(), cfg.Socket); !errors.Is(err, sqlitemcp.ErrNotRunning) || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	dbs, err := c.ListDatabases(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(dbs) != 1 || dbs[0].Name != "app" || dbs[0].SizeBytes == 0 {
		t.Errorf("databases: %+v", dbs)
	}

	res, err := c.Query(t.Context(), "app", "SELECT id, name FROM item ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	big, err := c.Query(t.Context(), "app", "SELECT 9007199254740993 AS n")
	if err != nil || big.Rows[0][0] != json.Number("9007199254740993") {
		t.Errorf("large integer: %+v, %v", big, err)
	}

	type item struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	items, err := sqlitemcp.Scan[item](res)
	if err != nil || len(items) == 0 || items[0].Name == "" {
		t.Errorf("items %+v: %v", items, err)
	}

	desc, err := c.Describe(t.Context(), "app", "item")
	if err != nil || desc.Table == nil || len(desc.Table.Columns) == 0 {
		t.Errorf("describe: %+v, %v", desc, err)
	}

	for _, tc := range []struct {
		db, sql string
		code    sqlitemcp.Code
	}{
		{"hidden", "SELECT 1", sqlitemcp.CodeUnknownDatabase},
		{"app", "DELETE FROM item", sqlitemcp.CodeDenied},
		{"app", "SELEC 1", sqlitemcp.CodeSQLError},
	} {
		if _, err := c.Query(t.Context(), tc.db, tc.sql); !sqlitemcp.HasCode(err, tc.code) {
			t.Errorf("%s on %s: got %v, want %s", tc.sql, tc.db, err, tc.code)
		}
	}
	if _, err := c.Describe(t.Context(), "app", "nope"); !sqlitemcp.HasCode(err, sqlitemcp.CodeUnknownTable) {
		t.Errorf("describe nope: %v", err)
	}

	// Close releases the connection: repeated sessions don't pile up goroutines.
	before := runtime.NumGoroutine()
	for range 20 {
		c, err := sqlitemcp.Connect(t.Context(), cfg.Socket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListDatabases(t.Context()); err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
	time.Sleep(100 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+5 {
		t.Errorf("goroutines grew from %d to %d over 20 sessions", before, after)
	}
}
