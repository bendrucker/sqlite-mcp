package sandbox_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bendrucker/sqlite-mcp/internal/pack"
	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
)

const manifest = `
name = "inventory"
description = "Items and their counts."
match = "SELECT 1 FROM attribute WHERE name = 'Count'"

[requires]
item = ["id", "name"]
item_value = ["item_id", "attribute_id", "value"]
attribute = ["id", "name"]
`

const countsView = `-- materialize
SELECT i.id AS item_id, i.name, CAST(v.value AS INTEGER) AS count
FROM item i
JOIN item_value v ON v.item_id = i.id
JOIN attribute a ON a.id = v.attribute_id
WHERE a.name = 'Count'
-- a trailing comment must not swallow anything Apply appends
`

// loadPack writes a pack directory from files, keyed by path, and loads it.
func loadPack(t *testing.T, files map[string]string) *pack.Pack {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := pack.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func inventory(t *testing.T, views map[string]string) *pack.Pack {
	files := map[string]string{"pack.toml": manifest}
	for name, sql := range views {
		files["views/"+name] = sql
	}
	return loadPack(t, files)
}

func TestPack(t *testing.T) {
	p := inventory(t, map[string]string{
		"10_counts.sql":    countsView,
		"20_low_stock.sql": "SELECT name FROM counts WHERE count < 5;\n",
	})
	conn, res, _ := setup(t, sandbox.Setup{
		Pack:  p,
		Views: []sandbox.View{{Name: "low_stock_names", SQL: "SELECT upper(name) AS name FROM low_stock"}},
	})
	if res.Pack == nil || res.Pack.Error != "" {
		t.Fatalf("pack: %+v", res.Pack)
	}
	if len(res.Pack.Views) != 2 || !res.Pack.Views[0].Materialized || *res.Pack.Views[0].Rows != 2 {
		t.Errorf("pack views: %+v", res.Pack.Views)
	}
	if res.Views[0].Error != "" {
		t.Errorf("config view on a pack view: %s", res.Views[0].Error)
	}
	var name string
	if err := conn.QueryRowContext(context.Background(), "SELECT name FROM low_stock_names").Scan(&name); err != nil || name != "TUBELESS TIRE 700X28" {
		t.Errorf("low_stock_names: %q, %v", name, err)
	}

	// Setup is over: the connection is locked down as usual.
	for q := range strings.SplitSeq("CREATE TEMP VIEW x AS SELECT 1|DROP TABLE temp.counts|INSERT INTO temp.counts VALUES (9, 'x', 1)|PRAGMA query_only=ON", "|") {
		if err := query(conn, time.Second, q); err == nil {
			t.Errorf("%s: succeeded after setup", q)
		}
	}
}

func TestPackFailures(t *testing.T) {
	cases := map[string]struct {
		manifest string
		views    map[string]string
		want     string
	}{
		"view error rolls back the pack": {
			views: map[string]string{"10_counts.sql": countsView, "20_broken.sql": "SELECT missing FROM counts"},
			want:  "view broken: no such column: missing",
		},
		"no match": {
			manifest: strings.Replace(manifest, "'Count'", "'Weight'", 1),
			views:    map[string]string{"10_counts.sql": countsView},
			want:     "did not match",
		},
		"missing required column": {
			manifest: strings.Replace(manifest, `item = ["id", "name"]`, `item = ["id", "name", "sku"]`, 1),
			views:    map[string]string{"10_counts.sql": countsView},
			want:     "requires item.sku: no such column",
		},
		"too many rows": {
			views: map[string]string{"10_counts.sql": strings.Replace(countsView, "-- materialize", "-- materialize max_rows=1", 1)},
			want:  "view counts: exceeded 1 rows",
		},
		"name of a table in the database": {
			views: map[string]string{"10_counts.sql": countsView, "20_attribute.sql": "SELECT 1 AS x"},
			want:  `view attribute: name matches "attribute"`,
		},
		"function outside the allowlist": {
			views: map[string]string{"10_counts.sql": countsView, "20_options.sql": "SELECT sqlite_compileoption_get(0) AS x"},
			want:  "view options: not authorized",
		},
		"stacked write to main": {
			views: map[string]string{"10_counts.sql": countsView, "20_sneaky.sql": "SELECT 1 AS x; DELETE FROM item"},
			want:  "view sneaky: not authorized",
		},
		"stacked temp table": {
			views: map[string]string{"10_counts.sql": countsView, "20_sneaky.sql": "SELECT 1 AS x; CREATE TEMP TABLE extra (y)"},
			want:  "view sneaky: not authorized",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"pack.toml": manifest}
			if tc.manifest != "" {
				files["pack.toml"] = tc.manifest
			}
			for f, sql := range tc.views {
				files["views/"+f] = sql
			}
			conn, res, _ := setup(t, sandbox.Setup{
				Pack:  loadPack(t, files),
				Views: []sandbox.View{{Name: "names", SQL: "SELECT name FROM item"}},
			})
			if res.Pack == nil || !strings.Contains(res.Pack.Error, tc.want) {
				t.Fatalf("pack error %q, want %q", res.Pack.Error, tc.want)
			}
			if len(res.Pack.Views) != 0 {
				t.Errorf("failed pack reports views: %+v", res.Pack.Views)
			}
			// Nothing of the pack is left; config views still apply.
			var objects string
			if err := conn.QueryRowContext(context.Background(), "SELECT group_concat(name) FROM sqlite_temp_schema").Scan(&objects); err != nil || objects != "names" {
				t.Errorf("temp objects: %q, %v", objects, err)
			}
			var n int
			if err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM item").Scan(&n); err != nil || n != 2 {
				t.Errorf("items: %d, %v", n, err)
			}
		})
	}
}

func TestConfigViews(t *testing.T) {
	_, statuses, _ := open(t,
		// Created in passes, so a view can use one that sorts after it.
		sandbox.View{Name: "a_low", SQL: "SELECT * FROM z_counts WHERE count < 5"},
		sandbox.View{Name: "z_counts", SQL: "SELECT item_id, CAST(value AS INTEGER) AS count FROM item_value WHERE attribute_id = 1"},
		sandbox.View{Name: "attribute_names", SQL: "SELECT name FROM attribute"},
		// SQLite resolves names case-insensitively, temp first.
		sandbox.View{Name: "item", SQL: "SELECT 1 AS x"},
		sandbox.View{Name: "cycle_a", SQL: "SELECT * FROM cycle_b"},
		sandbox.View{Name: "cycle_b", SQL: "SELECT * FROM cycle_a"},
	)
	want := map[string]string{
		"a_low":           "",
		"z_counts":        "",
		"attribute_names": "",
		"item":            `name matches "item"`,
		"cycle_a":         "no such table",
		"cycle_b":         "no such table",
	}
	for _, s := range statuses {
		if w := want[s.Name]; (w == "") != (s.Error == "") || !strings.Contains(s.Error, w) {
			t.Errorf("%s: error %q, want %q", s.Name, s.Error, w)
		}
	}
}
