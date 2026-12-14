// Package config loads the server's TOML configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the whole configuration file.
type Config struct {
	// Socket is the path of the Unix socket the server listens on.
	Socket string `toml:"socket"`
	// QueryLog is the path of the JSON-lines query log. Empty disables it.
	QueryLog string `toml:"query_log"`
	// QueryTimeout bounds each tool call's SQL.
	QueryTimeout Duration `toml:"query_timeout"`
	// MaxRows is the default and ceiling for rows returned by a query.
	MaxRows int `toml:"max_rows"`
	// MaxBytes caps the approximate encoded size of a query's rows.
	MaxBytes int `toml:"max_bytes"`
	// PeerRequirement is the code requirement a connecting process must
	// satisfy, such as Tailgate's designated requirement. macOS only.
	PeerRequirement string `toml:"peer_requirement"`

	Databases []Database `toml:"databases"`
}

// Database configures one source database.
type Database struct {
	// Name identifies the database in tool calls.
	Name string `toml:"name"`
	// Path is a file path or glob that must match exactly one file.
	Path string `toml:"path"`
	// Notes is a markdown file describing the database, relative to the config file.
	Notes string `toml:"notes"`
	// Views are created as temporary views on every snapshot, by name.
	Views map[string]string `toml:"views"`
	// Refresh is the minimum interval between snapshots.
	Refresh Duration `toml:"refresh"`

	// NotesText is the content of Notes, read at load time.
	NotesText string `toml:"-"`
}

// Duration is a time.Duration written as a string such as "30s".
type Duration struct{ time.Duration }

// UnmarshalText parses a duration string.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

const (
	DefaultQueryTimeout = 5 * time.Second
	DefaultMaxRows      = 200
	DefaultMaxBytes     = 256 << 10
	DefaultRefresh      = 30 * time.Second
)

var identifier = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Load reads and validates the file at path. It does not touch the databases.
func Load(path string) (*Config, error) {
	var c Config
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("unknown keys: %v", undecoded)
	}
	if err := c.normalize(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) normalize(base string) error {
	var errs []error
	if c.Socket == "" {
		errs = append(errs, errors.New("socket is required"))
	}
	c.Socket = ExpandHome(c.Socket)
	c.QueryLog = ExpandHome(c.QueryLog)
	if c.QueryTimeout.Duration == 0 {
		c.QueryTimeout.Duration = DefaultQueryTimeout
	}
	if c.MaxRows == 0 {
		c.MaxRows = DefaultMaxRows
	}
	if c.MaxBytes == 0 {
		c.MaxBytes = DefaultMaxBytes
	}
	if len(c.Databases) == 0 {
		errs = append(errs, errors.New("at least one database is required"))
	}

	seen := map[string]bool{}
	for i := range c.Databases {
		d := &c.Databases[i]
		if !identifier.MatchString(d.Name) {
			errs = append(errs, fmt.Errorf("database %d: name %q must match %s", i, d.Name, identifier))
		}
		if seen[d.Name] {
			errs = append(errs, fmt.Errorf("database %q: duplicate name", d.Name))
		}
		seen[d.Name] = true
		if d.Path == "" {
			errs = append(errs, fmt.Errorf("database %q: path is required", d.Name))
		}
		d.Path = ExpandHome(d.Path)
		if d.Refresh.Duration == 0 {
			d.Refresh.Duration = DefaultRefresh
		}
		for name := range d.Views {
			if !identifier.MatchString(name) {
				errs = append(errs, fmt.Errorf("database %q: view name %q must match %s", d.Name, name, identifier))
			}
		}
		if d.Notes != "" {
			p := ExpandHome(d.Notes)
			if !filepath.IsAbs(p) {
				p = filepath.Join(base, p)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				errs = append(errs, fmt.Errorf("database %q: notes: %w", d.Name, err))
			}
			d.Notes = p
			d.NotesText = string(b)
		}
	}
	return errors.Join(errs...)
}

// ExpandHome replaces a leading "~/" with the user's home directory.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// Resolve expands a database path or glob to exactly one existing file.
func Resolve(pattern string) (string, error) {
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no file matches %s", pattern)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("%d files match %s; narrow the pattern: %s", len(matches), pattern, strings.Join(matches, ", "))
	}
}
