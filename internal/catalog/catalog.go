// Package catalog holds the configured databases and their current snapshots.
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/bendrucker/sqlite-mcp/internal/config"
	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
	"github.com/bendrucker/sqlite-mcp/internal/snapshot"
)

// ErrUnknownDatabase is returned for a name the catalog doesn't hold.
var ErrUnknownDatabase = errors.New("unknown database")

// ErrNoSnapshot is returned when a database has never been snapshotted.
var ErrNoSnapshot = errors.New("no snapshot")

// Catalog is the set of configured databases, by name.
type Catalog struct {
	byName map[string]*Database
}

// New builds a catalog. It takes no snapshots; call Refresh or Use for that.
func New(dbs []config.Database) *Catalog {
	c := &Catalog{byName: map[string]*Database{}}
	for _, d := range dbs {
		views := make([]sandbox.View, 0, len(d.Views))
		for _, name := range slices.Sorted(maps.Keys(d.Views)) {
			views = append(views, sandbox.View{Name: name, SQL: d.Views[name]})
		}
		c.byName[d.Name] = &Database{
			Name:    d.Name,
			Pattern: d.Path,
			Notes:   d.NotesText,
			views:   views,
			refresh: d.Refresh.Duration,
			now:     time.Now,
		}
	}
	return c
}

// Names returns database names in order.
func (c *Catalog) Names() []string {
	return slices.Sorted(maps.Keys(c.byName))
}

// Get returns the named database.
func (c *Catalog) Get(name string) (*Database, error) {
	d, ok := c.byName[name]
	if !ok {
		return nil, fmt.Errorf("%w %q; known: %v", ErrUnknownDatabase, name, c.Names())
	}
	return d, nil
}

// RefreshAll snapshots every database and returns their statuses.
func (c *Catalog) RefreshAll(ctx context.Context) []Status {
	statuses := make([]Status, 0, len(c.byName))
	for _, name := range c.Names() {
		d := c.byName[name]
		d.mu.Lock()
		d.refreshLocked(ctx, true)
		statuses = append(statuses, d.statusLocked())
		d.mu.Unlock()
	}
	return statuses
}

// Close releases every snapshot.
func (c *Catalog) Close() error {
	var errs []error
	for _, d := range c.byName {
		d.mu.Lock()
		if d.snap != nil {
			errs = append(errs, d.snap.Close())
			d.snap = nil
		}
		d.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Database is one configured source and its current snapshot.
type Database struct {
	Name    string
	Pattern string
	Notes   string

	views   []sandbox.View
	refresh time.Duration
	now     func() time.Time

	mu        sync.Mutex
	snap      *snapshot.Snapshot
	viewState []sandbox.ViewStatus
	source    string
	stamp     stamp
	checked   time.Time
	lastErr   error
}

// Status describes a database's snapshot.
type Status struct {
	Name       string               `json:"name"`
	Path       string               `json:"path"`
	SizeBytes  int64                `json:"size_bytes,omitempty"`
	TakenAt    *time.Time           `json:"snapshot_taken_at,omitempty"`
	AgeSeconds float64              `json:"snapshot_age_seconds,omitempty"`
	TookMillis int64                `json:"snapshot_took_ms,omitempty"`
	Error      string               `json:"error,omitempty"`
	Views      []sandbox.ViewStatus `json:"views,omitempty"`
}

// Use runs fn against the current snapshot, refreshing it first if the source
// changed and the refresh interval has passed. If a refresh fails and an older
// snapshot exists, fn runs against the older one and Status.Error says why.
func (d *Database) Use(ctx context.Context, fn func(conn *sql.Conn, st Status) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refreshLocked(ctx, false)
	if d.snap == nil {
		return fmt.Errorf("database %q has %w: %w", d.Name, ErrNoSnapshot, d.lastErr)
	}
	return fn(d.snap.Conn, d.statusLocked())
}

// Status reports the snapshot without refreshing it.
func (d *Database) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.statusLocked()
}

func (d *Database) statusLocked() Status {
	st := Status{Name: d.Name, Path: d.source, Views: d.viewState}
	if st.Path == "" {
		st.Path = d.Pattern
	}
	if d.lastErr != nil {
		st.Error = d.lastErr.Error()
	}
	if d.snap != nil {
		taken := d.snap.Taken
		st.TakenAt = &taken
		st.AgeSeconds = d.now().Sub(taken).Round(time.Millisecond).Seconds()
		st.TookMillis = d.snap.Duration.Milliseconds()
		st.SizeBytes = d.stamp.size
	}
	return st
}

func (d *Database) refreshLocked(ctx context.Context, force bool) {
	now := d.now()
	if !force && d.snap != nil && now.Sub(d.checked) < d.refresh {
		return
	}
	d.checked = now

	source, err := config.Resolve(d.Pattern)
	if err != nil {
		d.lastErr = err
		return
	}
	s, err := stat(source)
	if err != nil {
		d.lastErr = err
		return
	}
	if !force && d.snap != nil && source == d.source && s == d.stamp {
		return
	}

	snap, err := snapshot.Take(ctx, source)
	if err != nil {
		d.lastErr = err
		return
	}
	views, err := sandbox.Apply(ctx, snap.Conn, slices.Clone(d.views))
	if err != nil {
		snap.Close()
		d.lastErr = err
		return
	}
	if d.snap != nil {
		d.snap.Close()
	}
	d.snap, d.viewState, d.source, d.stamp, d.lastErr = snap, views, source, s, nil
}

// stamp identifies a version of a database file and its write-ahead log.
type stamp struct {
	mtime, walMtime time.Time
	size, walSize   int64
}

func stat(path string) (stamp, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return stamp{}, err
	}
	s := stamp{mtime: fi.ModTime(), size: fi.Size()}
	if wal, err := os.Stat(path + "-wal"); err == nil {
		s.walMtime, s.walSize = wal.ModTime(), wal.Size()
	}
	return s, nil
}
