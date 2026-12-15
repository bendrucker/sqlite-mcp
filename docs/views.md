# Application views

Status: design. Nothing here is built yet beyond the per-database `views` table that already exists in config.

## Problem

App databases are storage formats, not data models. MyStuff keeps every item field as a row in an entity-attribute-value table, with 16-byte blob IDs and two different timestamp epochs on the same row. Things packs dates into bit fields and encodes state as small integers. An agent can work all of that out from the schema and a few probing queries, but each agent pays that cost on every task and gets it subtly wrong some of the time.

The server is general purpose. It will sit under workflows and applications that weren't written with a particular app in mind, so the abstraction has to be something any caller can rely on without reading this repository.

## What exists today

Each `[[databases]]` entry can define views:

```toml
[databases.views]
bike_parts = "SELECT ..."
```

On every snapshot, `sandbox.Apply` creates each one as `CREATE TEMP VIEW` before the connection is locked down, checks it with `SELECT * FROM view LIMIT 0`, and drops and reports any view that fails. `list_databases` names the views and `describe` shows their SQL and creation status. Views run with the same authorizer as ad hoc queries, so they can't do anything a caller couldn't.

Two gaps matter for this design:

- Views are created in name order. A view that selects from another view works only if its dependency sorts first.
- A view can take the name of a table or view in the database itself. The temp schema wins name resolution, so it would silently shadow the original, and unqualified queries would read the new view instead.

## Design

Two layers of views, both built on the existing mechanism.

| Layer | Lives in | Owned by | Covers |
| --- | --- | --- | --- |
| App pack | This repository, `apps/<app>/` | Whoever maintains the pack | The app's fixed data model |
| User views | Config, `[databases.views]` | The person running the server | Their own data: categories, attributes, lists |

A database selects a pack in config:

```toml
[[databases]]
name = "mystuff"
app = "mystuff"
path = "~/Library/Containers/com.maddyhome.iphone.MyStuff2Pro/Data/Documents/mystuff.db"
```

User views are applied after the pack and can select from pack views. A user view can't take a pack view's name: config loading fails with an error naming both. Replacing a pack view would mean dropping it, and any pack view built on it (or materialized from it) would then disagree with the documented contract, so the user picks another name instead.

### Pack layout

```
apps/mystuff/
  pack.toml          # manifest
  views/
    10_locations.sql
    20_items.sql
    30_item_fields.sql
  notes.md           # served by describe, ahead of the user's own notes
  testdata/schema.sql
```

`pack.toml`:

```toml
name = "mystuff"
description = "Items, their fields and locations from MyStuff2 Pro."

# Accept a database only when this query returns a row.
match = "SELECT 1 FROM db_info WHERE application = 'MyStuff' AND read_version BETWEEN 60 AND 69"

# Tables and columns the views read. Checked before any view is created.
[requires]
db_info = ["application", "read_version"]
item = ["item_id", "category_id", "location_id", "create_date", "last_updated"]
item_value = ["item_id", "attribute_id", "value_type", "text_value", "number_value", "blob_value", "value_order"]
attribute = ["attribute_id", "parent_id", "name", "data_type", "display_order"]
category = ["category_id", "name", "item_title"]
location = ["location_id", "parent_id", "name"]
lookup = ["lookup_id", "name"]
lookup_value = ["lookup_id", "text_value", "number_value"]
```

- Views are SQL files, one view per file, named for the view. The numeric prefix sets creation order, which removes the name-order dependency problem for packs. User views keep name order, with pack views already in place.
- The manifest's `match` query and `requires` table run against the snapshot. If either fails, no pack view is created and `describe` reports why, so callers see "pack mystuff did not match: column item.last_updated missing" rather than a scatter of broken views.
- Pack views are created all or nothing. `Apply` opens a savepoint, creates (and materializes) every pack view in order, and checks each one; if any statement fails, it rolls back to the savepoint, so none of the pack's views or tables exist, and reports the pack as failed with the view and error that stopped it. SQLite DDL is transactional, including on the temp schema, so this covers SQL errors, ordering mistakes and materialization failures that `requires` can't catch. User views are then applied one at a time as today, each failing on its own.
- `requires` lists every table and column any pack view reads, including ones only some views use. CI checks this: it parses each view's table references against the fixture and fails if one is missing from `requires`.
- `testdata/schema.sql` is the app's schema, taken from a real database (`sqlite3 db .schema`), plus the metadata rows `match` reads (for MyStuff, one `db_info` row) and nothing else. CI loads it, checks that `match` and `requires` pass, applies the pack, and fails if any view doesn't create. A separate `testdata/seed.sql` of synthetic rows can check decoding; neither file contains anyone's data.
- Packs are embedded in the binary with `embed.FS`. Loading packs from a directory in config is possible later, but embedding keeps the shipped views reviewed and versioned with the code that runs them.

### Contract

The point of a pack is that callers can depend on its columns. Every pack view follows these rules, and the pack's notes document each view's columns.

- **Names**: snake_case, plural nouns for views (`items`, `item_fields`). A view never takes the name of any table or view in the database's own schema; `Apply` rejects it.
- **IDs**: text. Blob IDs become lowercase hex. An ID is stable across snapshots and refers to the same thing in the app.
- **Times**: instants are ISO 8601 UTC text with a `Z` (`2025-09-04T16:32:16Z`, from `strftime('%Y-%m-%dT%H:%M:%SZ', ...)`) in `*_at` columns; dates are `YYYY-MM-DD` in `*_on` columns. Whatever the source epoch, it is converted in the view. SQLite's date functions read this format directly.
- **Money**: in a wide view, two columns, `*_amount` (real) and `*_currency` (ISO 4217 text). In a long-form view like `item_fields`, a money row carries the amount in `number` and the code in `currency`, with `type = 'money'`.
- **Enums**: text labels (`open`, `completed`), never the app's integer codes. The integer can be kept as `*_code` when it helps joins back to base tables.
- **Hierarchies**: a `*_path` text column joined with ` / `, plus the parent ID.
- **Compatibility**: adding a column is compatible. Renaming, removing or changing a column's meaning needs a new view name; the old one stays until callers have moved.

### Materialization

A snapshot is immutable until the next refresh, so a pack view can be materialized once per snapshot instead of re-evaluated on every query. MyStuff's location paths and title resolution are recursive and correlated; computing them once is cheap compared with doing it per query.

A view file can declare it:

```sql
-- materialize
SELECT ...
```

`Apply` then runs `CREATE TEMP TABLE name AS SELECT ...` instead of `CREATE TEMP VIEW`. `describe` lists it as a view with `materialized: true` so callers don't treat it as a base table. The cost is snapshot time and memory, so it's opt-in per view and measured before it's turned on. User views stay as views.

## MyStuff pack sketch

What the live database shows, as of read_version 60:

- `item` holds one row per item, keyed by a 16-byte UUID blob. `create_date` and `update_date` are Unix seconds. `last_updated` is seconds since 2001-01-01 (Apple's reference date, offset 978307200), and equals `update_date`.
- `item_value` holds one row per field value: `attribute_id`, a `value_type`, and the value in `text_value`, `number_value` or `blob_value`. A field can repeat (`value_order`).
- `attribute.parent_id` is the item's `category_id`. Attributes are defined per category and mostly by the user: Bike Parts has Name, Brand, Quantity, Minimum Quantity, Price, Part Number and more; empty default categories use "title" rather than "name".
- `attribute.data_type` decides how to read a value: text, decimal, integer, currency (amount in `number_value`, currency code in `text_value`), barcode, or a 16-byte ID pointing into `lookup` / `lookup_value`.
- `category.item_title` is a template such as `&<attribute UUID>^0^0` naming the attribute that titles an item, or `__FIRST__^0^0` for the first attribute.
- `location` is a tree through `parent_id` (House / Office / Tool Box / Drawer 1).

Views:

- `locations`: `location_id`, `parent_id`, `name`, `path`. Recursive CTE over `location`. Materialized.
- `items`: one row per item. `item_id`, `category`, `title`, `location_id`, `location_path`, `created_at`, `updated_at`. Title comes from the attribute the category's `item_title` names, falling back to the first attribute by `display_order`; if that attribute repeats on an item, the value with the lowest `value_order` is the title. Materialized.
- `item_fields`: one row per value, in long form. `item_id`, `category`, `field`, `position`, `type` (`text`, `number`, `integer`, `money`, `barcode`, `choice`), `text`, `number`, `currency`. Choice values are resolved through `lookup_value`.

This query, run against the live database, is the start of `items`:

```sql
WITH RECURSIVE loc(location_id, path) AS (
  SELECT location_id, name FROM location WHERE parent_id IS NULL OR length(parent_id) = 0
  UNION ALL
  SELECT l.location_id, loc.path || ' / ' || l.name
  FROM location l JOIN loc ON l.parent_id = loc.location_id
),
uuid(attribute_id, s) AS (
  SELECT attribute_id, substr(hex(attribute_id), 1, 8) || '-' || substr(hex(attribute_id), 9, 4) || '-' ||
    substr(hex(attribute_id), 13, 4) || '-' || substr(hex(attribute_id), 17, 4) || '-' || substr(hex(attribute_id), 21)
  FROM attribute
),
title_attr(category_id, attribute_id) AS (
  SELECT c.category_id, coalesce(
    (SELECT u.attribute_id FROM uuid u WHERE c.item_title LIKE '&' || u.s || '^%'),
    (SELECT a.attribute_id FROM attribute a WHERE a.parent_id = c.category_id ORDER BY a.display_order LIMIT 1))
  FROM category c
)
SELECT lower(hex(i.item_id)) AS item_id, c.name AS category,
       (SELECT v.text_value FROM item_value v
        WHERE v.item_id = i.item_id AND v.attribute_id = t.attribute_id
        ORDER BY v.value_order LIMIT 1) AS title,
       lower(hex(i.location_id)) AS location_id, loc.path AS location_path,
       strftime('%Y-%m-%dT%H:%M:%SZ', i.create_date, 'unixepoch') AS created_at,
       strftime('%Y-%m-%dT%H:%M:%SZ', i.last_updated + 978307200, 'unixepoch') AS updated_at
FROM item i
JOIN category c USING (category_id)
LEFT JOIN title_attr t ON t.category_id = i.category_id
LEFT JOIN loc ON loc.location_id = i.location_id
```

The pack stops at the long form. A wide view per category (`bike_parts` with `brand`, `quantity`, `price_amount` columns) depends on attributes the user defined, so it belongs in config:

```toml
[databases.views]
bike_parts = """
SELECT item_id, title,
  max(CASE field WHEN 'Brand' THEN text END) AS brand,
  max(CASE field WHEN 'Quantity' THEN number END) AS quantity,
  max(CASE field WHEN 'Minimum Quantity' THEN number END) AS minimum_quantity
FROM items JOIN item_fields USING (item_id)
WHERE category = 'Bike Parts'
GROUP BY item_id
"""
low_stock = "SELECT * FROM bike_parts WHERE quantity <= minimum_quantity"
```

## Things pack sketch

- `TMTask` holds to-dos, projects and headings in one table, distinguished by `type`. `status` and `start` are integer codes; the counts in the live database fit 0 to-do / 1 project / 2 heading, 0 open / 2 canceled / 3 completed, and 0 inbox / 1 anytime / 2 someday. These need checking against the app before they go into a pack.
- `startDate` and `deadline` pack a date as `year << 16 | month << 12 | day << 7` (132827008 is 2026-12-15). `creationDate` and `stopDate` are Unix seconds.
- Views: `todos`, `projects`, `areas`, `tags`, `todo_tags`, `checklist_items`, each with text labels for `status` and `list`, `*_on` dates and `*_at` instants. Repeating to-dos stay separate rows, one per instance, as Things stores them; a `repeating` column marks them.

## Not doing now

- **Generated wide views.** The server could read MyStuff's `attribute` table and generate one wide view per category. It removes the config step for each category, but puts app-specific logic in Go, and column names would come from user-typed attribute names that can change. Revisit if config views prove tedious.
- **Named queries as tools.** A pack or config could expose parameterized queries (`items_in_location(path)`) as MCP tools. Better discovery for weaker agents, at the cost of a larger tool surface on a general-purpose server. Views plus notes come first; this can build on them.
- **Cross-database views.** Out of scope while each database is its own connection with `ATTACH` disabled.

## Changes needed

1. `config`: `app` field; reject user view names that match a view in the selected pack. Config loading doesn't open databases, so it can't check names in the database's own schema.
2. `apps/` package: embedded packs, manifest parsing, `match` and `requires` checks.
3. `sandbox.Apply`: reject any view (pack or user) whose name matches a table or view in the snapshot's `main` schema (`sqlite_schema` where type is `table` or `view`), and report it in the view or pack status; create pack views in manifest order inside a savepoint, rolled back as a whole on any failure; then user views; support `-- materialize`; report pack status.
4. `describe` and `list_databases`: show the pack, its status, which views came from it, and which are materialized.
5. CI: apply every pack to its schema fixture.
6. MyStuff pack, then Things pack.

## Open questions

- Should the pack be detected from the database (`match` against every pack) when `app` isn't set? Detection is convenient; explicit selection keeps a misdetected pack from appearing.
- Should a pack that fails `match` still create the views that do work? Partial packs break the contract's promise that a view either exists with its documented columns or not at all, so this design says no.
- Prefix pack views (`ms_items`) or not? Unprefixed names read better and the base-table check prevents collisions within one database, which is the only namespace a caller sees.
