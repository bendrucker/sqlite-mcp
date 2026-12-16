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
- A view can take the name of a table or view in the database itself. SQLite matches names case-insensitively and the temp schema wins name resolution, so a view named `tmtask` silently shadows Things' `TMTask`, and unqualified queries read the view instead.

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
path = "~/Library/Containers/com.maddyhome.iphone.MyStuff2Pro/Data/Library/Application Support/db/*/mystuff.db"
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
  notes.md           # served by describe, after the user's own notes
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

- Views are SQL files, one view per file, named for the view. The numeric prefix sets creation order, which removes the name-order dependency problem for packs.
- The manifest's `match` query and `requires` table run against the snapshot. If either fails, no pack view is created and `describe` reports why, so callers see "pack mystuff did not match: column item.last_updated missing" rather than a scatter of broken views.
- The `match` range is the set of versions the pack has been checked against. A newer `read_version` drops the pack, and `describe` says so, until someone checks the fixture against the new schema and widens the range. `requires` catches a removed column but not a column whose meaning changed, and a pack that misreads a changed schema is worse than no pack.
- Pack views are created all or nothing. `Apply` opens a savepoint, creates (and materializes) every pack view in order, and checks each one; if any statement fails, it rolls back to the savepoint, so none of the pack's views or tables exist, and reports the pack as failed with the view and error that stopped it. SQLite DDL is transactional, including on the temp schema, so this covers SQL errors, ordering mistakes and materialization failures that `requires` can't catch. User views then succeed or fail one by one.
- `requires` lists every table and column any pack view reads, including ones only some views use. CI checks this without parsing SQL: it prepares each view against the fixture with an authorizer that records the table and column of every `SQLITE_READ` on the `main` schema, and fails if a pair is missing from `requires`. SQLite reports a read through a view as a read of the underlying table, so pack views built on other pack views resolve to base columns too.
- `testdata/schema.sql` is the app's schema, taken from a real database (`sqlite3 db .schema`), plus the metadata rows `match` reads (for MyStuff, one `db_info` row) and nothing else. CI loads it, checks that `match` and `requires` pass, applies the pack, and fails if any view doesn't create. A separate `testdata/seed.sql` of synthetic rows can check decoding; neither file contains anyone's data.
- Packs are embedded in the binary with `embed.FS`, which keeps the shipped views reviewed and versioned with the code that runs them. Embedding is also the trust boundary for setup (below); loading packs from a directory would change it.

User views are created after the pack, in passes: each pass tries every user view not yet created, and passes repeat until one creates nothing new. A view that still fails is dropped and reported with its last error. A user view can then select from another whatever their names, so `low_stock` below works without sorting after `bike_parts`.

### Contract

The point of a pack is that callers can depend on its columns. Every pack view follows these rules, and the pack's notes document each view's columns.

- **Names**: snake_case, plural nouns for views (`items`, `item_fields`). A view never takes the name of any table or view in the database's own schema, compared case-insensitively as SQLite resolves names; `Apply` rejects it.
- **IDs**: text. Blob IDs become lowercase hex. An ID is stable across snapshots and refers to the same thing in the app.
- **Times**: instants are UTC text in SQLite's native format, `YYYY-MM-DD HH:MM:SS` (`2025-09-04 16:32:16`, from `datetime(x, 'unixepoch')`), in `*_at` columns; dates are `YYYY-MM-DD` in `*_on` columns. Whatever the source epoch, it is converted in the view. This is the format `datetime('now')` returns, so `updated_at > datetime('now', '-7 days')` compares correctly as text. ISO 8601 with `T` and `Z` would not: `T` sorts after the space, so every such time reads as later than any native time on the same day. The zone is UTC by contract and carries no suffix.
- **Money**: in a wide view, two columns, `*_amount` (real) and `*_currency` (ISO 4217 text). In a long-form view like `item_fields`, a money row carries the amount in `number` and the code in `currency`, with `type = 'money'`.
- **Enums**: text labels (`open`, `completed`), never the app's integer codes. The integer can be kept as `*_code` when it helps joins back to base tables.
- **Hierarchies**: a `*_path` text column joined with ` / `, plus the parent ID.
- **Compatibility**: adding a column is compatible. Renaming, removing or changing a column's meaning needs a new view name; the old one stays until callers have moved, with a `-- deprecated: use items_v2` header line that `describe` shows beside it.

### Materialization

A snapshot is immutable until the next refresh, so a pack view can be materialized once per snapshot instead of re-evaluated on every query. MyStuff's location paths and title resolution are recursive and correlated; computing them once is cheap compared with doing it per query.

A view file can declare it:

```sql
-- materialize
SELECT ...
```

`Apply` then runs `CREATE TEMP TABLE name AS SELECT ... LIMIT max_rows + 1` instead of `CREATE TEMP VIEW`. `describe` lists it as a view with `materialized: true` so callers don't treat it as a base table. User views stay as views.

Materialization copies rows into memory, and the app's data can grow after the pack was measured, so it is bounded rather than trusted:

- Each materialized view has a row cap, `max_rows` in its header (`-- materialize max_rows=50000`), with a default in the manifest. If the table ends up with more than `max_rows` rows, the pack fails and rolls back, and `describe` reports "locations exceeded 50000 rows". The previous snapshot keeps serving.
- Total size is bounded by a process-wide hard heap limit (`sqlite3_hard_heap_limit64`, `heap_limit` in config). A materialization that hits it fails with `SQLITE_NOMEM`, which rolls the pack back the same way.
- The refresh deadline below bounds time.

Materialization stays opt-in per view, and each pack's CI fixture records the row counts it was measured at.

### Setup and the trust boundary

Pack setup executes SQL: `match` runs a query and materialization reads every row it selects. Today `Apply` creates views before it sets the length limits, `trusted_schema=OFF` and the authorizer. That is harmless while setup only runs `CREATE VIEW` and a `LIMIT 0` check, which evaluate nothing, but not once it materializes. `Apply` changes to this order:

1. Limits (no attached databases, bounded string, blob and SQL length) and `trusted_schema=OFF`. Temp views and tables still call core functions with it off.
2. A setup authorizer: the query authorizer's allowlist (`SELECT`, `READ`, recursive CTEs, allowed functions), plus `SAVEPOINT`, `CREATE TEMP VIEW`, `CREATE TEMP TABLE`, `DROP TEMP VIEW`, `DROP TEMP TABLE`, and `INSERT`, `UPDATE`, `DELETE` and `READ` where the database is `temp`. That is what creating, materializing and rolling back temp objects takes. It also allows exactly one pragma, `query_only` with the argument `ON` (the authorizer sees the pragma name and argument), for step 4; every other pragma and every other form of that one is denied. Nothing in `main` can be written and nothing can be attached.
3. Pack `match`, `requires` and views inside the savepoint, then user views.
4. `PRAGMA query_only=ON`, allowed by the setup authorizer's one pragma exception, then the query authorizer replaces the setup one.

User views go through the setup authorizer too. One that calls a function outside the allowlist now fails at creation instead of on first query.

Pack SQL is code in this repository, reviewed and embedded in the binary. The setup authorizer limits what a mistake in it can do; it doesn't make an untrusted pack safe to run, since a pack chooses what to materialize and how much. User views are config, written by the person running the server, and gain nothing: they stay views. Loading packs from a directory would make pack SQL as trusted as whoever can write that directory, so that change needs this boundary revisited.

### Refresh deadline

`Use` refreshes under the caller's context, so `query` and `describe` give `snapshot.Take` and `Apply` whatever is left of the query timeout (5s by default), and `list_databases` gives them no deadline at all. Materialization makes setup slower, and a deadline that fires mid-pack cancels the savepoint rollback along with everything else.

- A refresh gets its own deadline, `refresh_timeout` in config (default 30s), on a context detached from the caller's cancellation (`context.WithoutCancel`). The query timeout starts once the snapshot is ready. The call that triggers a refresh waits for it.
- On timeout or any other refresh error, the new snapshot connection is closed whole, so there is nothing to roll back, and the previous snapshot keeps serving. `Status.Error` reports the failure ("refresh timed out after 30s"), as it does for a failed refresh today. With no previous snapshot, the call fails with that error.
- Recursive pack views cap their depth, so a cycle in the app's data ends in a bounded result instead of running until the deadline.

## MyStuff pack sketch

What the live database shows, as of read_version 60:

- `item` holds one row per item, keyed by a 16-byte UUID blob. `create_date` and `update_date` are Unix seconds. `last_updated` is seconds since 2001-01-01 (Apple's reference date) and records the same instant as `update_date`: `last_updated + 978307200 = update_date` on all 122 rows (for example 725149991 + 978307200 = 1703457191).
- `item_value` holds one row per field value: `attribute_id`, a `value_type`, and the value in `text_value`, `number_value` or `blob_value`. A field can repeat (`value_order`).
- `attribute.parent_id` is the item's `category_id`. Attributes are defined per category and mostly by the user: Bike Parts has Name, Brand, Quantity, Minimum Quantity, Price, Part Number and more; empty default categories use "title" rather than "name".
- `attribute.data_type` decides how to read a value: text, decimal, integer, currency (amount in `number_value`, currency code in `text_value`), barcode, or a 16-byte ID pointing into `lookup` / `lookup_value`.
- `category.item_title` is a template such as `&<attribute UUID>^0^0` naming the attribute that titles an item, or `__FIRST__^0^0` for the first attribute.
- `location` is a tree through `parent_id` (House / Office / Tool Box / Drawer 1).

Views:

- `locations`: `location_id`, `parent_id`, `name`, `path`. Recursive CTE over `location`, capped at 32 levels so a `parent_id` cycle can't recurse forever. Materialized.
- `items`: one row per item. `item_id`, `category`, `title`, `location_id`, `location_path`, `created_at`, `updated_at`. Title comes from the attribute the category's `item_title` names, falling back to the first attribute by `display_order`; if that attribute repeats on an item, the value with the lowest `value_order` is the title. Materialized.
- `item_fields`: one row per value, in long form. `item_id`, `category`, `field`, `position`, `type` (`text`, `number`, `integer`, `money`, `barcode`, `choice`), `text`, `number`, `currency`. Choice values are resolved through `lookup_value`.

This query is the start of `items`. Its joins and title resolution were checked against the live database:

```sql
WITH RECURSIVE loc(location_id, path, depth) AS (
  SELECT location_id, name, 1 FROM location WHERE parent_id IS NULL OR length(parent_id) = 0
  UNION ALL
  SELECT l.location_id, loc.path || ' / ' || l.name, loc.depth + 1
  FROM location l JOIN loc ON l.parent_id = loc.location_id
  WHERE loc.depth < 32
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
       datetime(i.create_date, 'unixepoch') AS created_at,
       datetime(i.last_updated + 978307200, 'unixepoch') AS updated_at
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

1. `config`: `app`, `refresh_timeout` and `heap_limit` fields; reject user view names that match a view in the selected pack. Config loading doesn't open databases, so it can't check names in the database's own schema.
2. `apps/` package: embedded packs, manifest parsing, `match` and `requires` checks, `-- materialize` and `-- deprecated` headers.
3. `sandbox.Apply`, in the order under "Setup and the trust boundary": limits and `trusted_schema=OFF` first, then the setup authorizer; reject any view (pack or user) whose name matches a table or view in the snapshot's `main` schema case-insensitively (`sqlite_schema` where type is `table` or `view` and `name = ? COLLATE NOCASE`), and report it in the view or pack status; create pack views in manifest order inside a savepoint, rolled back as a whole on any failure; then user views in passes until a pass creates nothing new; then `query_only=ON` and the query authorizer; report pack status.
4. `catalog`: refresh on its own deadline, detached from the caller's context; start the query timeout after the refresh; keep serving the previous snapshot when a refresh fails or times out.
5. `describe` and `list_databases`: show the pack, its status, which views came from it, which are materialized and which are deprecated. `describe` serves the user's notes, then the pack's.
6. CI: apply every pack to its schema fixture; record the columns each view reads through the authorizer and check them against `requires`.
7. MyStuff pack, then Things pack.

## Open questions

- Should the pack be detected from the database (`match` against every pack) when `app` isn't set? Detection is convenient; explicit selection keeps a misdetected pack from appearing.
- Should a pack that fails `match` still create the views that do work? Partial packs break the contract's promise that a view either exists with its documented columns or not at all, so this design says no.
- Prefix pack views (`ms_items`) or not? Unprefixed names read better and the base-table check prevents collisions within one database, which is the only namespace a caller sees.
