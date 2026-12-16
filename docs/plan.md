# sqlite-mcp: implementation plan

Phase 1 (the OS-agnostic core) is built in this repository. The architecture notes and the review it draws on are not checked in.

## Settled

- Dedicated Go server, not part of Tailgate. Core is OS-agnostic; macOS specifics (signing, TCC, launchd, peer check) live behind build tags and packaging. No Linux work beyond keeping it compiling.
- Read-only over in-memory snapshots, one connection per database, no cross-database joins, `ATTACH` disabled.
- Driver: mattn/go-sqlite3 (cgo), built with `sqlite_omit_load_extension`.
- Transport: MCP streamable HTTP on a Unix socket in a 0700 directory. Callers are checked on accept: uid on Linux, code-signing requirement on the audit token on macOS.
- Things: the existing TypeScript Things MCP keeps the writes; this server serves the Things database read-only (option A).
- No Full Disk Access (Ben, Dec 12, following Fable's review). Access comes from the narrowest grant that reaches the two app folders: the per-app "access data from other apps" permission, or a 27.3 folder-scoped grant. If neither reaches them, stop and rethink rather than fall back to FDA. The authorizer and the peer check still get full escape tests.
- Repository: new `bendrucker/sqlite-mcp` (Ben, Dec 12).
- Tailgate is Ben's tool and changes as needed, including a Unix-socket upstream.

## Correction to revision 3: local Claude Code goes through Tailgate

A stdio-to-socket shim doesn't work: the peer check would see the shim, and any process can run the shim, so allowing it allows everyone. Claude Code supports remote HTTP MCP servers with OAuth, so it connects through Tailgate like Claude on the web. The socket's allowlist then holds one identity: Tailgate.

## Phase 0: spike on the Mac (go/no-go)

Throwaway code in a scratch directory. Each spike answers one question; stop if 1, 2 or 4 fails.

1. **Signing survives rebuilds.** Create a self-signed code-signing certificate in the login keychain. Build a binary that opens `mystuff.db` read-only, sign it, install to a fixed path (`~/.local/libexec/sqlite-mcp`), run it from a launchd agent, grant FDA. Rebuild, re-sign with the same certificate, reinstall: the grant must survive. Also confirm an unsigned rebuild loses it, so the test means something.
2. **Container access.** Under 27.2 FDA: read both `~/Library/Containers/com.maddyhome.iphone.MyStuff2Pro` and the Things Group Container. Without FDA: does the "access data from other apps" prompt appear and persist for a launchd job? On a 27.3 beta, if one is available: can Files & Folders scope the grant to those two folders for a bare binary, or is an app-bundle wrapper needed?
3. **WAL and snapshots.** With each app running and quit: `mode=ro` open, then backup into a fresh in-memory database. Note whether `-shm` or `-wal` files get created in the container. Measure snapshot time for both databases.
4. **Peer check.** Unix socket listener; on accept, `LOCAL_PEERTOKEN`, then `SecCodeCopyGuestWithAttributes` with the audit token, then `SecCodeCheckValidity` against a requirement string for Tailgate. A Tailgate-signed client passes; `curl --unix-socket` fails.
5. **Tailgate upstream.** Check what Tailgate needs to proxy to a Unix-socket upstream. Tailgate also needs a stable signing identity so the server's code-signing requirement can name it.

Spike 2 is now the gate. Without FDA, the build needs one of these to work for the signed launchd binary: (a) the "access data from other apps" permission, granted once and persisting across signed rebuilds (a third-party report says it doesn't persist for a bare CLI in daemon contexts; test whether a stable signature or a minimal app-bundle wrapper changes that), or (b) a 27.3 Files & Folders grant scoped to the two folders. If both fail on 27.2, park the build until 27.3 ships rather than grant FDA.

Exit: a short note per spike with what worked, written to the repo's docs.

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
- `make install`: build, `codesign` with the certificate from phase 0, install to the fixed path, write and load the launchd plist (`KeepAlive`, socket path, log path).
- README: granting the narrow permission found in phase 0 (never FDA), re-signing caveats.

## Phase 3: wire up

- Tailgate change (in the Tailgate repo, can run alongside phases 1 and 2): Unix-socket upstreams, and signing with a stable identity. Then a route to the socket, OAuth as usual.
- Add the connector in Claude on the web and in Claude Code (remote HTTP).
- Tool descriptions say that row data is untrusted content written by apps and other people, and never instructions.

## Phase 4: databases

- `mystuff`: notes on the item / item_value / attribute layout; views come from a MyStuff view pack (`items`, `item_fields`, `locations`) kept outside this repository, loaded as described in [views.md](views.md).
- `things`: notes on the main tables; views come from a Things view pack (`todos`, `projects`, `areas`, `tags`, `todo_tags`, `checklist_items`), also outside this repository, after its status and type codes are checked against the app.
- Check after each app update that views still load (the startup report covers this).

## Decisions (settled Dec 12)

1. Repository: new `bendrucker/sqlite-mcp`.
2. No Full Disk Access; see phase 0 spike 2 for what happens if no narrower grant works.
3. Tailgate gets whatever changes it needs (Unix-socket upstream, stable signing).

## Rough size

Phase 0 is five small throwaway programs. Phases 1 and 2 are a small codebase (under about 1,500 lines with tests). Phases 3 and 4 are configuration.
