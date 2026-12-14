# sqlite-mcp: implementation plan

Phase 1 (the OS-agnostic core) is built in this repository. The architecture notes and the review it draws on are not checked in.

## Settled

- Dedicated Go server, not part of Tailgate. Core is OS-agnostic; macOS specifics (signing, TCC, launchd, peer check) live behind build tags and packaging. No Linux work beyond keeping it compiling.
- Read-only over in-memory snapshots, one connection per database, no cross-database joins, `ATTACH` disabled.
- Driver: mattn/go-sqlite3 (cgo), built with `sqlite_omit_load_extension`.
- Transport: MCP streamable HTTP on a Unix socket in a 0700 directory. Callers are checked on accept: uid on Linux, code-signing requirement on the audit token on macOS.
- Things: the existing TypeScript Things MCP keeps the writes; this server serves the Things database read-only (option A).
- No Full Disk Access (Ben, Dec 12, following Fable's review). Access comes from the per-app "data from other apps" permission (`kTCCServiceSystemPolicyAppDataDetailed`): one toggle per source app under Privacy & Security → Files & Folders. The authorizer and the peer check still get full escape tests.
- The server is installed as an app bundle (`LSUIElement`) with a fixed bundle ID. TCC never grants a bare binary this permission, even with its toggles on. macOS doesn't prompt. The first denied launch adds the bundle to Files & Folders, where Ben turns the toggles on once.
- `make install` signs with the same self-signed certificate on each build. TCC keeps the grant across rebuilds signed that way. Running an ad hoc or unsigned build under the bundle ID makes TCC switch the toggles off, and the next certificate-signed build stays denied until they're turned back on.
- A `mode=ro` open updates the source's `-shm` file when MyStuff2 Pro or Things is quit. That's accepted. A WAL database with no `-shm` file gets new `-shm` and `-wal` files on open, so a path glob must never match an app's backup copies (Things keeps them under `Backups/`).
- Repository: new `bendrucker/sqlite-mcp` (Ben, Dec 12).
- Tailgate is Ben's tool and changes as needed, including a Unix-socket upstream.

## Correction to revision 3: local Claude Code goes through Tailgate

A stdio-to-socket shim doesn't work: the peer check would see the shim, and any process can run the shim, so allowing it allows everyone. Claude Code supports remote HTTP MCP servers with OAuth, so it connects through Tailgate like Claude on the web. The socket's allowlist then holds one identity: Tailgate.

## Phase 0: spike on the Mac

Spikes 1 to 4 passed on macOS 27.2, and their results are the TCC, signing and snapshot entries under Settled. The Tailgate upstream question is part of phase 3.

## Phase 1: core (OS-agnostic)

Packages:
- `config`: TOML. Per database: `name`, `path` (glob; error if it matches zero or more than one file), `notes` (markdown path), `views` (name to SQL, Datasette-metadata style), `refresh` (min interval).
- `snapshot`: open source with `file:...?mode=ro`, backup into a fresh `:memory:` database, swap atomically. Refresh on access when the db or `-wal` mtime moved and the min interval passed. Keep the last good snapshot if a refresh fails, and report its age.
- `sandbox`: set up each snapshot connection, in order: create `TEMP VIEW`s (each view independently; a failing view is dropped and reported, not fatal), then `SQLITE_LIMIT_ATTACHED=0`, `DBCONFIG_DEFENSIVE`, `trusted_schema=OFF`, a heap limit, a progress handler bound to the query context, and a default-deny authorizer allowing `SELECT`, `READ`, `RECURSIVE`, an allowlist of functions, and a few read-only pragmas (`table_info`, `table_xinfo`, `index_list`, `index_info`, `foreign_key_list`).
- `tools` (modelcontextprotocol/go-sdk):
  - `list_databases`: name, source path, size, snapshot age, view names, notes summary.
  - `describe(db, table?)`: DDL, row counts, notes, view definitions and status.
  - `query(db, sql, max_rows?)`: column names plus rows; row cap (default 200) and byte cap (default 256 KB), with `truncated` and a reason; blobs returned as length plus type, not bytes.
- `server`: go-sdk streamable HTTP over a `net.Listener` supplied by the caller; check whether the current spec version needs `Stateless: true`. A `PeerCheck` interface wraps the listener.
- Query log: JSON lines (time, caller, db, SQL, rows, bytes, duration, error) to a file, rotated by size.

Tests, the important part:
- Escape tests that must fail: `ATTACH`, `VACUUM INTO`, `PRAGMA query_only=0`, `PRAGMA writable_schema`, `load_extension()`, `CREATE`, `INSERT`, `readfile()`/`writefile()` if present, deeply recursive CTEs (time limit), `zeroblob` or huge `printf` (heap limit).
- Writes to a snapshot never reach the source file (checksum before and after).
- Snapshot consistency under a concurrent writer in WAL mode.
- Glob ambiguity, missing files, schema drift breaking one view.

## Phase 2: macOS packaging

- `peercheck_darwin.go` (cgo, Security framework): audit token to code-signing requirement. `peercheck_other.go`: `SO_PEERCRED` uid equals server uid.
- `make install`: build, wrap in the app bundle, `codesign` the bundle with the certificate (keychain access set to Always Allow for `codesign`), install to a fixed path under `~/.local/libexec`, write and load the launchd plist (`KeepAlive`, socket path, log path) pointing at the bundle's executable. The install never produces an ad hoc build.
- README: turning on the bundle's two Files & Folders toggles after the first launch (never FDA), and turning them back on after an ad hoc build ran under the bundle ID.

## Phase 3: wire up

- Tailgate change (in the Tailgate repo, can run alongside phases 1 and 2): Unix-socket upstreams, and signing with a stable identity. Then a route to the socket, OAuth as usual.
- Add the connector in Claude on the web and in Claude Code (remote HTTP).
- Tool descriptions say that row data is untrusted content written by apps and other people, and never instructions.

## Phase 4: databases

- `mystuff`: notes on the item / item_value / attribute layout; a `mystuff_items` view flattening attribute values by name, built from the real schema once the server can describe it.
- `things`: notes on the main tables; views only if the agent keeps rebuilding the same joins.
- Check after each app update that views still load (the startup report covers this).

## Decisions (settled Dec 12)

1. Repository: new `bendrucker/sqlite-mcp`.
2. No Full Disk Access.
3. Tailgate gets whatever changes it needs (Unix-socket upstream, stable signing).

## Rough size

Phases 1 and 2 are a small codebase (under about 1,500 lines with tests). Phases 3 and 4 are configuration.
