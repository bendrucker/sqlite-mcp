// Package testdb builds fixture databases for tests.
package testdb

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// Schema is the fixture schema: a small inventory in the shape of an
// entity-attribute-value app database.
const Schema = `
PRAGMA journal_mode=WAL;
CREATE TABLE item (id INTEGER PRIMARY KEY, name TEXT NOT NULL, created TEXT, photo BLOB);
CREATE TABLE attribute (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE item_value (item_id INTEGER REFERENCES item(id), attribute_id INTEGER REFERENCES attribute(id), value TEXT);
CREATE INDEX item_value_item ON item_value(item_id);
INSERT INTO item VALUES (1, 'Tubeless tire 700x28', '2024-03-01', x'89504e470d0a1a0a'), (2, 'Quick link 12s', '2024-03-02', NULL);
INSERT INTO attribute VALUES (1, 'Count'), (2, 'Bin');
INSERT INTO item_value VALUES (1, 1, '3'), (1, 2, 'A1'), (2, 1, '10'), (2, 2, 'B4');
`

// Create writes a fixture database and returns its path.
func Create(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	if err := Write(path); err != nil {
		t.Fatal(err)
	}
	return path
}

// Write writes a fixture database at path.
func Write(path string) error {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(Schema)
	return err
}
