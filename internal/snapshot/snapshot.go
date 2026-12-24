// Package snapshot copies a SQLite database into a private in-memory database.
//
// SQLite never opens the source file. Even a read-only open of a WAL database
// rewrites its -shm index, and creates -shm and -wal files when the index is
// missing, all inside the owning app's folder. Instead the database and the
// committed pages of its write-ahead log are read into memory and checked for
// changes during the read, and SQLite opens that image. Nothing is written to
// disk: a copy there could be read or replaced by any process of the same user,
// which is what the source's privacy protection exists to prevent.
package snapshot

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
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

// copyAttempts bounds retries when the source changes during a copy.
const copyAttempts = 5

// maxImage is SQLite's largest single allocation. A snapshot is one, so no
// heap limit allows a bigger database.
const maxImage = 2147483391

// Take copies the database at source into a new in-memory database.
func Take(ctx context.Context, source string) (_ *Snapshot, err error) {
	start := time.Now()
	abs, err := filepath.Abs(source)
	if err != nil {
		return nil, err
	}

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

	var limit int64
	if err := dstConn.QueryRowContext(ctx, "PRAGMA hard_heap_limit").Scan(&limit); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxImage {
		limit = maxImage
	}
	// SQLite would otherwise spill sorts and temp tables to files.
	if _, err := dstConn.ExecContext(ctx, "PRAGMA temp_store=MEMORY"); err != nil {
		return nil, err
	}
	image, err := readConsistent(ctx, abs, limit)
	if err != nil {
		return nil, err
	}
	var pages int
	if len(image) > 0 {
		pages = len(image) / pageSize(image)
		err = dstConn.Raw(func(d any) error { return d.(*sqlite3.SQLiteConn).Deserialize(image, "main") })
		if err == nil {
			// Deserialize doesn't read the database, so do it here.
			var version int64
			err = dstConn.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version)
		}
	}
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

// readConsistent reads src and its journal files into one database image,
// retrying until no file changed while it was read.
func readConsistent(ctx context.Context, src string, limit int64) ([]byte, error) {
	for attempt := range copyAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
			}
		}
		before, err := fingerprint(src)
		if err != nil {
			return nil, err
		}
		files, err := readFiles(ctx, src, limit)
		if err != nil {
			return nil, err
		}
		// Check this before the files are compared: the app writes the last pages
		// of such a transaction before it commits, and the comparison catches that.
		done, err := committed(files.journal)
		if err != nil {
			return nil, err
		}
		if done {
			files.journal = nil
		}
		after, err := fingerprint(src)
		if err != nil {
			return nil, err
		}
		// Recovery waits until here because a busy app can restart its log in
		// the time that checksumming the log takes.
		if before.equal(after) {
			return files.image(ctx, limit)
		}
	}
	return nil, fmt.Errorf("%s kept changing while it was copied (%d attempts)", src, copyAttempts)
}

// files is the raw content of a database and its journals.
type files struct {
	db, journal, wal []byte
}

func readFiles(ctx context.Context, src string, limit int64) (f files, err error) {
	if f.db, err = readFile(ctx, src, limit); err != nil {
		return files{}, err
	}
	// A log can outgrow both the database and its limit, since it keeps old
	// versions of a page. Only the image that comes out of it counts.
	for suffix, b := range map[string]*[]byte{"-journal": &f.journal, "-wal": &f.wal} {
		if *b, err = readFile(ctx, src+suffix, maxImage); err != nil && !errors.Is(err, os.ErrNotExist) {
			return files{}, err
		}
	}
	return f, nil
}

// image returns the database as SQLite would see it after rolling back an
// unfinished transaction and reading the log.
func (f files) image(ctx context.Context, limit int64) ([]byte, error) {
	if len(f.db) == 0 {
		return nil, nil
	}
	image, err := applyJournal(ctx, f.db, f.journal, limit)
	if err != nil {
		return nil, err
	}
	if image, err = applyWAL(ctx, image, f.wal, limit); err != nil {
		return nil, err
	}
	if len(image) == 0 {
		return nil, nil
	}
	if len(image) < headerSize || string(image[:16]) != "SQLite format 3\x00" {
		return nil, errors.New("file is not a database")
	}
	// The image has no log, so mark it as a rollback-journal database.
	// Leave any other version alone, so SQLite refuses a format it can't read.
	for i := 18; i < 20; i++ {
		if image[i] == 2 {
			image[i] = 1
		}
	}
	return image, nil
}

func readFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() > limit {
		return nil, fmt.Errorf("%s: %d bytes is over the %d byte limit", path, fi.Size(), limit)
	}
	b := make([]byte, fi.Size())
	n := 0
	for n < len(b) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m, err := f.Read(b[n:min(n+1<<20, len(b))])
		n += m
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return b[:n], nil
}

// openRegular opens a regular file for reading. It doesn't block on a FIFO or
// follow symlinks: SQLite keeps a database's log beside the real file, so a copy
// made through a link would miss it, and could be of a file config doesn't name.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(realRoot(path), os.O_RDONLY|syscall.O_NONBLOCK|noLinks, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s goes through a symlink: configure the real path", path)
	}
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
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
	f, err := openRegular(path)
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
