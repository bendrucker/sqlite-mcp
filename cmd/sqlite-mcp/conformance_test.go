package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	sqlitemcp "github.com/bendrucker/sqlite-mcp/clients/go"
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

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, cat, true) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})

	c := sqlitemcp.New(cfg.Socket)
	var dbs []sqlitemcp.Database
	for deadline := time.Now().Add(5 * time.Second); ; {
		if dbs, err = c.ListDatabases(context.Background()); !errors.Is(err, sqlitemcp.ErrNotRunning) || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(dbs) != 1 || dbs[0].Name != "app" || dbs[0].SnapshotTaken == nil {
		t.Errorf("databases: %+v", dbs)
	}

	res, err := c.Query(context.Background(), "app", "SELECT id, name FROM item ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	type item struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	items, err := sqlitemcp.Scan[item](res)
	if err != nil || len(items) == 0 || items[0].Name == "" {
		t.Errorf("items %+v: %v", items, err)
	}

	desc, err := c.Describe(context.Background(), "app", "item")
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
		if _, err := c.Query(context.Background(), tc.db, tc.sql); !sqlitemcp.HasCode(err, tc.code) {
			t.Errorf("%s on %s: got %v, want %s", tc.sql, tc.db, err, tc.code)
		}
	}
	if _, err := c.Describe(context.Background(), "app", "nope"); !sqlitemcp.HasCode(err, sqlitemcp.CodeUnknownTable) {
		t.Errorf("describe nope: %v", err)
	}
}
