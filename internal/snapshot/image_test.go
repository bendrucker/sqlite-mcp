package snapshot

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

// The source can be a file only this process may read, so no part of it may
// reach a directory that other processes of the same user can open.
func TestTakeWritesNoFiles(t *testing.T) {
	path, _ := openWriter(t)
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)
	t.Setenv("SQLITE_TMPDIR", missing)

	snap, err := Take(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var n int
	if err := snap.Conn.QueryRowContext(t.Context(), "SELECT count(*) FROM item").Scan(&n); err != nil || n != 3 {
		t.Fatalf("count %d, %v", n, err)
	}
	var store int
	if err := snap.Conn.QueryRowContext(t.Context(), "PRAGMA temp_store").Scan(&store); err != nil || store != 2 {
		t.Errorf("temp_store = %d, %v; want 2, so sorts and temp tables stay in memory", store, err)
	}
}

func TestTakeMatchesWriter(t *testing.T) {
	const fill = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 400) INSERT INTO t (v) SELECT hex(randomblob(200)) FROM n;"
	for _, tt := range []struct {
		name     string
		pageSize int
		sql      string
	}{
		{name: "several commits", pageSize: 4096, sql: fill + fill + "UPDATE t SET v = 'x' WHERE id % 3 = 0;"},
		{name: "smallest page", pageSize: 512, sql: fill + "DELETE FROM t WHERE id < 100;"},
		{name: "largest page", pageSize: 65536, sql: fill + "UPDATE t SET v = 'x' WHERE id = 7;"},
		{name: "vacuum shrinks the database", pageSize: 4096, sql: fill + fill + "PRAGMA wal_checkpoint; DELETE FROM t WHERE id > 20; VACUUM;"},
		{name: "log restarted over older frames", pageSize: 4096, sql: fill + fill + "PRAGMA wal_checkpoint(RESTART); UPDATE t SET v = 'y' WHERE id = 1;"},
		{name: "uncommitted pages in the log", pageSize: 4096, sql: fill + "PRAGMA cache_size=5; BEGIN; UPDATE t SET v = 'z';"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.db")
			w := open(t, path)
			if _, err := w.Exec(fmt.Sprintf("PRAGMA page_size=%d; PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT);", tt.pageSize) + tt.sql); err != nil {
				t.Fatal(err)
			}
			snap, err := Take(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer snap.Close()
			got := summary(t, snap.Conn)
			reader, err := open(t, path).Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if want := summary(t, reader); got != want {
				t.Errorf("got %s\nwant %s", got, want)
			}
		})
	}
}

func open(t testing.TB, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func summary(t *testing.T, conn *sql.Conn) string {
	t.Helper()
	var check, rows string
	if err := conn.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&check); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(t.Context(), "SELECT count(*) || ' ' || group_concat(id || v) FROM (SELECT * FROM t ORDER BY id)").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return check + " " + rows
}

func TestTakeRefuses(t *testing.T) {
	fifo := func(t *testing.T, path string) {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, path string)
	}{
		{name: "database is a fifo", setup: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			fifo(t, path)
		}},
		{name: "log is a fifo", setup: func(t *testing.T, path string) { fifo(t, path+"-wal") }},
		{name: "journal is a fifo", setup: func(t *testing.T, path string) { fifo(t, path+"-journal") }},
		{name: "not a database", setup: func(t *testing.T, path string) {
			if err := os.WriteFile(path, make([]byte, 4096), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "too short for a header, with a journal", setup: func(t *testing.T, path string) {
			journal := make([]byte, 1024)
			copy(journal, journalMagic)
			binary.BigEndian.PutUint32(journal[16:], 1)
			binary.BigEndian.PutUint32(journal[20:], journalSector)
			if err := errors.Join(os.WriteFile(path, []byte("SQLite"), 0o600), os.WriteFile(path+"-journal", journal, 0o600)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "format from a later SQLite", setup: func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt([]byte{3, 3}, 18)
			if err := errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "larger than the limit", setup: func(t *testing.T, path string) {
			if err := os.Truncate(path, maxImage+1); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.db")
			if _, err := open(t, path).Exec("CREATE TABLE t (id)"); err != nil {
				t.Fatal(err)
			}
			tt.setup(t, path)
			done := make(chan error, 1)
			go func() {
				snap, err := Take(context.Background(), path)
				if err == nil {
					snap.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("snapshot succeeded")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("snapshot is still blocked")
			}
		})
	}
}

// The log is beside the real file, so a copy through a link would be stale.
func TestTakeRefusesLinks(t *testing.T) {
	link := func(t *testing.T, path string) {
		t.Helper()
		if err := errors.Join(os.Rename(path, path+".real"), os.Symlink(path+".real", path)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name string
		// darwin marks a link that only macOS can refuse.
		darwin bool
		setup  func(t *testing.T, path string)
	}{
		{name: "database", setup: link},
		{name: "log", setup: func(t *testing.T, path string) { link(t, path+"-wal") }},
		{name: "folder", darwin: true, setup: func(t *testing.T, path string) { link(t, filepath.Dir(path)) }},
		{name: "folder above", darwin: true, setup: func(t *testing.T, path string) { link(t, filepath.Dir(filepath.Dir(path))) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.darwin && runtime.GOOS != "darwin" {
				t.Skip("only macOS refuses links in every component")
			}
			dir := filepath.Join(t.TempDir(), "container", "data")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "app.db")
			if _, err := open(t, path).Exec("PRAGMA journal_mode=WAL; CREATE TABLE t (id)"); err != nil {
				t.Fatal(err)
			}
			tt.setup(t, path)
			snap, err := Take(t.Context(), path)
			if err == nil {
				snap.Close()
				t.Fatal("snapshot succeeded")
			}
			if !strings.Contains(err.Error(), "configure the real path") {
				t.Errorf("error doesn't say what to do: %v", err)
			}
		})
	}
}

// A transaction over several databases commits when its super-journal is
// deleted. Until then its journal rolls back, and after that it must not.
func TestTakeSeveralDatabases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	exec := func(db *sql.DB, query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	w := open(t, path)
	exec(w, "PRAGMA cache_size=2; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 200) INSERT INTO t (v) SELECT 'old' || hex(zeroblob(200)) FROM n; BEGIN; UPDATE t SET v = 'new' || hex(zeroblob(200))")
	unfinished, journal := read(path), read(path+"-journal")
	exec(w, "COMMIT")
	finished := read(path)

	for _, tt := range []struct {
		name    string
		image   []byte
		super   []byte
		damaged bool
		want    string
	}{
		{name: "unfinished", image: unfinished, super: []byte("app.db-journal\x00"), want: "old"},
		{name: "committed", image: finished, want: "new"},
		{name: "committed, with an empty file left", image: finished, super: []byte{}, want: "new"},
		{name: "damaged name", image: unfinished, damaged: true, want: "old"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.db")
			super := path + "-mj000000900"
			tail := appendSuper(journal, super)
			if tt.damaged {
				tail[len(tail)-9]++
			}
			err := errors.Join(os.WriteFile(path, tt.image, 0o600), os.WriteFile(path+"-journal", tail, 0o600))
			if tt.super != nil {
				err = errors.Join(err, os.WriteFile(super, tt.super, 0o600))
			}
			if err != nil {
				t.Fatal(err)
			}
			const query = "SELECT count(*) || min(substr(v, 1, 3)) || max(substr(v, 1, 3)) FROM t"
			want := "200" + tt.want + tt.want
			snap, err := Take(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer snap.Close()
			var got, reader string
			if err := snap.Conn.QueryRowContext(t.Context(), query).Scan(&got); err != nil || got != want {
				t.Errorf("snapshot has %q, %v; want %q", got, err, want)
			}
			if err := open(t, path).QueryRow(query).Scan(&reader); err != nil || reader != want {
				t.Errorf("SQLite reads %q, %v; want %q", reader, err, want)
			}
		})
	}
}

// A log keeps every version of a page, so it can be far bigger than the image.
func TestReadLogLargerThanLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	w := open(t, path)
	if _, err := w.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t (v) VALUES ('a')"); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if _, err := w.Exec("UPDATE t SET v = v || 'a'"); err != nil {
			t.Fatal(err)
		}
	}
	const limit = 64 << 10
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() <= limit {
		t.Fatalf("log is %d bytes, %v; want more than the limit", fi.Size(), err)
	}
	if _, err := readConsistent(t.Context(), path, limit); err != nil {
		t.Fatal(err)
	}
}

func appendSuper(journal []byte, name string) []byte {
	var sum uint32
	for _, b := range []byte(name) {
		sum += uint32(b)
	}
	b := binary.BigEndian.AppendUint32(bytes.Clone(journal), lockByte/4096+1)
	b = append(b, name...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(name)))
	b = binary.BigEndian.AppendUint32(b, sum)
	return append(b, journalMagic...)
}

// FuzzApplyJournal checks applyJournal against SQLite's own rollback.
func FuzzApplyJournal(f *testing.F) {
	path := filepath.Join(f.TempDir(), "app.db")
	db := open(f, path)
	if _, err := db.Exec("PRAGMA page_size=512; PRAGMA cache_size=2; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20) INSERT INTO t (v) SELECT hex(randomblob(150)) FROM n; BEGIN; UPDATE t SET v = hex(randomblob(150)); INSERT INTO t (v) SELECT v FROM t"); err != nil {
		f.Fatal(err)
	}
	image, err := os.ReadFile(path)
	if err != nil {
		f.Fatal(err)
	}
	journal, err := os.ReadFile(path + "-journal")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(journal)
	for n := 512; n < len(journal); n += 2 * (512 + 8) {
		f.Add(journal[:n])
	}
	unsynced := append([]byte{}, journal...)
	copy(unsynced[8:], "\xff\xff\xff\xff")
	f.Add(unsynced)
	f.Fuzz(func(t *testing.T, journal []byte) {
		compareWithSQLite(t, image, "-journal", journal)
	})
}

// FuzzApplyWAL checks applyWAL against SQLite's own recovery.
func FuzzApplyWAL(f *testing.F) {
	path := filepath.Join(f.TempDir(), "app.db")
	db := open(f, path)
	if _, err := db.Exec("PRAGMA page_size=512; PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t (v) VALUES ('a'); PRAGMA wal_checkpoint(RESTART); INSERT INTO t (v) VALUES ('b'); INSERT INTO t (v) VALUES (hex(randomblob(900))); DELETE FROM t WHERE id = 1"); err != nil {
		f.Fatal(err)
	}
	image, err := os.ReadFile(path)
	if err != nil {
		f.Fatal(err)
	}
	wal, err := os.ReadFile(path + "-wal")
	if err != nil {
		f.Fatal(err)
	}
	const frame = frameHeaderSize + 512
	f.Add(wal)
	for n := walHeaderSize; n < len(wal); n += frame {
		f.Add(wal[:n])
	}
	f.Fuzz(func(t *testing.T, wal []byte) {
		compareWithSQLite(t, image, "-wal", wal)
	})
}

func serialize(t *testing.T, conn *sql.Conn) []byte {
	t.Helper()
	var image []byte
	if err := conn.Raw(func(d any) (err error) {
		image, err = d.(*sqlite3.SQLiteConn).Serialize("main")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Pages past the size in the header aren't part of the database.
	var pages, size int
	if err := errors.Join(
		conn.QueryRowContext(t.Context(), "PRAGMA page_count").Scan(&pages),
		conn.QueryRowContext(t.Context(), "PRAGMA page_size").Scan(&size),
	); err != nil {
		t.Fatal(err)
	}
	return image[:min(pages*size, len(image))]
}

func compareWithSQLite(t *testing.T, image []byte, suffix string, log []byte) {
	t.Helper()
	copied := filepath.Join(t.TempDir(), "app.db")
	if err := errors.Join(os.WriteFile(copied, image, 0o600), os.WriteFile(copied+suffix, log, 0o600)); err != nil {
		t.Fatal(err)
	}
	// Opening the file makes SQLite roll it back, so read it first.
	got, gotErr := readConsistent(t.Context(), copied, 1<<26)
	conn, err := open(t, copied).Conn(t.Context())
	if err != nil {
		return
	}
	defer conn.Close()
	if gotErr != nil && strings.Contains(gotErr.Error(), "byte limit") {
		return
	}
	var version int
	if err := errors.Join(
		conn.QueryRowContext(t.Context(), "PRAGMA schema_version").Scan(&version),
		conn.QueryRowContext(t.Context(), "PRAGMA page_count").Scan(&version),
	); err != nil {
		return
	}
	if gotErr != nil {
		t.Fatalf("SQLite reads this file, readConsistent failed: %v", gotErr)
	}
	if len(got) == 0 {
		if err := conn.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema").Scan(&version); err != nil || version != 0 {
			t.Fatalf("the image is empty, but SQLite finds %d objects, %v", version, err)
		}
		return
	}
	want := serialize(t, conn)
	loaded, err := open(t, "file::memory:").Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if err := loaded.Raw(func(d any) error { return d.(*sqlite3.SQLiteConn).Deserialize(got, "main") }); err != nil {
		t.Fatal(err)
	}
	if err := loaded.QueryRowContext(t.Context(), "PRAGMA schema_version").Scan(&version); err != nil {
		t.Fatalf("SQLite reads this file, but not the image: %v", err)
	}
	got = serialize(t, loaded)
	if len(want) >= 20 {
		want[18], want[19] = 1, 1
	}
	if string(got) != string(want) {
		t.Errorf("image differs from SQLite's: %d and %d bytes", len(got), len(want))
	}
}
