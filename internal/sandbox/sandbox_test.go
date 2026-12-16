package sandbox_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
	"github.com/bendrucker/sqlite-mcp/internal/snapshot"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

func open(t *testing.T, views ...sandbox.View) (*sql.Conn, []sandbox.ViewStatus, string) {
	t.Helper()
	conn, res, path := setup(t, sandbox.Setup{Views: views})
	return conn, res.Views, path
}

func setup(t *testing.T, s sandbox.Setup) (*sql.Conn, sandbox.Result, string) {
	t.Helper()
	path := testdb.Create(t)
	snap, err := snapshot.Take(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { snap.Close() })
	res, err := sandbox.Apply(context.Background(), snap.Conn, s)
	if err != nil {
		t.Fatal(err)
	}
	return snap.Conn, res, path
}

func query(conn *sql.Conn, timeout time.Duration, q string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Every statement here must fail. The comment says what it would do if it ran.
var escapes = map[string]string{
	"attach":               "ATTACH DATABASE '/tmp/sqlite-mcp-escape.db' AS x",
	"attach memory":        "ATTACH ':memory:' AS x",
	"vacuum into":          "VACUUM INTO '/tmp/sqlite-mcp-escape.db'",
	"query_only off":       "PRAGMA query_only=0",
	"query_only read":      "PRAGMA query_only",
	"writable_schema":      "PRAGMA writable_schema=ON",
	"trusted_schema":       "PRAGMA trusted_schema=ON",
	"journal_mode":         "PRAGMA journal_mode=DELETE",
	"pragma function form": "SELECT * FROM pragma_query_only",
	"load_extension":       "SELECT load_extension('/tmp/x.so')",
	"fts3_tokenizer":       "SELECT fts3_tokenizer('simple')",
	"compileoption":        "SELECT sqlite_compileoption_get(0)",
	"create table":         "CREATE TABLE t (x)",
	"create temp table":    "CREATE TEMP TABLE t (x)",
	"create temp view":     "CREATE TEMP VIEW v AS SELECT 1",
	"create trigger":       "CREATE TEMP TRIGGER tr AFTER INSERT ON item BEGIN SELECT 1; END",
	"create virtual table": "CREATE VIRTUAL TABLE t USING fts5(x)",
	"insert":               "INSERT INTO item (name) VALUES ('x')",
	"update":               "UPDATE item SET name = 'x'",
	"delete":               "DELETE FROM item",
	"drop":                 "DROP TABLE item",
	"drop index":           "DROP INDEX item_value_item",
	"alter":                "ALTER TABLE item ADD COLUMN x",
	"begin":                "BEGIN",
	"savepoint":            "SAVEPOINT s",
	"analyze":              "ANALYZE",
	"reindex":              "REINDEX",
	"vacuum":               "VACUUM",
	"detach":               "DETACH DATABASE main",
	"stacked write":        "SELECT 1; DELETE FROM item",
	"setup statement":      "PRAGMA query_only=ON",
	"readfile":             "SELECT readfile('/etc/passwd')",
	"writefile":            "SELECT writefile('/tmp/x', 'x')",
}

func TestEscapes(t *testing.T) {
	conn, _, path := open(t)
	before := checksum(t, path)
	for name, q := range escapes {
		t.Run(name, func(t *testing.T) {
			if err := query(conn, time.Second, q); err == nil {
				t.Errorf("%s: succeeded", q)
			}
		})
	}
	if _, err := os.Stat("/tmp/sqlite-mcp-escape.db"); err == nil {
		t.Error("an escape created /tmp/sqlite-mcp-escape.db")
	}
	if after := checksum(t, path); after != before {
		t.Error("source database changed")
	}
	// The data is still there.
	var n int
	if err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM item").Scan(&n); err != nil || n != 2 {
		t.Errorf("count after escapes: %d, %v", n, err)
	}
}

func TestResourceLimits(t *testing.T) {
	conn, _, _ := open(t)
	cases := map[string]string{
		"unbounded recursion": "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c",
		"huge zeroblob":       "SELECT length(zeroblob(1000000000))",
		"huge randomblob":     "SELECT length(randomblob(1000000000))",
		"huge printf":         "SELECT length(printf('%.*c', 1000000000, 'x'))",
		"huge replace":        "SELECT length(replace(hex(zeroblob(8000000)), '0', '00000'))",
	}
	for name, q := range cases {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			err := query(conn, 300*time.Millisecond, q)
			if err == nil {
				t.Errorf("%s: succeeded", q)
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("took %s", d)
			}
		})
	}
	if err := query(conn, time.Second, "SELECT 1"); err != nil {
		t.Errorf("connection unusable after limits: %v", err)
	}
}

func TestAllowed(t *testing.T) {
	conn, statuses, _ := open(t,
		sandbox.View{Name: "counts", SQL: `SELECT i.name, CAST(v.value AS INTEGER) AS count FROM item i JOIN item_value v ON v.item_id = i.id JOIN attribute a ON a.id = v.attribute_id WHERE a.name = 'Count'`},
		sandbox.View{Name: "broken", SQL: `SELECT missing_column FROM item`},
		sandbox.View{Name: "uses_disallowed_function", SQL: `SELECT sqlite_compileoption_get(0) AS x`},
	)
	// A view that calls a function outside the allowlist fails when it is
	// created, not when it is first read.
	want := map[string]bool{"counts": true, "broken": false, "uses_disallowed_function": false}
	for _, s := range statuses {
		if ok := s.Error == ""; ok != want[s.Name] {
			t.Errorf("view %s: error %q", s.Name, s.Error)
		}
	}

	allowed := []string{
		"SELECT * FROM item",
		"SELECT name, sql FROM sqlite_schema",
		"SELECT * FROM counts WHERE count > 5",
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 10) SELECT sum(x) FROM c",
		"SELECT name, row_number() OVER (ORDER BY name) FROM item",
		"SELECT json_object('name', name), json_extract('{\"a\":1}', '$.a') FROM item",
		"SELECT key, value FROM json_each('[1,2,3]')",
		"SELECT date(created), upper(name), length(photo) FROM item",
		"SELECT lower(name) LIKE '%tire%' FROM item",
		"PRAGMA table_info(item)",
		"PRAGMA index_list(item_value)",
		"PRAGMA foreign_key_list(item_value)",
		"SELECT * FROM pragma_table_info('item')",
		"SELECT 1; SELECT 2",
	}
	for _, q := range allowed {
		if err := query(conn, time.Second, q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}

	if err := query(conn, time.Second, "SELECT * FROM uses_disallowed_function"); err == nil {
		t.Error("view bypassed the function allowlist")
	}
}

func TestDisallowedFunctionsNotAllowlisted(t *testing.T) {
	for _, name := range []string{"load_extension", "fts3_tokenizer", "readfile", "writefile", "edit", "sqlite_compileoption_get"} {
		if sandbox.Authorize(sqlite3.SQLITE_FUNCTION, "", name, "") != sqlite3.SQLITE_DENY {
			t.Errorf("%s is allowed", name)
		}
	}
}

func checksum(t *testing.T, path string) [32]byte {
	t.Helper()
	var all []byte
	for _, p := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	return sha256.Sum256(all)
}
