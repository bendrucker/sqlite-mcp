package sandbox

import (
	"database/sql"
	"fmt"
)

// SetHeapLimit sets SQLite's process-wide hard heap limit, in bytes. Every
// snapshot and everything a pack materializes counts toward it; an
// allocation past it fails with SQLITE_NOMEM, which fails that refresh and
// leaves the previous snapshot serving. Zero removes the limit.
func SetHeapLimit(n int64) error {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(fmt.Sprintf("PRAGMA hard_heap_limit=%d", n)); err != nil {
		return fmt.Errorf("PRAGMA hard_heap_limit: %w", err)
	}
	return nil
}
