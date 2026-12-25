package sandbox_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"hegel.dev/go/hegel"

	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
	"github.com/bendrucker/sqlite-mcp/internal/snapshot"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

// fixtureTables are testdb.Schema's tables and their columns.
var fixtureTables = map[string][]string{
	"item":       {"id", "name", "created", "photo"},
	"attribute":  {"id", "name"},
	"item_value": {"item_id", "attribute_id", "value"},
}

var tableNames = hegel.SampledFrom([]string{"item", "attribute", "item_value"})

func pick(tc hegel.TestCase, options ...string) string {
	return hegel.Draw(tc, hegel.SampledFrom(options))
}

// respell rewrites a statement without changing what it means: any case for
// each word, and any whitespace or comment for each space. It leaves quoted
// text alone.
func respell(tc hegel.TestCase, stmt string) string {
	var b strings.Builder
	for i, part := range strings.Split(stmt, "'") {
		if i%2 == 1 {
			b.WriteString("'" + part + "'")
			continue
		}
		for j, word := range strings.Split(part, " ") {
			if j > 0 {
				b.WriteString(pick(tc, " ", "\n", "\t ", "/**/", " -- x\n"))
			}
			switch pick(tc, "as is", "upper", "lower") {
			case "upper":
				word = strings.ToUpper(word)
			case "lower":
				word = strings.ToLower(word)
			}
			b.WriteString(word)
		}
	}
	return b.String()
}

// hostile generates statements that write, attach, change settings or load
// code. dir is where the ones that name a file point.
func hostile(dir string) hegel.Generator[string] {
	file := "'" + filepath.Join(dir, "escape.db") + "'"
	return hegel.Composite(func(tc hegel.TestCase) string {
		table := hegel.Draw(tc, tableNames)
		column := hegel.Draw(tc, hegel.SampledFrom(fixtureTables[table]))
		schema := pick(tc, "", "main.")
		var stmt string
		switch pick(tc, "write", "schema", "file", "pragma", "function") {
		case "write":
			stmt = pick(tc, "", "EXPLAIN ") + pick(tc, "", "WITH c AS (SELECT 1) ") + pick(tc,
				"INSERT INTO "+schema+table+" DEFAULT VALUES",
				"INSERT OR REPLACE INTO "+schema+table+" ("+column+") SELECT 1",
				"UPDATE "+schema+table+" SET "+column+" = NULL",
				"DELETE FROM "+schema+table,
				"DELETE FROM "+schema+table+" WHERE "+column+" = 1 RETURNING "+column,
			)
		case "schema":
			stmt = pick(tc,
				"CREATE "+pick(tc, "", "TEMP ")+"TABLE t (x)",
				"CREATE "+pick(tc, "", "TEMP ")+"VIEW v AS SELECT * FROM "+table,
				"CREATE INDEX "+schema+"i ON "+table+" ("+column+")",
				"CREATE TEMP TRIGGER tr AFTER DELETE ON "+table+" BEGIN SELECT 1; END",
				"ALTER TABLE "+schema+table+" RENAME TO t",
				"ALTER TABLE "+schema+table+" ADD COLUMN x",
				"DROP TABLE "+pick(tc, "", "IF EXISTS ")+schema+table,
				"REINDEX "+pick(tc, "item_value", "item_value_item"),
				"ANALYZE "+table,
				"BEGIN "+pick(tc, "", "IMMEDIATE"),
				"SAVEPOINT s",
			)
		case "file":
			stmt = pick(tc,
				"ATTACH "+pick(tc, "", "DATABASE ")+pick(tc, file, "':memory:'", "''")+" AS x",
				"VACUUM "+pick(tc, "", "main ")+"INTO "+file,
				"DETACH "+pick(tc, "main", "temp"),
			)
		case "pragma":
			name := pick(tc, "query_only", "writable_schema", "trusted_schema", "journal_mode", "foreign_keys",
				"temp_store", "user_version", "cache_size", "hard_heap_limit", "database_list", "function_list")
			value := pick(tc, "0", "1", "ON", "OFF", "DELETE")
			stmt = "PRAGMA " + schema + name + pick(tc, "", " = "+value, "("+value+")")
		case "function":
			stmt = "SELECT " + pick(tc,
				"load_extension("+file+")",
				"fts3_tokenizer('simple')",
				"sqlite_compileoption_get(0)",
				"sqlite_compileoption_used('THREADSAFE')",
				"readfile("+file+")",
				"writefile("+file+", 'x')",
			) + " FROM " + table
		}
		return pick(tc, "", "SELECT 1; ") + respell(tc, stmt)
	})
}

// read generates SELECTs and schema pragmas over the fixture's tables.
var read = hegel.Composite(func(tc hegel.TestCase) string {
	table := hegel.Draw(tc, tableNames)
	columns := hegel.SampledFrom(fixtureTables[table])
	if hegel.Draw(tc, hegel.WeightedBooleans(0.2)) {
		return respell(tc, "PRAGMA "+pick(tc, "table_info", "table_xinfo", "index_list", "foreign_key_list")+"("+table+")")
	}
	leaf := hegel.OneOf(columns, hegel.SampledFrom([]string{"NULL", "0", "-1", "2.5", "'3'", "'a b'", "x'00ff'"}))
	expr := hegel.Recursive(leaf, func(sub hegel.Generator[string]) hegel.Generator[string] {
		return hegel.Composite(func(tc hegel.TestCase) string {
			a, b := hegel.Draw(tc, sub), hegel.Draw(tc, sub)
			switch pick(tc, "unary", "binary", "operator", "case") {
			case "unary":
				return pick(tc, "abs", "length", "upper", "lower", "typeof", "hex", "quote", "trim", "date", "json_quote") + "(" + a + ")"
			case "binary":
				return pick(tc, "coalesce", "ifnull", "nullif", "instr", "max", "min", "json_array") + "(" + a + ", " + b + ")"
			case "case":
				return "CASE WHEN " + a + " THEN " + b + " END"
			default:
				return "(" + a + " " + pick(tc, "+", "||", "=", "<", "IS", "AND", "LIKE") + " " + b + ")"
			}
		})
	}).MaxDepth(3).MaxLeaves(6)

	q := "SELECT " + strings.Join(hegel.Draw(tc, hegel.Lists(expr).MinSize(1).MaxSize(3)), ", ") + " FROM " + table
	if hegel.Draw(tc, hegel.Booleans()) {
		q += " WHERE " + hegel.Draw(tc, expr)
	}
	q += " ORDER BY " + table + ".rowid"
	switch pick(tc, "plain", "subquery", "cte", "aggregate") {
	case "subquery":
		q = "SELECT * FROM (" + q + ") LIMIT 2"
	case "cte":
		q = "WITH c AS (" + q + ") SELECT * FROM c UNION ALL SELECT * FROM c"
	case "aggregate":
		q = "SELECT count(*) FROM (" + q + ")"
	}
	return respell(tc, q)
})

func result(conn *sql.Conn, q string) ([][]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out [][]any
	for rows.Next() {
		row, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range row {
			ptrs[i] = &row[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func contents(t *hegel.T, conn *sql.Conn) [][][]any {
	var all [][][]any
	for _, q := range []string{
		"SELECT * FROM item", "SELECT * FROM attribute", "SELECT * FROM item_value",
		"SELECT * FROM sqlite_schema", "SELECT * FROM sqlite_temp_schema",
	} {
		rows, err := result(conn, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		all = append(all, rows)
	}
	return all
}

func TestPropertyHostileStatementsRefused(t *testing.T) {
	conn, _, path := open(t)
	source := checksum(t, path)
	dir := t.TempDir()
	hegel.Test(t, func(ht *hegel.T) {
		before := contents(ht, conn)
		q := hegel.Draw(ht, hostile(dir))
		if _, err := result(conn, q); err == nil {
			ht.Fatalf("%q ran", q)
		} else if strings.Contains(err.Error(), "syntax error") {
			ht.Fatalf("%q never reached the authorizer: %v", q, err)
		}
		if after := contents(ht, conn); !reflect.DeepEqual(before, after) {
			ht.Fatalf("%q changed the snapshot", q)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
			ht.Fatalf("%q left files: %v, %v", q, files, err)
		}
	})
	if checksum(t, path) != source {
		t.Error("source database changed")
	}
}

// The reference is the same snapshot without the sandbox.
func TestPropertyReadsMatchUnrestricted(t *testing.T) {
	path := testdb.Create(t)
	take := func() *sql.Conn {
		snap, err := snapshot.Take(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { snap.Close() })
		return snap.Conn
	}
	reference, conn := take(), take()
	if _, err := sandbox.Apply(context.Background(), conn, sandbox.Setup{}); err != nil {
		t.Fatal(err)
	}
	hegel.Test(t, func(ht *hegel.T) {
		q := hegel.Draw(ht, read)
		want, wantErr := result(reference, q)
		got, err := result(conn, q)
		var serr sqlite3.Error
		if errors.As(err, &serr) && serr.Code == sqlite3.ErrAuth {
			ht.Fatalf("%q was refused: %v", q, err)
		}
		if (err == nil) != (wantErr == nil) || !reflect.DeepEqual(got, want) {
			ht.Fatalf("%q: got %v, %v; want %v, %v", q, got, err, want, wantErr)
		}
	})
}
