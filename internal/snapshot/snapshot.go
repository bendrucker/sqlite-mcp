// Package snapshot copies a SQLite database into a private in-memory database.
//
// SQLite never opens the source file. Even a read-only open of a WAL database
// rewrites its -shm index, and creates -shm and -wal files when the index is
// missing, all inside the owning app's folder. Instead the database and its
// journal files are copied into a private directory, checked for changes
// during the copy, and the online backup API copies that private copy into
// memory. Queries only ever touch the in-memory copy.
package snapshot

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Snapshot is an in-memory copy of a database on one pinned connection.
type Snapshot struct {
	db   *sql.DB
	Conn *sql.Conn
	// Taken is when the copy finished.
	Taken time.Time
	// Duration is how long the copy took.
	Duration time.Duration
	// Pages is the number of pages copied.
	Pages int
}

// Journal files copied with a database. A rollback journal is copied so that
// SQLite rolls back a transaction the copy caught midway. The -shm index is
// not copied: SQLite rebuilds it from the -wal file.
var sidecars = []string{"-wal", "-journal"}

// copyAttempts bounds retries when the source changes during a copy.
const copyAttempts = 5

// Take copies the database at source into a new in-memory database.
func Take(ctx context.Context, source string) (_ *Snapshot, err error) {
	start := time.Now()
	abs, err := filepath.Abs(source)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("", "sqlite-mcp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	local := filepath.Join(dir, "copy.db")
	if err := copyConsistent(ctx, abs, local); err != nil {
		return nil, err
	}

	src, err := sql.Open("sqlite3", localDSN(local))
	if err != nil {
		return nil, err
	}
	defer src.Close()
	srcConn, err := src.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("open copy of %s: %w", abs, err)
	}
	defer srcConn.Close()

	// A private in-memory database exists per connection, so pin one and keep
	// it for the snapshot's lifetime. The statement cache is off so that every
	// statement a caller runs is prepared, and so authorized, after setup.
	dst, err := sql.Open("sqlite3", "file::memory:?_stmt_cache_size=0")
	if err != nil {
		return nil, err
	}
	dst.SetMaxOpenConns(1)
	dstConn, err := dst.Conn(ctx)
	if err != nil {
		dst.Close()
		return nil, err
	}
	defer func() {
		if err != nil {
			dstConn.Close()
			dst.Close()
		}
	}()

	var pages int
	err = dstConn.Raw(func(d any) error {
		return srcConn.Raw(func(s any) error {
			b, err := d.(*sqlite3.SQLiteConn).Backup("main", s.(*sqlite3.SQLiteConn), "main")
			if err != nil {
				return err
			}
			done, stepErr := b.Step(-1)
			pages = b.PageCount()
			finishErr := b.Finish()
			if stepErr != nil {
				return stepErr
			}
			if !done {
				return errors.New("backup did not finish in one step")
			}
			return finishErr
		})
	})
	if err != nil {
		return nil, fmt.Errorf("copy %s: %w", abs, err)
	}

	return &Snapshot{
		db:       dst,
		Conn:     dstConn,
		Taken:    time.Now(),
		Duration: time.Since(start),
		Pages:    pages,
	}, nil
}

// localDSN opens the private copy. It is read-write so that SQLite can
// rebuild the WAL index and roll back a hot journal, in the private directory.
func localDSN(abs string) string {
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=rw"}
	return u.String()
}

// copyConsistent copies src and its journal files to dst, retrying until no
// file changed while it was copied.
func copyConsistent(ctx context.Context, src, dst string) error {
	for attempt := 0; attempt < copyAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
			}
		}
		before, err := fingerprint(src)
		if err != nil {
			return err
		}
		if err := copyFiles(src, dst); err != nil {
			return err
		}
		after, err := fingerprint(src)
		if err != nil {
			return err
		}
		if before.equal(after) {
			return nil
		}
	}
	return fmt.Errorf("%s kept changing while it was copied (%d attempts)", src, copyAttempts)
}

func copyFiles(src, dst string) error {
	if err := copyFile(src, dst); err != nil {
		return err
	}
	for _, suffix := range sidecars {
		err := copyFile(src+suffix, dst+suffix)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Remove(dst + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// state is what a copy is checked against: the WAL header when the database
// has a write-ahead log, otherwise every file's size, mtime and header.
//
// In WAL mode the app writes only to the log, and a checkpoint copies into
// the database only pages that stay in the log until it restarts. So a copy
// of the database followed by a copy of the log is consistent as long as the
// log did not restart in between, which changes the salt in its header.
// Frames appended during the copy are fine: SQLite's recovery keeps only
// whole transactions whose checksums hold. Without a log, any write may touch
// the database itself, so nothing may change.
type state struct {
	wal   []byte
	files []fileState
}

type fileState struct {
	exists      bool
	size, mtime int64
	head        []byte
}

const walHeaderSize = 32

func (a state) equal(b state) bool {
	if a.wal != nil || b.wal != nil {
		return a.wal != nil && b.wal != nil && bytes.Equal(a.wal, b.wal)
	}
	if len(a.files) != len(b.files) {
		return false
	}
	for i, f := range a.files {
		g := b.files[i]
		if f.exists != g.exists || f.size != g.size || f.mtime != g.mtime || !bytes.Equal(f.head, g.head) {
			return false
		}
	}
	return true
}

func fingerprint(path string) (state, error) {
	if head, err := readHead(path+"-wal", walHeaderSize); err == nil && len(head) == walHeaderSize {
		return state{wal: head}, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return state{}, err
	}
	var s state
	for _, p := range []string{path, path + "-wal", path + "-journal"} {
		fi, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) && p != path {
			s.files = append(s.files, fileState{})
			continue
		}
		if err != nil {
			return state{}, err
		}
		f := fileState{exists: true, size: fi.Size(), mtime: fi.ModTime().UnixNano()}
		if f.head, err = readHead(p, 100); err != nil {
			return state{}, err
		}
		s.files = append(s.files, f)
	}
	return s, nil
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, n)
	m, err := io.ReadFull(f, b)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return b[:m], nil
}

// Close releases the in-memory database.
func (s *Snapshot) Close() error {
	return errors.Join(s.Conn.Close(), s.db.Close())
}
