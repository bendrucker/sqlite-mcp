package snapshot

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

// App containers put databases under "Application Support", so paths with
// spaces and other URI-special characters must open as files, not URIs.
func TestTakeAwkwardPath(t *testing.T) {
	src := testdb.Create(t)
	dir := filepath.Join(t.TempDir(), "Application Support", "db?#%")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "app.db")
	// Checkpoint so the main file holds everything, then copy it.
	db, _ := sql.Open("sqlite3", src)
	db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	db.Close()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}

	snap, err := Take(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var n int
	if err := snap.Conn.QueryRowContext(context.Background(), "SELECT count(*) FROM item").Scan(&n); err != nil || n != 2 {
		t.Fatalf("count %d, %v", n, err)
	}
	if snap.Pages == 0 {
		t.Error("no pages copied")
	}
}

func TestTakeMissing(t *testing.T) {
	if _, err := Take(context.Background(), filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Error("opened a missing file")
	}
}
