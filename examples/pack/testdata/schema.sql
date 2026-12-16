-- The app's schema, as `sqlite3 app.db .schema` prints it.
CREATE TABLE item (id INTEGER PRIMARY KEY, name TEXT NOT NULL, created TEXT, photo BLOB);
CREATE TABLE attribute (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE item_value (item_id INTEGER REFERENCES item(id), attribute_id INTEGER REFERENCES attribute(id), value TEXT);
CREATE INDEX item_value_item ON item_value(item_id);
