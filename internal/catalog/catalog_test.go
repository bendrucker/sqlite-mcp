package catalog

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bendrucker/sqlite-mcp/internal/config"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

func dbConfig(path string, refresh time.Duration) config.Database {
	return config.Database{
		Name:    "app",
		Path:    path,
		Refresh: config.Duration{Duration: refresh},
		Views:   map[string]string{"names": "SELECT name FROM item", "broken": "SELECT nope FROM item"},
	}
}

func count(t *testing.T, d *Database) int {
	t.Helper()
	var n int
	err := d.Use(context.Background(), func(conn *sql.Conn, _ Status) error {
		return conn.QueryRowContext(context.Background(), "SELECT count(*) FROM item").Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRefresh(t *testing.T) {
	path := testdb.Create(t)
	c := New([]config.Database{dbConfig(path, 0)})
	defer c.Close()
	statuses := c.RefreshAll(context.Background())
	if statuses[0].Error != "" || len(statuses[0].Views) != 2 {
		t.Fatalf("status: %+v", statuses[0])
	}
	for _, v := range statuses[0].Views {
		if (v.Name == "broken") != (v.Error != "") {
			t.Errorf("view %+v", v)
		}
	}

	d, _ := c.Get("app")
	if n := count(t, d); n != 2 {
		t.Fatalf("count %d", n)
	}

	src, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("INSERT INTO item (name) VALUES ('Chain 12s')"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d); n != 3 {
		t.Errorf("after write: count %d, want 3", n)
	}
}

func TestRefreshInterval(t *testing.T) {
	path := testdb.Create(t)
	c := New([]config.Database{dbConfig(path, time.Hour)})
	defer c.Close()
	c.RefreshAll(context.Background())
	d, _ := c.Get("app")

	src, _ := sql.Open("sqlite3", path)
	defer src.Close()
	if _, err := src.Exec("INSERT INTO item (name) VALUES ('Chain 12s')"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d); n != 2 {
		t.Errorf("within interval: count %d, want the old 2", n)
	}
	d.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if n := count(t, d); n != 3 {
		t.Errorf("after interval: count %d, want 3", n)
	}
}

func TestRefreshDeadline(t *testing.T) {
	path := testdb.Create(t)
	c := New([]config.Database{dbConfig(path, 0)})
	defer c.Close()
	d, _ := c.Get("app")

	// A caller that has already given up doesn't cancel the refresh it
	// triggered, so the next caller finds the snapshot ready.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if err := d.Use(ctx, func(*sql.Conn, Status) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("use with a canceled context: %v, called %v", err, called)
	}

	// A refresh past its own deadline fails, and the previous snapshot serves.
	src, _ := sql.Open("sqlite3", path)
	defer src.Close()
	if _, err := src.Exec("INSERT INTO item (name) VALUES ('Chain 12s')"); err != nil {
		t.Fatal(err)
	}
	d.refreshTimeout = time.Nanosecond
	var st Status
	if err := d.Use(context.Background(), func(_ *sql.Conn, s Status) error { st = s; return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Error, "refresh timed out") {
		t.Errorf("status: %+v", st)
	}
	if n := count(t, d); n != 2 {
		t.Errorf("count %d, want the previous snapshot's 2", n)
	}
}

func TestKeepsLastGoodSnapshot(t *testing.T) {
	path := testdb.Create(t)
	c := New([]config.Database{dbConfig(path, 0)})
	defer c.Close()
	c.RefreshAll(context.Background())
	d, _ := c.Get("app")

	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	var st Status
	if err := d.Use(context.Background(), func(_ *sql.Conn, s Status) error { st = s; return nil }); err != nil {
		t.Fatal(err)
	}
	if st.Error == "" || st.TakenAt == nil {
		t.Errorf("status after source vanished: %+v", st)
	}
	if n := count(t, d); n != 2 {
		t.Errorf("count %d", n)
	}
}

func TestMissingAndAmbiguous(t *testing.T) {
	dir := t.TempDir()
	c := New([]config.Database{dbConfig(filepath.Join(dir, "*", "app.db"), 0)})
	defer c.Close()
	if st := c.RefreshAll(context.Background()); !strings.Contains(st[0].Error, "no file") {
		t.Errorf("missing: %+v", st[0])
	}
	d, _ := c.Get("app")
	if err := d.Use(context.Background(), func(*sql.Conn, Status) error { return nil }); err == nil {
		t.Error("Use without a snapshot succeeded")
	}
	if _, err := c.Get("other"); err == nil {
		t.Error("unknown database")
	}
}

// A writer keeps two tables in step inside each transaction. Every snapshot
// must see them equal, which shows the copy is one consistent read.
//
// The writer never pauses, so a refresh may find the log restarted on every
// attempt and refuse the copy, keeping the snapshot it had. That refusal is
// the safe outcome, not a failure; the test needs only that some refreshes
// succeed and that no snapshot is torn.
func TestConsistentUnderConcurrentWrites(t *testing.T) {
	path := testdb.Create(t)
	src, err := sql.Open("sqlite3", path+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("CREATE TABLE a (x); CREATE TABLE b (x)"); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			tx, err := src.Begin()
			if err != nil {
				continue
			}
			tx.Exec("INSERT INTO a VALUES (?)", i)
			tx.Exec("INSERT INTO b VALUES (?)", i)
			tx.Commit()
		}
	}()

	c := New([]config.Database{{Name: "app", Path: path}})
	defer c.Close()
	d, _ := c.Get("app")
	fresh := 0
	for range 50 {
		c.RefreshAll(context.Background())
		err := d.Use(context.Background(), func(conn *sql.Conn, st Status) error {
			switch {
			case st.Error == "":
				fresh++
			case !strings.Contains(st.Error, "kept changing"):
				t.Errorf("refresh: %s", st.Error)
			}
			var a, b int
			if err := conn.QueryRowContext(context.Background(), "SELECT (SELECT count(*) FROM a), (SELECT count(*) FROM b)").Scan(&a, &b); err != nil {
				return err
			}
			if a != b {
				t.Errorf("torn snapshot: a=%d b=%d", a, b)
			}
			return nil
		})
		if errors.Is(err, ErrNoSnapshot) && strings.Contains(err.Error(), "kept changing") {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	if fresh == 0 {
		t.Error("every refresh refused its copy")
	}
}
