// Package pack loads view packs: a directory of SQL views, with a manifest
// saying which databases they fit, that an application ships to describe its
// own data model on top of the raw schema.
//
// A pack directory holds:
//
//	pack.toml          manifest: name, description, match, requires, max_rows
//	views/NN_name.sql  one view per file, created in file name order
//	notes.md           optional, served by describe
//	testdata/          optional fixture for `sqlite-mcp check-pack`
package pack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// DefaultMaxRows caps a materialized view when neither its header nor the
// manifest sets max_rows.
const DefaultMaxRows = 100_000

// Pack is a loaded pack directory.
type Pack struct {
	Name        string
	Description string
	// Match is a query that must return a row for the pack to apply.
	Match string
	// Requires maps each table the views read to the columns they read.
	Requires map[string][]string
	Views    []View
	Notes    string
	// Dir is the directory the pack was loaded from.
	Dir string
}

// View is one view file.
type View struct {
	Name string
	SQL  string
	// File is the view's file name, which sets creation order.
	File string
	// Materialize creates a temp table instead of a view, holding at most
	// MaxRows rows.
	Materialize bool
	MaxRows     int
	// Deprecated names the view that replaces this one.
	Deprecated string
}

type manifest struct {
	Name        string              `toml:"name"`
	Description string              `toml:"description"`
	Match       string              `toml:"match"`
	Requires    map[string][]string `toml:"requires"`
	MaxRows     int                 `toml:"max_rows"`
}

var (
	identifier = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	viewFile   = regexp.MustCompile(`^(\d+)_([a-z][a-z0-9_]*)\.sql$`)
)

// Load reads the pack in dir.
func Load(dir string) (*Pack, error) {
	var m manifest
	md, err := toml.DecodeFile(filepath.Join(dir, "pack.toml"), &m)
	if err != nil {
		return nil, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("pack.toml: unknown keys: %v", undecoded)
	}
	p := &Pack{Name: m.Name, Description: m.Description, Match: strings.TrimSpace(m.Match), Requires: m.Requires, Dir: dir}

	var errs []error
	if !identifier.MatchString(m.Name) {
		errs = append(errs, fmt.Errorf("pack.toml: name %q must match %s", m.Name, identifier))
	}
	if p.Match == "" {
		errs = append(errs, errors.New("pack.toml: match is required"))
	}
	if len(p.Requires) == 0 {
		errs = append(errs, errors.New("pack.toml: requires must list the tables and columns the views read"))
	}
	maxRows := m.MaxRows
	if maxRows == 0 {
		maxRows = DefaultMaxRows
	}

	entries, err := os.ReadDir(filepath.Join(dir, "views"))
	if err != nil {
		return nil, errors.Join(append(errs, err)...)
	}
	seen := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		match := viewFile.FindStringSubmatch(e.Name())
		if match == nil {
			errs = append(errs, fmt.Errorf("views/%s: name must look like 10_items.sql: digits, an underscore, then a lowercase view name", e.Name()))
			continue
		}
		name := match[2]
		if prev, ok := seen[name]; ok {
			errs = append(errs, fmt.Errorf("views/%s: view %q is also defined in views/%s", e.Name(), name, prev))
			continue
		}
		seen[name] = e.Name()
		b, err := os.ReadFile(filepath.Join(dir, "views", e.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		v, err := parseView(name, string(b), maxRows)
		if err != nil {
			errs = append(errs, fmt.Errorf("views/%s: %w", e.Name(), err))
			continue
		}
		v.File = e.Name()
		p.Views = append(p.Views, v)
	}
	if len(p.Views) == 0 && len(errs) == 0 {
		errs = append(errs, errors.New("views/: no view files"))
	}
	slices.SortFunc(p.Views, func(a, b View) int { return strings.Compare(a.File, b.File) })

	if b, err := os.ReadFile(filepath.Join(dir, "notes.md")); err == nil {
		p.Notes = string(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}

	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("pack %s: %w", dir, err)
	}
	return p, nil
}

// parseView reads the header comments at the top of a view file:
//
//	-- materialize
//	-- materialize max_rows=50000
//	-- deprecated: use items_v2
func parseView(name, text string, maxRows int) (View, error) {
	v := View{Name: name, MaxRows: maxRows}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		comment, ok := strings.CutPrefix(line, "--")
		if !ok {
			break
		}
		comment = strings.TrimSpace(comment)
		switch {
		case comment == "materialize" || strings.HasPrefix(comment, "materialize "):
			v.Materialize = true
			for _, field := range strings.Fields(strings.TrimPrefix(comment, "materialize")) {
				value, ok := strings.CutPrefix(field, "max_rows=")
				if !ok {
					return View{}, fmt.Errorf("materialize: unknown option %q", field)
				}
				n, err := strconv.Atoi(value)
				if err != nil || n <= 0 {
					return View{}, fmt.Errorf("materialize: max_rows must be a positive integer, got %q", value)
				}
				v.MaxRows = n
			}
		case strings.HasPrefix(comment, "deprecated:"):
			v.Deprecated = strings.TrimSpace(strings.TrimPrefix(comment, "deprecated:"))
		}
	}
	v.SQL = strings.TrimRight(strings.TrimSpace(text), "; \t\n")
	if v.SQL == "" {
		return View{}, errors.New("empty")
	}
	return v, nil
}
