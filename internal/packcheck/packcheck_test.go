package packcheck_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bendrucker/sqlite-mcp/internal/pack"
	"github.com/bendrucker/sqlite-mcp/internal/packcheck"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

func TestExamplePack(t *testing.T) {
	p, err := pack.Load(filepath.Join("..", "..", "examples", "pack"))
	if err != nil {
		t.Fatal(err)
	}
	// Against its own fixture, and against the test database it describes.
	for _, db := range []string{"", testdb.Create(t)} {
		r, err := packcheck.Check(context.Background(), p, db)
		if err != nil {
			t.Fatal(err)
		}
		if !r.OK() || len(r.Unread) != 0 {
			t.Errorf("%s: %+v", db, r)
		}
		if len(r.Status.Views) != 2 || *r.Status.Views[1].Rows != 2 {
			t.Errorf("%s: views %+v", db, r.Status.Views)
		}
	}
}

func TestUnrequiredRead(t *testing.T) {
	src := filepath.Join("..", "..", "examples", "pack")
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "pack.toml")
	b, _ := os.ReadFile(manifest)
	// Drop item.created from requires. The view still applies, because the
	// column exists, but the check catches the gap.
	b = []byte(strings.Replace(string(b), `item = ["id", "name", "created"]`, `item = ["id", "name", "photo"]`, 1))
	if err := os.WriteFile(manifest, b, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := pack.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := packcheck.Check(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.OK() || strings.Join(r.Unrequired, ",") != "item.created" || strings.Join(r.Unread, ",") != "item.photo" {
		t.Errorf("%+v", r)
	}
}
