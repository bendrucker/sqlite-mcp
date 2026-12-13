// Package snapshot copies a SQLite database into a private in-memory database.
//
// The source is opened read-only and copied with the online backup API, which
// holds one read transaction for the whole copy, so the copy is consistent
// even while the owning app writes. Queries never touch the source file.
package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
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

// Take copies the database at source into a new in-memory database.
func Take(ctx context.Context, source string) (_ *Snapshot, err error) {
	start := time.Now()
	abs, err := filepath.Abs(source)
	if err != nil {
		return nil, err
	}

	src, err := sql.Open("sqlite3", SourceDSN(abs))
	if err != nil {
		return nil, err
	}
	defer src.Close()
	srcConn, err := src.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", abs, err)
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

// SourceDSN is the read-only URI used to open a source database.
func SourceDSN(abs string) string {
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_stmt_cache_size=0"}
	return u.String()
}

// Close releases the in-memory database.
func (s *Snapshot) Close() error {
	return errors.Join(s.Conn.Close(), s.db.Close())
}
