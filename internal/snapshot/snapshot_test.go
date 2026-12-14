package snapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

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

// listing records each file in dir with its size, mtime and content.
func listing(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		m[e.Name()] = fmt.Sprintf("%d %d %x", fi.Size(), fi.ModTime().UnixNano(), sha256.Sum256(b))
	}
	return m
}

// openWriter opens the fixture as its app would and leaves frames in the
// write-ahead log, which a checkpoint on close would otherwise fold away.
func openWriter(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := testdb.Create(t)
	db, err := sql.Open("sqlite3", path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0; INSERT INTO item (id, name) VALUES (3, 'Chain 12s')"); err != nil {
		t.Fatal(err)
	}
	return path, db
}

// The app's folder must look the same after a snapshot as before it.
func TestTakeLeavesSourceUntouched(t *testing.T) {
	path, _ := openWriter(t)
	before := listing(t, filepath.Dir(path))
	if _, ok := before["app.db-wal"]; !ok {
		t.Fatalf("fixture has no -wal: %v", before)
	}

	snap, err := Take(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var n int
	if err := snap.Conn.QueryRowContext(context.Background(), "SELECT count(*) FROM item").Scan(&n); err != nil || n != 3 {
		t.Fatalf("count %d, %v: frames in the -wal are missing", n, err)
	}
	if after := listing(t, filepath.Dir(path)); !reflect.DeepEqual(before, after) {
		t.Errorf("source folder changed:\nbefore %v\nafter  %v", before, after)
	}
}

// A WAL database with no -shm index, like a copy an app keeps as a backup, is
// where a SQLite open would create files.
func TestTakeWALWithoutIndex(t *testing.T) {
	path, _ := openWriter(t)
	dir := filepath.Join(t.TempDir(), "Backups")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "main.sqlite"+suffix), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := listing(t, dir)

	snap, err := Take(context.Background(), filepath.Join(dir, "main.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var n int
	if err := snap.Conn.QueryRowContext(context.Background(), "SELECT count(*) FROM item").Scan(&n); err != nil || n != 3 {
		t.Fatalf("count %d, %v", n, err)
	}
	if after := listing(t, dir); !reflect.DeepEqual(before, after) {
		t.Errorf("folder changed:\nbefore %v\nafter  %v", before, after)
	}
}

func TestFingerprint(t *testing.T) {
	path, db := openWriter(t)
	before, err := fingerprint(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.wal == nil {
		t.Fatal("no WAL header read")
	}

	// Appending frames leaves the header alone.
	if _, err := db.Exec("INSERT INTO item (id, name) VALUES (4, 'Brake pads')"); err != nil {
		t.Fatal(err)
	}
	if after, _ := fingerprint(path); !before.equal(after) {
		t.Error("appended frames counted as a change")
	}

	// Restarting the log changes its salt.
	if _, err := db.Exec("PRAGMA wal_checkpoint(RESTART); INSERT INTO item (id, name) VALUES (5, 'Cable')"); err != nil {
		t.Fatal(err)
	}
	if after, _ := fingerprint(path); before.equal(after) {
		t.Error("restarted log not counted as a change")
	}

	// Without a log, any change to the database counts.
	plain := testdb.Create(t)
	if _, err := os.Stat(plain + "-wal"); err == nil {
		t.Fatal("fixture kept its -wal after closing")
	}
	a, err := fingerprint(plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(plain, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b, _ := fingerprint(plain); a.equal(b) {
		t.Error("touched database not counted as a change")
	}
}
