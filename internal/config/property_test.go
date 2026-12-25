package config

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"hegel.dev/go/hegel"
)

var (
	names    = hegel.FromRegex("[a-z][a-z0-9_]{0,8}", true)
	badNames = hegel.SampledFrom([]string{"", "A", "1a", "_a", "a-b", "a b", "a\n", "a.b", "é", "*"})
	seconds  = hegel.Map(hegel.Integers(1, 1<<20), func(n int) time.Duration { return time.Duration(n) * time.Second })
)

// valid generates a config that Load accepts, with every optional key set.
var valid = hegel.Composite(func(tc hegel.TestCase) Config {
	text := hegel.Text().MaxSize(12)
	c := Config{
		Socket:       "/" + hegel.Draw(tc, text),
		QueryLog:     "/" + hegel.Draw(tc, text),
		QueryTimeout: Duration{hegel.Draw(tc, seconds)},
		MaxRows:      hegel.Draw(tc, hegel.Integers(1, 1<<20)),
		MaxBytes:     hegel.Draw(tc, hegel.Integers(1, 1<<20)),
		HeapLimit:    hegel.Draw(tc, hegel.Integers[int64](1, 1<<40)),
	}
	dbs := hegel.Draw(tc, hegel.UniqueLists(names).MinSize(1).MaxSize(4))
	for _, name := range dbs {
		c.Databases = append(c.Databases, Database{
			Name:           name,
			Path:           "/" + hegel.Draw(tc, text),
			Views:          hegel.Draw(tc, hegel.Maps(names, text).MinSize(1).MaxSize(3)),
			Refresh:        Duration{hegel.Draw(tc, seconds)},
			RefreshTimeout: Duration{hegel.Draw(tc, seconds)},
		})
	}
	for _, name := range hegel.Draw(tc, hegel.UniqueLists(names).MinSize(1).MaxSize(3)) {
		scope := []string{AllDatabases}
		if hegel.Draw(tc, hegel.Booleans()) {
			scope = hegel.Draw(tc, hegel.UniqueLists(hegel.SampledFrom(dbs)).MinSize(1))
		}
		c.Callers = append(c.Callers, Caller{Name: name, Requirement: "r" + hegel.Draw(tc, text), Databases: scope})
	}
	if hegel.Draw(tc, hegel.Booleans()) {
		c.Callers[len(c.Callers)-1].Requirement = ""
	}
	return c
})

type table = map[string]any

func document(c Config) table {
	doc := table{
		"socket": c.Socket, "query_log": c.QueryLog, "query_timeout": c.QueryTimeout.String(),
		"max_rows": c.MaxRows, "max_bytes": c.MaxBytes, "heap_limit": c.HeapLimit,
	}
	var dbs, callers []table
	for _, d := range c.Databases {
		dbs = append(dbs, table{
			"name": d.Name, "path": d.Path, "views": maps.Clone(d.Views),
			"refresh": d.Refresh.String(), "refresh_timeout": d.RefreshTimeout.String(),
		})
	}
	for _, cl := range c.Callers {
		callers = append(callers, table{"name": cl.Name, "requirement": cl.Requirement, "databases": cl.Databases})
	}
	doc["databases"], doc["callers"] = dbs, callers
	return doc
}

// twists each make a valid document one that Load must refuse.
var twists = map[string]func(tc hegel.TestCase, doc, db, caller table){
	"unknown key":          func(_ hegel.TestCase, doc, _, _ table) { doc["sockets"] = "/x" },
	"unknown database key": func(_ hegel.TestCase, _, db, _ table) { db["paths"] = "/x" },
	"unknown caller key":   func(_ hegel.TestCase, _, _, caller table) { caller["database"] = "x" },
	"no socket":            func(_ hegel.TestCase, doc, _, _ table) { delete(doc, "socket") },
	"no databases":         func(_ hegel.TestCase, doc, _, _ table) { delete(doc, "databases") },
	"no path":              func(_ hegel.TestCase, _, db, _ table) { delete(db, "path") },
	"no scope":             func(_ hegel.TestCase, _, _, caller table) { delete(caller, "databases") },
	"database name":        func(tc hegel.TestCase, _, db, _ table) { db["name"] = hegel.Draw(tc, badNames) },
	"caller name":          func(tc hegel.TestCase, _, _, caller table) { caller["name"] = hegel.Draw(tc, badNames) },
	"view name": func(tc hegel.TestCase, _, db, _ table) {
		db["views"].(map[string]string)[hegel.Draw(tc, badNames)] = "SELECT 1"
	},
	"duration": func(tc hegel.TestCase, _, db, _ table) {
		db["refresh"] = hegel.Draw(tc, hegel.SampledFrom([]string{"", "5", "5 s", "s", "1d"}))
	},
	"repeated database": func(_ hegel.TestCase, doc, db, _ table) {
		doc["databases"] = append(doc["databases"].([]table), db)
	},
	"repeated caller": func(_ hegel.TestCase, doc, _, caller table) {
		doc["callers"] = append(doc["callers"].([]table), caller)
	},
	"unknown scope": func(_ hegel.TestCase, _, _, caller table) { caller["databases"] = []string{"no_such_database"} },
	"all and one": func(_ hegel.TestCase, _, db, caller table) {
		caller["databases"] = []string{AllDatabases, db["name"].(string)}
	},
	"open caller first": func(_ hegel.TestCase, doc, _, _ table) {
		open := table{"name": "open_caller", "databases": []string{AllDatabases}}
		doc["callers"] = append([]table{open}, doc["callers"].([]table)...)
	},
	"both caller forms": func(_ hegel.TestCase, doc, _, _ table) { doc["peer_requirement"] = "anchor apple" },
}

func store(ht *hegel.T, path string, doc table) {
	b, err := toml.Marshal(doc)
	if err != nil {
		ht.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		ht.Fatal(err)
	}
	ht.Note(string(b))
}

func TestPropertyLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	hegel.Test(t, func(ht *hegel.T) {
		want := hegel.Draw(ht, valid)
		doc := document(want)
		store(ht, path, doc)
		got, err := Load(path)
		if err != nil {
			ht.Fatalf("valid config refused: %v", err)
		}
		if !reflect.DeepEqual(*got, want) {
			ht.Fatalf("loaded %+v, want %+v", *got, want)
		}

		twist := hegel.Draw(ht, hegel.SampledFrom(slices.Sorted(maps.Keys(twists))))
		db := hegel.Draw(ht, hegel.SampledFrom(doc["databases"].([]table)))
		caller := hegel.Draw(ht, hegel.SampledFrom(doc["callers"].([]table)))
		twists[twist](ht, doc, db, caller)
		store(ht, path, doc)
		if got, err := Load(path); err == nil || got != nil {
			ht.Fatalf("%s: loaded %+v, %v", twist, got, err)
		}
	})
}
