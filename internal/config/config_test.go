package config

import (
	"os"
	"path/filepath"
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

func TestLoadErrors(t *testing.T) {
	cases := map[string]string{
		"socket is required": `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"`,
		"must match":         `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "Bad-Name"` + "\n" + `path = "/a"`,
		"duplicate name":     `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/b"`,
		"unknown keys":       `socket = "s"` + "\n" + `sockett = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"`,
		"notes":              `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `notes = "missing.md"`,
		"at least one":       `socket = "s"`,
		"view name":          `socket = "s"` + "\n" + `[[databases]]` + "\n" + `name = "a"` + "\n" + `path = "/a"` + "\n" + `[databases.views]` + "\n" + `"bad view" = "SELECT 1"`,
	}
	for want, content := range cases {
		t.Run(want, func(t *testing.T) {
			p := write(t, t.TempDir(), "config.toml", content)
			_, err := Load(p)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("got %v, want error containing %q", err, want)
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
