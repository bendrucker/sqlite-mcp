package pack

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"hegel.dev/go/hegel"
)

// packFiles is a pack directory: file contents by path, and the views Load
// should read from them.
type packFiles struct {
	files map[string]string
	views []View
}

var validPack = hegel.Composite(func(tc hegel.TestCase) packFiles {
	p := packFiles{files: map[string]string{"pack.toml": testManifest}}
	names := hegel.FromRegex("[a-z][a-z0-9_]{0,8}", true)
	for _, name := range hegel.Draw(tc, hegel.UniqueLists(names).MinSize(1).MaxSize(5)) {
		v := View{
			Name:    name,
			File:    hegel.Draw(tc, hegel.FromRegex("[0-9]{1,3}", true)) + "_" + name + ".sql",
			MaxRows: 500,
		}
		var header []string
		if hegel.Draw(tc, hegel.Booleans()) {
			v.Materialize = true
			line := "-- materialize"
			if hegel.Draw(tc, hegel.Booleans()) {
				v.MaxRows = hegel.Draw(tc, hegel.Integers(1, 1<<30))
				line += " max_rows=" + strconv.Itoa(v.MaxRows)
			}
			header = append(header, line)
		}
		if hegel.Draw(tc, hegel.Booleans()) {
			v.Deprecated = hegel.Draw(tc, names)
			header = append(header, "-- deprecated: "+v.Deprecated)
		}
		if hegel.Draw(tc, hegel.Booleans()) {
			header = append(header, "-- "+hegel.Draw(tc, names)+"!")
		}
		v.SQL = strings.Join(append(header, "SELECT "+strconv.Itoa(hegel.Draw(tc, hegel.Integers(0, 99)))), "\n")
		// A header counts only above the SQL.
		if hegel.Draw(tc, hegel.Booleans()) {
			v.SQL += "\n-- materialize max_rows=none\nAS n"
		}
		p.files["views/"+v.File] = hegel.Draw(tc, hegel.SampledFrom([]string{"", "\n", "  "})) + v.SQL +
			hegel.Draw(tc, hegel.SampledFrom([]string{"", ";", ";\n", "\n;\n\n"}))
		p.views = append(p.views, v)
	}
	slices.SortFunc(p.views, func(a, b View) int { return strings.Compare(a.File, b.File) })
	return p
})

// packTwists each make a valid pack one that Load must refuse. view is one of
// its views.
var packTwists = map[string]func(tc hegel.TestCase, files map[string]string, view View){
	"file name": func(tc hegel.TestCase, files map[string]string, _ View) {
		name := hegel.Draw(tc, hegel.SampledFrom([]string{"items", "_items", "10items", "10-items", "10_Items", "10_1", "10_", "10_a b", "x10_items"}))
		files["views/"+name+".sql"] = "SELECT 1"
	},
	"repeated view": func(_ hegel.TestCase, files map[string]string, view View) {
		files["views/0000_"+view.Name+".sql"] = "SELECT 1"
	},
	"empty view": func(tc hegel.TestCase, files map[string]string, view View) {
		files["views/"+view.File] = hegel.Draw(tc, hegel.SampledFrom([]string{"", " \n", ";", "\n;;\n"}))
	},
	"header": func(tc hegel.TestCase, files map[string]string, view View) {
		option := hegel.Draw(tc, hegel.SampledFrom([]string{"max_rows=", "max_rows=0", "max_rows=-1", "max_rows=1e3", "max_rows=99999999999999999999", "rows=5", "max_rows"}))
		files["views/"+view.File] = "-- materialize " + option + "\n" + view.SQL
	},
	"unknown key": func(_ hegel.TestCase, files map[string]string, _ View) {
		files["pack.toml"] = "matches = 1\n" + testManifest
	},
	"missing key": func(tc hegel.TestCase, files map[string]string, _ View) {
		key := hegel.Draw(tc, hegel.SampledFrom([]string{"name", "match"}))
		files["pack.toml"] = strings.Replace(testManifest, "\n"+key+" = ", "\n# ", 1)
	},
}

func TestPropertyLoad(t *testing.T) {
	root := t.TempDir()
	cases := 0
	load := func(ht *hegel.T, files map[string]string) (*Pack, error) {
		cases++
		dir := filepath.Join(root, strconv.Itoa(cases))
		if err := os.MkdirAll(filepath.Join(dir, "views"), 0o755); err != nil {
			ht.Fatal(err)
		}
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				ht.Fatal(err)
			}
		}
		ht.Note(fmt.Sprintf("%q", files))
		return Load(dir)
	}
	hegel.Test(t, func(ht *hegel.T) {
		p := hegel.Draw(ht, validPack)
		got, err := load(ht, p.files)
		if err != nil {
			ht.Fatalf("valid pack refused: %v", err)
		}
		if !reflect.DeepEqual(got.Views, p.views) {
			ht.Fatalf("loaded %+v, want %+v", got.Views, p.views)
		}

		twist := hegel.Draw(ht, hegel.SampledFrom(slices.Sorted(maps.Keys(packTwists))))
		packTwists[twist](ht, p.files, hegel.Draw(ht, hegel.SampledFrom(p.views)))
		if got, err := load(ht, p.files); err == nil || got != nil {
			ht.Fatalf("%s: loaded %+v, %v", twist, got, err)
		}
	})
}
