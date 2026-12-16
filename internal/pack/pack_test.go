package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePack(t *testing.T, files map[string]string) string {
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
	return dir
}

const testManifest = `
name = "inventory"
description = "Items."
match = "SELECT 1"
max_rows = 500
[requires]
item = ["id", "name"]
`

func TestLoad(t *testing.T) {
	dir := writePack(t, map[string]string{
		"pack.toml":               testManifest,
		"notes.md":                "# Inventory\n",
		"views/20_items.sql":      "-- materialize\nSELECT id, name FROM item;\n",
		"views/10_locations.sql":  "-- materialize max_rows=50\n-- Paths of every location.\nSELECT 1 AS x",
		"views/30_items_old.sql":  "-- deprecated: use items\nSELECT id FROM item",
		"views/README.md":         "ignored",
		"testdata/schema.sql":     "CREATE TABLE item (id, name);",
		"views/40_item_names.sql": "SELECT name FROM items -- trailing\n",
	})
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "inventory" || p.Notes != "# Inventory\n" || p.Match != "SELECT 1" || len(p.Requires["item"]) != 2 {
		t.Errorf("pack: %+v", p)
	}
	var names []string
	for _, v := range p.Views {
		names = append(names, v.Name)
	}
	if got := strings.Join(names, ","); got != "locations,items,items_old,item_names" {
		t.Fatalf("order: %s", got)
	}
	if v := p.Views[0]; !v.Materialize || v.MaxRows != 50 {
		t.Errorf("locations: %+v", v)
	}
	if v := p.Views[1]; !v.Materialize || v.MaxRows != 500 || strings.HasSuffix(v.SQL, ";") {
		t.Errorf("items: %+v", v)
	}
	if v := p.Views[2]; v.Materialize || v.Deprecated != "use items" {
		t.Errorf("items_old: %+v", v)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]map[string]string{
		"must match": {
			"pack.toml":          strings.Replace(testManifest, `"inventory"`, `"Inventory"`, 1),
			"views/10_items.sql": "SELECT 1",
		},
		"match is required": {
			"pack.toml":          strings.Replace(testManifest, `match = "SELECT 1"`, "", 1),
			"views/10_items.sql": "SELECT 1",
		},
		"unknown keys": {
			"pack.toml":          "version = 2\n" + testManifest,
			"views/10_items.sql": "SELECT 1",
		},
		"must look like 10_items.sql": {
			"pack.toml":       testManifest,
			"views/items.sql": "SELECT 1",
		},
		"also defined in": {
			"pack.toml":          testManifest,
			"views/10_items.sql": "SELECT 1",
			"views/20_items.sql": "SELECT 2",
		},
		"max_rows must be a positive integer": {
			"pack.toml":          testManifest,
			"views/10_items.sql": "-- materialize max_rows=lots\nSELECT 1",
		},
		"no view files": {
			"pack.toml":    testManifest,
			"views/.keep":  "",
			"views/x.json": "{}",
		},
		"empty": {
			"pack.toml":          testManifest,
			"views/10_items.sql": "\n;\n",
		},
	}
	for want, files := range cases {
		t.Run(want, func(t *testing.T) {
			_, err := Load(writePack(t, files))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("got %v, want error containing %q", err, want)
			}
		})
	}
}
