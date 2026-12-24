# Application views

Status: built. View packs load from a directory named in config, and `sqlite-mcp check-pack` tests one. No app's pack lives in this repository; [examples/pack](../examples/pack) is a small one for the test fixture.

## Problem

App databases are storage formats, not data models. An entity-attribute-value app keeps every field as a row, with blob IDs and more than one timestamp epoch; a task app packs dates into bit fields and encodes state as small integers. An agent can work that out from the schema and a few probing queries, but each agent pays that cost on every task and gets it subtly wrong some of the time.

The server is general purpose. It sits under workflows and applications that weren't written with a particular app in mind, and it knows nothing about any app. Whoever knows an app's data model, whether the app's author, a tool built around it, or the person running the server, ships that knowledge as a pack: plain files the server loads and checks.

## Two layers

| Layer | Lives in | Owned by | Covers |
| --- | --- | --- | --- |
| Pack | A directory, named by `pack` in config | Whoever maintains it, next to what uses it | The app's fixed data model |
| Config views | `[databases.views]` | The person running the server | Their own data: categories, attributes, lists |

```toml
[[databases]]
name = "inventory"
path = "~/Library/Containers/com.example.inventory/Data/app.db"
pack = "inventory-pack"   # relative paths resolve against the config file

[databases.views]
low_stock = "SELECT * FROM items WHERE count < 5"
```

Config views are created after the pack and can select from pack views. A config view can't take a pack view's name: config loading fails naming both. Replacing a pack view would leave any pack view built on it disagreeing with the pack's documented columns, so the config view picks another name instead.

The server reads the pack when it loads config. A changed pack takes effect on restart.

## Pack layout

```
pack.toml           manifest
views/
  10_item_fields.sql
  20_items.sql
notes.md            optional; describe serves it as pack_notes
testdata/
  schema.sql        the app's schema, for check-pack
  seed.sql          optional synthetic rows
```

`pack.toml`:

```toml
name = "inventory"
description = "Items and their fields."

# Accept a database only when this query returns a row.
match = "SELECT 1 FROM app_info WHERE schema_version BETWEEN 60 AND 69"

# Default row cap for materialized views.
max_rows = 10000

# Every table and column the match query and the views read.
[requires]
app_info = ["schema_version"]
item = ["id", "name", "created"]
item_value = ["item_id", "attribute_id", "value"]
```

- One view per file. The file name is digits, an underscore and the view name (`20_items.sql`); files are created in name order, so a view can select from any view in an earlier file. A trailing semicolon is fine.
- Header comments at the top of a file set options: `-- materialize`, `-- materialize max_rows=5000`, and `-- deprecated: use items_v2`.
- `match` and `requires` run against each snapshot before any view is created. If either fails, no pack view is created, and `describe` says why: "did not match this database", or "requires item.sku: no such column".
- `match` should name the schema versions the pack has been checked against. A newer version drops the pack until someone checks it and widens the range. `requires` catches a removed column but not a column whose meaning changed, and a pack that misreads a changed schema is worse than no pack.
- A pack applies all or nothing. `Apply` opens a savepoint, runs `match` and `requires`, creates and materializes every view in order, and checks each one. If any step fails, it rolls back to the savepoint, so none of the pack's views or tables exist, and reports the pack as failed with the view and error that stopped it. SQLite DDL is transactional, including on the temp schema, so this covers SQL errors, ordering mistakes and row caps.

## Checking a pack

```sh
sqlite-mcp check-pack path/to/pack                 # against testdata/schema.sql and seed.sql
sqlite-mcp check-pack -db path/to/app.db path/to/pack
```

Signed builds don't have `check-pack`. Use one from `make build` or `go build -tags=sqlite_omit_load_extension ./cmd/sqlite-mcp`.

`check-pack` builds a database from the fixture (or snapshots `-db`, copying it like the server does), applies the pack exactly as the server would, and prints the pack's status as JSON. It then creates the views on a second snapshot with an authorizer that records every column of `main` that `match` and the views read. SQLite reports a read through a view as a read of the table beneath it, so views built on other views resolve to base columns. A read that `requires` doesn't list fails the check; a required column nothing reads is reported as `unread_requires` but passes. It exits non-zero if the pack fails, so a pack's own repository can run it in CI.

`testdata/schema.sql` is the app's schema, from a real database (`sqlite3 app.db .schema`), plus only the rows `match` reads. `seed.sql` holds synthetic rows that exercise decoding. Neither should hold anyone's data.

## Materialization

A snapshot is immutable until the next refresh, so a pack view can be materialized once per snapshot instead of evaluated on every query. Recursive or correlated views, like location paths or title resolution in an entity-attribute-value app, are cheap to compute once and expensive per query.

`-- materialize` makes `Apply` run `CREATE TEMP TABLE name AS SELECT * FROM (...) LIMIT max_rows + 1` instead of `CREATE TEMP VIEW`. `describe` lists it as a view with `materialized: true` and its row count, so callers don't treat it as a base table. Config views stay views.

Materialization copies rows into memory, and an app's data grows after a pack was written, so it is bounded:

- Each materialized view has a row cap, `max_rows` in its header or the manifest (default 100,000). A view with more rows fails the pack, which rolls back.
- `heap_limit` in config (default 1 GiB) sets SQLite's process-wide hard heap limit. Every snapshot counts toward it, including the one a refresh is replacing, and so does every materialized view. An allocation past it fails with `SQLITE_NOMEM`, which fails that refresh.
- The refresh deadline below bounds time.

## Setup and the trust boundary

A pack directory is trusted like the config file: whoever can write it decides what every snapshot runs and materializes. A signed build refuses a pack that anyone but root can change. Setup runs that SQL under tighter limits than a caller gets, so a mistake in a pack, or a pack that doesn't fit the database, can't do more than fail:

1. Limits (no attached databases, 16 MB strings and blobs, 100 KB statements) and `trusted_schema=OFF`.
2. A setup authorizer. It allows what the query authorizer allows (`SELECT`, reads, recursive CTEs, the function allowlist, schema pragmas), plus savepoints; creating or dropping the one temp view or table being set up, by name; `INSERT`, `UPDATE` and `DELETE` on the temp schema, which creating temp objects takes; and one pragma, `query_only=ON`. Nothing in `main` can be written, nothing can be attached, and a second statement stacked in a view file can't create anything else.
3. The pack, in its savepoint, then config views.
4. `PRAGMA query_only=ON`, then the query authorizer replaces the setup one.

Config views go through the setup authorizer too, so one that calls a function outside the allowlist fails when it's created, not when it's first read.

Neither a pack view nor a config view can take the name of a table or view in the database's own schema. SQLite matches names case-insensitively and the temp schema wins name resolution, so a view named `tmtask` would silently replace Things' `TMTask`. `Apply` checks each name against `sqlite_schema` with `COLLATE NOCASE` and reports a match as that view's (or pack's) error.

Config views are created in passes: each pass tries every view not yet created, until a pass creates nothing new. A view can select from another whatever their names. A view that still fails is dropped and reported with its last error.

## Refresh deadline

A refresh runs on its own deadline, `refresh_timeout` per database (default 30s), on a context detached from the caller's (`context.WithoutCancel`). A query's timeout starts once the snapshot is ready, so a slow refresh doesn't eat into it, and a caller that gives up doesn't cancel the refresh halfway. On timeout or any other refresh error, the new snapshot is closed whole, so there is nothing to roll back, and the previous one keeps serving with `error` saying why ("refresh timed out after 30s"). With no previous snapshot, the call fails with that error.

Recursive pack views should cap their depth, so a cycle in the app's data ends in a bounded result instead of running until the deadline.

## Tools

- `list_databases` shows each database's pack: its name, status or error, and its views.
- `describe` returns the config notes as `notes` and the pack's as `pack_notes`, the pack status, and each object with `source` (`pack`, `config`, or empty for the app's own), `materialized` and `deprecated`.

## Contract for pack authors

The point of a pack is that callers can depend on its columns. These rules keep packs for different apps consistent, and a pack's notes should document each view's columns.

- **Names**: snake_case, plural nouns for views (`items`, `item_fields`), never the name of a table or view in the app's schema.
- **IDs**: text. Blob IDs become lowercase hex. An ID is stable across snapshots and refers to the same thing in the app.
- **Times**: instants are UTC text in SQLite's native format, `YYYY-MM-DD HH:MM:SS` (from `datetime(x, 'unixepoch')`), in `*_at` columns; dates are `YYYY-MM-DD` in `*_on` columns. Convert whatever the source epoch is in the view. This is what `datetime('now')` returns, so `updated_at > datetime('now', '-7 days')` compares correctly as text. ISO 8601 with `T` and `Z` would not: `T` sorts after the space.
- **Money**: in a wide view, `*_amount` (real) and `*_currency` (ISO 4217). In a long-form view, `number` and `currency` with `type = 'money'`.
- **Enums**: text labels (`open`, `completed`), never the app's integer codes. Keep the integer as `*_code` if it helps joins back to base tables.
- **Hierarchies**: a `*_path` text column joined with ` / `, plus the parent ID.
- **Compatibility**: adding a column is compatible. Renaming, removing or changing a column's meaning needs a new view name; mark the old one `-- deprecated: use items_v2` until callers have moved.

A pack stops at what the app fixes. Wide views over attributes the user defined (one column per field of their "Bike Parts" category) depend on that user's data, so they belong in config views on top of the pack's long-form view.

## Not doing now

- **Several packs per database.** One `pack` per database. Layering packs raises ordering and naming questions with no use for them yet.
- **Packs from anywhere but a local directory** (a URL, an archive). A directory is what an app's own install or a dotfiles checkout provides; anything fetched would need its own trust story.
- **Detecting the pack** by running every known pack's `match`. The server knows no packs but the one config names.
- **Generated wide views.** Reading an app's attribute table to generate a view per category puts app logic in Go, with column names from user-typed text.
- **Named queries as tools.** A pack could expose parameterized queries as MCP tools. Views plus notes come first.
- **Cross-database views.** Out of scope while each database is its own connection with `ATTACH` disabled.
