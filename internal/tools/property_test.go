package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"hegel.dev/go/hegel"

	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
)

func memory(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// value generates anything SQLite can store in a column.
var value = hegel.OneOf(
	hegel.Just[any](nil),
	hegel.Map(hegel.Integers[int64](-1<<63, 1<<63-1), func(n int64) any { return n }),
	hegel.Map(hegel.Floats[float64]().Min(-1e300).Max(1e300), func(f float64) any { return f }),
	hegel.Map(hegel.Text().MaxSize(40), func(s string) any { return s }),
	hegel.Map(hegel.Binary(0, 40), func(b []byte) any { return b }),
)

func TestPropertyResultLimits(t *testing.T) {
	ctx := context.Background()
	conn := memory(t)
	hegel.Test(t, func(ht *hegel.T) {
		// Repeating a few values makes a wide row without many draws.
		values := hegel.Draw(ht, hegel.Lists(value).MinSize(1).MaxSize(6))
		width := hegel.Draw(ht, hegel.OneOf(hegel.Integers(1, 8), hegel.Integers(100, 2000)))
		count := hegel.Draw(ht, hegel.Integers(0, 12))
		maxRows := hegel.Draw(ht, hegel.Integers(1, 12))
		maxBytes := hegel.Draw(ht, hegel.OneOf(hegel.Integers(1, 1<<10), hegel.Integers(1, 1<<18)))

		columns, args := make([]string, width), make([]any, width)
		for i := range columns {
			columns[i] = "c" + strconv.Itoa(i)
		}
		if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS r; CREATE TABLE r ("+strings.Join(columns, ", ")+")"); err != nil {
			ht.Fatal(err)
		}
		insert := "INSERT INTO r VALUES (?" + strings.Repeat(", ?", width-1) + ")"
		for row := range count {
			for i := range args {
				args[i] = values[(row+i)%len(values)]
			}
			if _, err := conn.ExecContext(ctx, insert, args...); err != nil {
				ht.Fatal(err)
			}
		}

		var out QueryOutput
		size, err := run(ctx, conn, "SELECT * FROM r ORDER BY rowid", maxRows, maxBytes, &out)
		if err != nil {
			ht.Fatal(err)
		}
		encoded := 0
		for _, row := range out.Rows {
			b, err := json.Marshal(row)
			if err != nil {
				ht.Fatal(err)
			}
			encoded += len(b)
		}
		if encoded > maxBytes || size != encoded {
			ht.Fatalf("rows encode to %d bytes, reported as %d; max_bytes is %d", encoded, size, maxBytes)
		}
		if len(out.Rows) > maxRows || out.RowCount != len(out.Rows) {
			ht.Fatalf("%d rows, reported as %d; max_rows is %d", len(out.Rows), out.RowCount, maxRows)
		}
		if out.Truncated != (len(out.Rows) < count) {
			ht.Fatalf("%d of %d rows, truncated is %v", len(out.Rows), count, out.Truncated)
		}
	})
}

// name generates identifiers that need quoting. SQL text ends at a NUL, so no
// table can have one in its name.
var name = hegel.Composite(func(tc hegel.TestCase) string {
	twist := hegel.Draw(tc, hegel.SampledFrom([]string{"", "\"", "\"\"", "'", "`", "]", ";", "--", "/*", ")", " ", "\n", "%", "select"}))
	text := hegel.Text().ExcludeCharacters("\x00").MaxSize(8)
	return "t" + hegel.Draw(tc, text) + twist + hegel.Draw(tc, text)
})

func TestPropertyNamesRoundTrip(t *testing.T) {
	ctx := context.Background()
	conn := memory(t)
	hegel.Test(t, func(ht *hegel.T) {
		table, column, index := hegel.Draw(ht, name), hegel.Draw(ht, name), "i"+hegel.Draw(ht, name)
		q := sandbox.Quote
		for _, stmt := range []string{
			"CREATE TABLE " + q(table) + " (" + q(column) + " TEXT REFERENCES " + q(table) + ")",
			"CREATE INDEX " + q(index) + " ON " + q(table) + " (" + q(column) + ")",
		} {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				ht.Fatalf("%s: %v", stmt, err)
			}
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "DROP TABLE "+q(table)); err != nil {
				t.Errorf("drop %q: %v", table, err)
			}
		}()

		objects, err := listObjects(ctx, conn)
		if err != nil {
			ht.Fatal(err)
		}
		if !slices.ContainsFunc(objects, func(o Object) bool { return o.Name == table && o.Rows != nil }) {
			ht.Fatalf("table %q is missing from %+v", table, objects)
		}
		detail, err := describeTable(ctx, conn, table)
		if err != nil {
			ht.Fatal(err)
		}
		if detail.Name != table || len(detail.Columns) != 1 || detail.Columns[0].Name != column {
			ht.Fatalf("table %q with column %q described as %+v", table, column, detail)
		}
		if len(detail.Indexes) != 1 || detail.Indexes[0].Name != index || !slices.Equal(detail.Indexes[0].Columns, []string{column}) {
			ht.Fatalf("index %q described as %+v", index, detail.Indexes)
		}
		if len(detail.ForeignKeys) != 1 || detail.ForeignKeys[0].Table != table || detail.ForeignKeys[0].From != column {
			ht.Fatalf("foreign key to %q described as %+v", table, detail.ForeignKeys)
		}
	})
}
