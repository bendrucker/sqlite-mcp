# sqlite-mcp

A read-only MCP server for the SQLite databases that Mac apps keep, such as
MyStuff2 Pro. It runs on macOS only. It serves one generic SQL interface rather
than app-specific tools: an agent lists the databases, reads their schema and
notes, and runs SELECTs.

Not every app wants this. Things asks tools not to read its database, even
read-only, and ships its own MCP server, so this server leaves Things out.

It listens on a Unix socket and is meant to sit behind Tailgate, which adds
OAuth and exposes it to Claude on the web and in Claude Code.

## Status

Phases 1 to 3 of [docs/plan.md](docs/plan.md) are built: the read-only core,
the macOS peer check, and a signed app bundle that runs as a launchd agent.
The [spike](docs/spike.md) confirmed on macOS 27.2 that the bundle reaches
MyStuff2 and Things through the per-app Files & Folders grant, without Full
Disk Access.

## Tools

- `list_databases`: each database's path, snapshot age, refresh errors, view
  pack, config views and a one-line summary of its notes.
- `describe(db, table?)`: notes, tables, views and indexes with their SQL and
  row counts, and where each view came from; with `table`, its columns,
  indexes and foreign keys.
- `query(db, sql, max_rows?)`: rows from a SELECT. Results stop at `max_rows`
  or about `max_bytes`, whichever comes first, and say so. Blobs come back as
  their size and detected type.

Tool descriptions tell the agent that row data is untrusted: apps store text
that other people wrote.

A failed call is an error result whose `_meta` holds
`{"com.bendrucker.sqlite-mcp/error": {"code": ...}}`, so callers can branch
without parsing the message. Codes are only added, never repurposed:

| Code | Meaning |
|---|---|
| `unknown_database` | No database by that name |
| `unknown_table` | `describe` named no table or view |
| `denied` | The authorizer refused the statement |
| `sql_error` | SQLite rejected the statement for another reason |
| `timeout` | The call ran past `query_timeout` |
| `unavailable` | The database has never produced a snapshot |
| `invalid_argument` | An argument is missing or has the wrong type |
| `internal` | Anything else |

## How reads stay read-only

SQLite never opens an app's own files. Even a `mode=ro` open can write: it
rewrites the shared-memory index (`-shm`), and on a WAL database with no
index it creates `-shm` and `-wal` beside the database. So each snapshot
reads the database into memory, applies the committed pages of its `-wal`, and
opens that image as an in-memory database. It never writes a copy to disk,
where any process running as you could read it. A hot `-journal` is rolled
back in that image. A path that goes through a symlink is refused, because the
log sits beside the real file: configure the real path.

The copy is checked for consistency. With a WAL, the WAL header must be the
same before and after: frames appended while copying are harmless, because
recovery keeps only whole, checksummed transactions, but a checkpoint that
restarts the WAL is not. Without a WAL, the files' size, modification time and
first page must not change. A copy that fails the check is retried up to five
times.

Queries run against the in-memory database. A snapshot refreshes on access
when the source or its WAL has changed and the database's `refresh` interval
has passed. If a refresh fails, the last good snapshot keeps serving and its
status says why.

Each snapshot connection is then set up and locked down, in order:

1. Limits: no attached databases, 16 MB strings and blobs, 100 KB statements.
   `PRAGMA trusted_schema=OFF`.
2. A setup authorizer, which adds to the query authorizer only what creating
   temp views and tables takes. Nothing in `main` can be written.
3. The database's view pack, if config names one, all or nothing; then config
   views, each on its own. A view that fails is dropped and reported, and the
   rest of the database still works. See [docs/views.md](docs/views.md).
4. `PRAGMA query_only=ON`, then the query authorizer replaces the setup one. It
   denies by default and allows `SELECT`, column reads, recursive CTEs,
   SQLite's core, date, math and JSON functions, and the schema pragmas
   `table_info`, `table_xinfo`, `table_list`, `index_list`, `index_info`,
   `index_xinfo` and `foreign_key_list`. Everything else is denied, including
   `ATTACH`, `VACUUM INTO`, every write, transactions and settings.

The authorizer is the boundary; the other layers narrow what a gap in it would
allow. The authorizer has no hook for extension loading, so the build leaves
SQLite's extension loader out (`-tags sqlite_omit_load_extension`), and
`internal/sandbox` does not compile without that tag. Each query also runs
under a timeout, which stops runaway recursive CTEs.

`internal/sandbox/sandbox_test.go` lists the escapes that must fail.

## Who can connect

The socket lives in a directory the server creates with mode 0700 and refuses
to use if anyone else can read it. Each connection's peer is checked on accept,
before any request is read, and again for each request:

- It must run as the server's user.
- The code behind its audit token (`LOCAL_PEERTOKEN`) must satisfy a caller's
  `requirement`, normally a client's designated requirement
  (`codesign -d -r- /path/to/tailgate`).

A uid check alone is not enough: the server will hold a privacy grant that other
processes running as you do not, so letting any of them connect would hand that
grant to all of them. The server refuses to start with a caller that has no
`requirement`, unless an unsigned build is passed `-allow-same-user`.

Each `[[callers]]` entry names a client, its `requirement` and the
`databases` it can use (`["*"]` for all). A peer is matched to the first
caller it satisfies, so a caller without a requirement must come last. A
database outside the caller's list is answered as `unknown_database` and left
out of `list_databases`. The query log records the caller. With no callers, the
server reads `peer_requirement` (deprecated) as a caller named `default` with
every database, or makes that caller with no requirement.

A rejected peer gets `HTTP/1.1 403` once it starts sending, then the
connection closes. Its request is discarded unparsed. A peer that no longer
passes when it sends a request gets a 403, and the connection closes.

Local Claude Code connects through Tailgate like Claude on the web, so
Tailgate is the first caller. Another MCP server becomes a caller once it ships
as a signed executable, since an interpreter's identity covers every script it
runs.

## Configuration

See [examples/config.toml](examples/config.toml). Each database has a `name`, a
`path` (a glob that must match exactly one file), optional `notes` (markdown,
relative to the config file), `pack` (a view pack directory), `views` (name to
SELECT), `refresh` and `refresh_timeout`. `heap_limit` caps the memory SQLite
uses across all snapshots. A refresh also holds the database and its log in the
server's own memory, outside that cap, until SQLite has loaded them. Sorts and
temporary tables stay in memory too, so a sort that doesn't fit fails instead of
using a temporary file. A database over 2 GiB can't be loaded.

The config decides who can connect and what they can read, so a signed build
reads only `/Library/Application Support/sqlite-mcp/config.toml`. It refuses to
start unless root owns that file, the notes and packs it names, and every folder
above them, and nobody else can write to them. Changing any of them takes
`sudo`.

An unsigned build (`make build`) has no grant to protect and takes the config as
a flag:

```sh
bin/sqlite-mcp -config ~/.config/sqlite-mcp/config.toml check   # snapshot everything, print status
bin/sqlite-mcp -config ~/.config/sqlite-mcp/config.toml serve
bin/sqlite-mcp check-pack path/to/pack                           # test a view pack against its fixture
```

## View packs

A view pack is a directory of SQL views that describes an app's data model on
top of its raw schema: decoded IDs, times and codes, one view per concept. It
lives with whatever uses it, not in this repository, and a database names it
with `pack`. [docs/views.md](docs/views.md) covers the layout, checks and the
column conventions packs follow; [examples/pack](examples/pack) is a small one.

Each tool call is logged as one JSON line to `query_log`, rotated at 10 MB.

## Install

macOS gates other apps' containers behind a per-app grant, "data from other
apps" under System Settings > Privacy & Security > Files & Folders. A bare
binary never gets that grant, so sqlite-mcp ships as an app bundle,
`SQLite MCP.app` (`com.bendrucker.sqlite-mcp`, no Dock icon), run by launchd.

Write the config first:

```sh
dir="/Library/Application Support/sqlite-mcp"
sudo mkdir -p "$dir"
sudo install -m 644 examples/config.toml "$dir/config.toml"   # then sudoedit
sudo cp -R examples/notes "$dir/notes"
```

Then add a [release](https://github.com/bendrucker/sqlite-mcp/releases), which is
signed with a Developer ID, to your mise config:

```toml
[tools."github:bendrucker/sqlite-mcp"]
version = "0.1.0"
asset_pattern = "sqlite-mcp-darwin-arm64.tar.gz"
bin_path = "SQLite MCP.app/Contents/MacOS"
```

Install it and load the agent:

```sh
mise install
sqlite-mcp install-agent
```

`install-agent` points the agent at the binary it runs from. It does nothing
when that agent is already loaded, so run it after every upgrade.

The agent is socket-activated: launchd creates the socket at login and starts
the server on the first connection, so a client that connects while it starts
or restarts waits instead of failing. `install-agent` writes the agent from the
config, so the two can't disagree about the socket's path.
Started any other way, the server opens the socket itself.

The first run is denied and macOS posts a "Data Access Blocked"
notification, which adds sqlite-mcp to Files & Folders. Turn on its toggles
there, then restart it:

```sh
launchctl kickstart -k gui/$(id -u)/com.bendrucker.sqlite-mcp
```

Logs go to `~/Library/Logs/sqlite-mcp.log`. Run from a terminal, the
binary reads with the terminal's grant, not its own, so check access through
the agent (the `list_databases` tool) rather than `sqlite-mcp check`.

The grant is tied to the bundle's signature, not its path. It carries over from
one release to the next, and is turned off when a build with another signature
runs under the same bundle ID. [docs/releasing.md](docs/releasing.md) covers the
signing identity and how a release is made.

### From source

`make install` builds and signs the bundle with
[GoReleaser](https://goreleaser.com/install/), copies it to `~/.local/libexec`
and points the agent at it. It reads the same config as a release.
`SIGN_IDENTITY` names the certificate. It defaults to a self-signed one called
`sqlite-mcp dev`, which you create in Keychain Access with Certificate
Assistant, type Code Signing.

On a Mac that runs a release, sign with the same Developer ID, or the build
turns the grant off. `make install` refuses a build that doesn't match the one
running:

```sh
SIGN_IDENTITY="Developer ID Application: Your Name (TEAMID)" make install
```

`make uninstall` stops the agent and removes this copy. The Files & Folders
entry stays until you remove it.

## Development

```sh
make check   # vet, gofmt, go test -race
make build   # bin/sqlite-mcp
```

Code that parses, matches, or limits outside input needs a property as well as
examples. SQL, config, packs, names, and result sizes have theirs in each
package's `property_test.go`. They use [Hegel](https://pkg.go.dev/hegel.dev/go/hegel),
a test-only dependency with its engine embedded in the Go module, and run with
`go test`. Hegel tries new cases on every local run and saves failures in
`.hegel`. With `CI=true` it uses a fixed seed, so CI repeats the same cases.
The tests don't run on Intel Macs, which Hegel doesn't support.

The Makefile sets `GOFLAGS=-tags=sqlite_omit_load_extension`. Running `go`
directly, or in an editor, needs the same tag:

```sh
export GOFLAGS=-tags=sqlite_omit_load_extension
```

The tests also run on Linux, where CI answers fastest. Don't run the server
there: a Linux build checks only a peer's uid.
