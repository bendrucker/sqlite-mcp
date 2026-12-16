package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bendrucker/sqlite-mcp/internal/catalog"
	"github.com/bendrucker/sqlite-mcp/internal/config"
	"github.com/bendrucker/sqlite-mcp/internal/pack"
	"github.com/bendrucker/sqlite-mcp/internal/querylog"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

func session(t *testing.T, maxRows, maxBytes int) (*mcp.ClientSession, string) {
	t.Helper()
	ctx := context.Background()
	p, err := pack.Load(filepath.Join("..", "..", "examples", "pack"))
	if err != nil {
		t.Fatal(err)
	}
	cat := catalog.New([]config.Database{{
		Name:      "app",
		Path:      testdb.Create(t),
		NotesText: "# Bike parts inventory\n\nCounts live in item_value.",
		PackData:  p,
		Views:     map[string]string{"names": "SELECT name FROM items"},
	}})
	t.Cleanup(func() { cat.Close() })
	cat.RefreshAll(ctx)

	logPath := filepath.Join(t.TempDir(), "q.jsonl")
	log, err := querylog.Open(logPath, querylog.DefaultMaxSize)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })

	server := mcp.NewServer(&mcp.Implementation{Name: "sqlite-mcp", Version: "test"}, nil)
	(&Tools{Catalog: cat, Log: log, Timeout: time.Second, MaxRows: maxRows, MaxBytes: maxBytes}).Register(server)

	st, ct := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, logPath
}

func call[T any](t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (T, *mcp.CallToolResult) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, res
}

func TestListDatabases(t *testing.T) {
	cs, _ := session(t, 200, 256<<10)
	out, res := call[ListOutput](t, cs, "list_databases", nil)
	if res.IsError || len(out.Databases) != 1 {
		t.Fatalf("%+v", res)
	}
	db := out.Databases[0]
	if db.Name != "app" || db.Notes != "Bike parts inventory" || db.TakenAt == nil || db.SizeBytes == 0 || len(db.Views) != 1 || db.Pack == nil || len(db.Pack.Views) != 2 {
		t.Errorf("%+v", db)
	}
}

func TestDescribe(t *testing.T) {
	cs, _ := session(t, 200, 256<<10)
	out, res := call[DescribeOutput](t, cs, "describe", map[string]any{"db": "app"})
	if res.IsError {
		t.Fatal(res.Content)
	}
	if !strings.Contains(out.Notes, "item_value") {
		t.Errorf("notes: %q", out.Notes)
	}
	found := map[string]Object{}
	for _, o := range out.Objects {
		found[o.Name] = o
	}
	if found["item"].Rows == nil || *found["item"].Rows != 2 || found["names"].Type != "view" || found["item_value_item"].Type != "index" {
		t.Errorf("objects: %+v", out.Objects)
	}
	if o := found["items"]; o.Type != "view" || o.Source != "pack" || !o.Materialized || o.Rows == nil || *o.Rows != 2 {
		t.Errorf("materialized pack view: %+v", o)
	}
	if o := found["item_fields"]; o.Source != "pack" || o.Materialized {
		t.Errorf("pack view: %+v", o)
	}
	if found["names"].Source != "config" || found["item"].Source != "" {
		t.Errorf("sources: %+v", out.Objects)
	}
	if out.Pack == nil || out.Pack.Name != "inventory" || !strings.Contains(out.PackNotes, "Inventory views") {
		t.Errorf("pack: %+v %q", out.Pack, out.PackNotes)
	}

	out, res = call[DescribeOutput](t, cs, "describe", map[string]any{"db": "app", "table": "item_value"})
	if res.IsError {
		t.Fatal(res.Content)
	}
	tbl := out.Table
	if len(tbl.Columns) != 3 || len(tbl.Indexes) != 1 || tbl.Indexes[0].Columns[0] != "item_id" || len(tbl.ForeignKeys) != 2 || *tbl.Rows != 4 {
		t.Errorf("table: %+v", tbl)
	}

	out, res = call[DescribeOutput](t, cs, "describe", map[string]any{"db": "app", "table": "names"})
	if res.IsError || out.Table.Type != "view" || len(out.Table.Columns) != 1 {
		t.Errorf("view: %+v %+v", res, out.Table)
	}

	_, res = call[DescribeOutput](t, cs, "describe", map[string]any{"db": "app", "table": "nope"})
	if !res.IsError {
		t.Error("missing table")
	}
}

func TestQuery(t *testing.T) {
	cs, logPath := session(t, 200, 256<<10)
	out, res := call[QueryOutput](t, cs, "query", map[string]any{"db": "app", "sql": "SELECT id, name, photo, created FROM item ORDER BY id"})
	if res.IsError {
		t.Fatal(res.Content)
	}
	if out.RowCount != 2 || out.Truncated || len(out.Columns) != 4 {
		t.Fatalf("%+v", out)
	}
	blob, _ := out.Rows[0][2].(map[string]any)
	if blob["blob_bytes"] != float64(8) || blob["content_type"] != "image/png" || out.Rows[1][2] != nil {
		t.Errorf("blob: %v", out.Rows)
	}

	_, res = call[QueryOutput](t, cs, "query", map[string]any{"db": "app", "sql": "DELETE FROM item"})
	if !res.IsError {
		t.Error("write succeeded")
	}
	_, res = call[QueryOutput](t, cs, "query", map[string]any{"db": "nope", "sql": "SELECT 1"})
	if !res.IsError {
		t.Error("unknown database")
	}
	_, res = call[QueryOutput](t, cs, "query", map[string]any{"db": "app", "sql": "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c"})
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "exceeded") {
		t.Errorf("timeout: %+v", res.Content)
	}

	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "\n"); n != 4 {
		t.Errorf("log has %d lines", n)
	}
	if !strings.Contains(string(b), `"error":"not authorized"`) {
		t.Errorf("log: %s", b)
	}
}

func TestQueryCaps(t *testing.T) {
	cs, _ := session(t, 5, 300)
	gen := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1000) SELECT x, printf('%050d', x) FROM c"

	out, _ := call[QueryOutput](t, cs, "query", map[string]any{"db": "app", "sql": gen, "max_rows": 3})
	if out.RowCount != 3 || !out.Truncated || !strings.Contains(out.TruncatedReason, "3 rows") {
		t.Errorf("max_rows: %+v", out)
	}
	out, _ = call[QueryOutput](t, cs, "query", map[string]any{"db": "app", "sql": gen, "max_rows": 500})
	if out.RowCount > 5 || !out.Truncated {
		t.Errorf("ceiling: %+v", out)
	}
	out, _ = call[QueryOutput](t, cs, "query", map[string]any{"db": "app", "sql": "SELECT printf('%0200d', 1) UNION ALL SELECT printf('%0200d', 2)"})
	if out.RowCount != 1 || !strings.Contains(out.TruncatedReason, "KB") {
		t.Errorf("bytes: %+v", out)
	}
}

func errorCode(res *mcp.CallToolResult) Code {
	m, _ := res.Meta[ErrorMetaKey].(map[string]any)
	code, _ := m["code"].(string)
	return Code(code)
}

func TestErrorCodes(t *testing.T) {
	cs, _ := session(t, 200, 256<<10)
	for _, tc := range []struct {
		tool string
		args map[string]any
		want Code
	}{
		{"query", map[string]any{"db": "nope", "sql": "SELECT 1"}, CodeUnknownDatabase},
		{"describe", map[string]any{"db": "nope"}, CodeUnknownDatabase},
		{"describe", map[string]any{"db": "app", "table": "nope"}, CodeUnknownTable},
		{"query", map[string]any{"db": "app", "sql": "DELETE FROM item"}, CodeDenied},
		{"query", map[string]any{"db": "app", "sql": "ATTACH 'x' AS y"}, CodeDenied},
		{"query", map[string]any{"db": "app", "sql": "SELEC 1"}, CodeSQL},
		{"query", map[string]any{"db": "app", "sql": "SELECT * FROM missing"}, CodeSQL},
		{"query", map[string]any{"db": "app", "sql": "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c"}, CodeTimeout},
		{"query", map[string]any{"db": "app"}, CodeInvalidArgument},
		{"query", map[string]any{"db": "app", "sql": 1}, CodeInvalidArgument},
	} {
		_, res := call[any](t, cs, tc.tool, tc.args)
		if !res.IsError {
			t.Errorf("%s %v: succeeded", tc.tool, tc.args)
			continue
		}
		if got := errorCode(res); got != tc.want {
			t.Errorf("%s %v: code %q, want %q (%v)", tc.tool, tc.args, got, tc.want, res.Content[0].(*mcp.TextContent).Text)
		}
	}

	_, res := call[ListOutput](t, cs, "list_databases", nil)
	if res.IsError || res.Meta[ErrorMetaKey] != nil {
		t.Errorf("success carries an error code: %+v", res.Meta)
	}
}

func TestErrorCodeUnavailable(t *testing.T) {
	cat := catalog.New([]config.Database{{Name: "gone", Path: filepath.Join(t.TempDir(), "missing.db")}})
	t.Cleanup(func() { cat.Close() })
	tl := &Tools{Catalog: cat, Timeout: time.Second, MaxRows: 10, MaxBytes: 1 << 10}
	_, err := tl.query(context.Background(), nil, QueryInput{DB: "gone", SQL: "SELECT 1"})
	if got := Classify(err); got != CodeUnavailable {
		t.Errorf("code %q for %v", got, err)
	}
}

func TestScopes(t *testing.T) {
	ctx := context.Background()
	cat := catalog.New([]config.Database{
		{Name: "app", Path: testdb.Create(t)},
		{Name: "secret", Path: testdb.Create(t)},
	})
	t.Cleanup(func() { cat.Close() })
	cat.RefreshAll(ctx)

	connect := func(caller string) *mcp.ClientSession {
		server := mcp.NewServer(&mcp.Implementation{Name: "sqlite-mcp", Version: "test"}, nil)
		(&Tools{
			Catalog: cat, Timeout: time.Second, MaxRows: 10, MaxBytes: 1 << 20,
			Scopes: map[string][]string{"narrow": {"app"}, "wide": {config.AllDatabases}},
			Caller: func(*mcp.CallToolRequest) string { return caller },
		}).Register(server)
		st, ct := mcp.NewInMemoryTransports()
		if _, err := server.Connect(ctx, st, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		return cs
	}
	names := func(out ListOutput) []string {
		var n []string
		for _, d := range out.Databases {
			n = append(n, d.Name)
		}
		return n
	}

	wide := connect("wide")
	if out, _ := call[ListOutput](t, wide, "list_databases", nil); strings.Join(names(out), ",") != "app,secret" {
		t.Errorf("wide sees %v", names(out))
	}
	if _, res := call[QueryOutput](t, wide, "query", map[string]any{"db": "secret", "sql": "SELECT 1"}); res.IsError {
		t.Errorf("wide query: %+v", res.Content)
	}

	narrow := connect("narrow")
	if out, _ := call[ListOutput](t, narrow, "list_databases", nil); strings.Join(names(out), ",") != "app" {
		t.Errorf("narrow sees %v", names(out))
	}
	for tool, args := range map[string]map[string]any{
		"query":    {"db": "secret", "sql": "SELECT 1"},
		"describe": {"db": "secret"},
	} {
		_, res := call[QueryOutput](t, narrow, tool, args)
		if code := errorCode(res); code != CodeUnknownDatabase {
			t.Errorf("%s secret: code %q", tool, code)
		}
		if text := res.Content[0].(*mcp.TextContent).Text; strings.Contains(strings.TrimPrefix(text, `unknown database "secret"`), "secret") {
			t.Errorf("%s names the hidden database: %s", tool, text)
		}
	}

	unknown := connect("stranger")
	if out, _ := call[ListOutput](t, unknown, "list_databases", nil); len(out.Databases) != 0 {
		t.Errorf("unlisted caller sees %v", names(out))
	}
}
