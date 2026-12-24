package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "notes/app.md", "# App\n")
	p := write(t, dir, "config.toml", `
socket = "/tmp/x.sock"
max_rows = 50

[[databases]]
name = "app"
path = "/data/*/app.db"
notes = "notes/app.md"
refresh = "1m"

[databases.views]
items = "SELECT 1"
`)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxRows != 50 || c.MaxBytes != DefaultMaxBytes || c.QueryTimeout.Duration != DefaultQueryTimeout {
		t.Errorf("defaults: %+v", c)
	}
	d := c.Databases[0]
	if d.Refresh.Duration != time.Minute || d.NotesText != "# App\n" || d.Views["items"] != "SELECT 1" {
		t.Errorf("database: %+v", d)
	}
}

func TestLoadChecked(t *testing.T) {
	dir := t.TempDir()
	notes := write(t, dir, "notes/app.md", "# App\n")
	pack := filepath.Dir(write(t, dir, "pack/pack.toml", "not a pack"))
	p := write(t, dir, "config.toml", `
socket = "/tmp/x.sock"
[[databases]]
name = "app"
path = "/data/app.db"
notes = "notes/app.md"
pack = "pack"
`)
	for _, refused := range []string{p, notes, pack} {
		_, err := LoadChecked(p, func(path string) error {
			if path == refused {
				return fmt.Errorf("refused %s", path)
			}
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "refused "+refused) {
			t.Errorf("%s: got %v", refused, err)
		}
		if refused == pack && strings.Contains(err.Error(), "pack.toml") {
			t.Errorf("read the pack before checking it: %v", err)
		}
	}
}

func caller(name, requirement, databases string) string {
	s := "\n[[callers]]\nname = \"" + name + "\"\n"
	if requirement != "" {
		s += "requirement = \"" + requirement + "\"\n"
	}
	if databases != "" {
		s += "databases = [" + databases + "]\n"
	}
	return s
}

const testPack = `
name = "inventory"
match = "SELECT 1"
[requires]
item = ["id"]
`

func TestLoadPack(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "packs/inventory/pack.toml", testPack)
	write(t, dir, "packs/inventory/views/10_items.sql", "SELECT id FROM item")
	write(t, dir, "packs/inventory/notes.md", "# Inventory\n")
	p := write(t, dir, "config.toml", `
socket = "/tmp/x.sock"
[[databases]]
name = "app"
path = "/data/app.db"
pack = "packs/inventory"
refresh_timeout = "1m"
[databases.views]
item_names = "SELECT name FROM items"
`)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	d := c.Databases[0]
	if d.PackData == nil || d.PackData.Name != "inventory" || d.PackData.Notes != "# Inventory\n" {
		t.Errorf("pack: %+v", d.PackData)
	}
	if d.Pack != filepath.Join(dir, "packs/inventory") || d.RefreshTimeout.Duration != time.Minute {
		t.Errorf("database: %+v", d)
	}
	if c.HeapLimit != DefaultHeapLimit {
		t.Errorf("heap limit: %d", c.HeapLimit)
	}

	// A config view can't take a pack view's name.
	write(t, dir, "config.toml", strings.Replace(mustRead(t, p), "item_names", "items", 1))
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), `view "items" is defined by pack inventory`) {
		t.Errorf("collision: %v", err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoadErrors(t *testing.T) {
	base := `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n"
	cases := map[string]string{
		"socket is required":      `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"`,
		"must match":              `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "Bad-Name"` + "\n" + `path = "/a"`,
		"duplicate name":          `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/b"`,
		"unknown keys":            `socket = "s"` + "\n" + `sockett = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"`,
		"notes":                   `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `notes = "missing.md"`,
		"at least one":            `socket = "s"`,
		"cannot be used together": `socket = "s"` + "\n" + `peer_requirement = "x"` + "\n" + base[len(`socket = "s"`+"\n"):] + caller("a", "", `"*"`),
		"must be the last caller": base + caller("a", "", `"*"`) + caller("b", `identifier \"x\"`, `"*"`),
		"databases is required":   base + caller("a", "", ""),
		"must be the only":        base + caller("a", "", `"*", "a"`),
		"unknown database":        base + caller("a", "", `"nope"`),
		"caller \"a\": duplicate": base + caller("a", `identifier \"x\"`, `"a"`) + caller("a", "", `"a"`),
		"caller 0: name":          base + caller("A", "", `"a"`),
		"view name":               `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `[databases.views]` + "\n" + `"bad view" = "SELECT 1"`,
		"pack.toml":               `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `pack = "missing"`,
	}
	for want, content := range cases {
		t.Run(want, func(t *testing.T) {
			if want == "socket is required" && runtime.GOOS == "darwin" {
				t.Skip("clients can use XPC instead")
			}
			p := write(t, t.TempDir(), "config.toml", content)
			_, err := Load(p)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("got %v, want error containing %q", err, want)
			}
		})
	}
}

func TestCallers(t *testing.T) {
	db := "\n[[databases]]\nname = \"a\"\npath = \"/a\"\n[[databases]]\nname = \"b\"\npath = \"/b\"\n"
	cases := []struct {
		name, content string
		want          []Caller
	}{
		{"none", `socket = "s"` + db, []Caller{{Name: DefaultCaller, Databases: []string{"*"}}}},
		{"peer_requirement", `socket = "s"` + "\n" + `peer_requirement = "identifier \"t\""` + db,
			[]Caller{{Name: DefaultCaller, Requirement: `identifier "t"`, Databases: []string{"*"}}}},
		{"callers", `socket = "s"` + db + caller("tailgate", `identifier \"t\"`, `"a"`) + caller("shell", "", `"*"`),
			[]Caller{{Name: "tailgate", Requirement: `identifier "t"`, Databases: []string{"a"}}, {Name: "shell", Databases: []string{"*"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load(write(t, t.TempDir(), "config.toml", tc.content))
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(c.Callers) != fmt.Sprint(tc.want) {
				t.Errorf("got %+v, want %+v", c.Callers, tc.want)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a/app.db", "")
	if _, err := Resolve(filepath.Join(dir, "*", "app.db")); err != nil {
		t.Errorf("one match: %v", err)
	}
	if _, err := Resolve(filepath.Join(dir, "*", "none.db")); err == nil || !strings.Contains(err.Error(), "no file") {
		t.Errorf("zero matches: %v", err)
	}
	write(t, dir, "b/app.db", "")
	if _, err := Resolve(filepath.Join(dir, "*", "app.db")); err == nil || !strings.Contains(err.Error(), "2 files") {
		t.Errorf("two matches: %v", err)
	}
}
