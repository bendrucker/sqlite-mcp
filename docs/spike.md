# Spike brief: sqlite-mcp phase 0 on the Studio

Ben asked for this spike to run as a Claude Code session on his Mac Studio. It answers go/no-go questions for a read-only SQLite MCP server (Go, mattn/go-sqlite3) that reads app databases without Full Disk Access. Throwaway code only, in a new scratch folder such as `~/src/sqlite-mcp-spike`. Write findings to `FINDINGS.md` there, one section per spike: what you ran, what happened, verdict.

Ground rules:
- Never write to an app's database. Open with `file:<path>?mode=ro`. Copy nothing out of the containers except into memory.
- Never grant, request or suggest Full Disk Access for the spike binary. Ben decided against it.
- Permission prompts and System Settings changes are Ben's to click. Stop and tell him exactly what to approve, then continue.
- Results only count for a binary run by launchd. A binary run from your own shell inherits your terminal's or Claude's permissions and proves nothing.
- Creating a self-signed code-signing certificate in the login keychain is part of the spike; Ben may need to approve keychain prompts.

Databases:
- MyStuff2 Pro: `~/Library/Containers/com.maddyhome.iphone.MyStuff2Pro/Data/Library/Application Support/db/C3AE747B-8F5F-4298-BC0C-4B37BDA480B9/mystuff.db` (plain SQLite, about 768 KB).
- Things 3: find its SQLite file under `~/Library/Group Containers/` (folder name contains `culturedcode`).

## Spike 1: signing identity survives rebuilds

1. Create a self-signed code-signing certificate (for example "sqlite-mcp dev") in the login keychain.
2. Build a tiny Go program that opens mystuff.db read-only, runs `select count(*) from item`, and logs the result or error to a file.
3. Sign it with that certificate, install to a fixed path (`~/.local/libexec/sqlite-mcp-spike`), run it from a launchd agent (RunAtLoad, StandardOutPath).
4. Record what happens without any grant (error, prompt, success).
5. After whatever grant spike 2 finds, rebuild, re-sign with the same certificate, reinstall, rerun: does the grant survive? Then an unsigned (ad hoc) rebuild: does it lose the grant?

## Spike 2: narrowest grant that reaches the containers (the gate)

From the launchd agent, for both databases:
1. Does the "access data from other apps" prompt appear? If Ben allows it, does it persist across reruns and across a signed rebuild?
2. If it doesn't appear or doesn't persist, wrap the same binary in a minimal app bundle (Info.plist with a bundle identifier, signed with the same certificate, launchd runs the executable inside the bundle) and repeat.
3. Report the macOS version (`sw_vers`). If it's 27.3 or later, also test a Files & Folders grant scoped to the two container folders.
Verdict: which grant works, or that none does on this macOS version.

## Spike 3: WAL and snapshots

With each app running, then quit:
1. List the database's `-wal` and `-shm` files before and after a read-only open.
2. Use the SQLite backup API into a fresh `:memory:` database and time it.
3. Note any lock errors or files created in the app's container.

## Spike 4: peer check on a Unix socket

1. Tiny Go server listening on a Unix socket in a 0700 directory.
2. On accept: getsockopt `LOCAL_PEERTOKEN` for the audit token, then via cgo and the Security framework: `SecCodeCopyGuestWithAttributes` with `kSecGuestAttributeAudit`, then `SecCodeCheckValidity` against a requirement string naming a test client's identifier and certificate.
3. A test client signed with the spike certificate passes; `curl --unix-socket` and an unsigned client are rejected.

Spike 5 (Tailgate Unix-socket upstream) is being handled in Ben's Config project, not here.

When done, summarise the verdict per spike in a few lines for Ben, with FINDINGS.md's path.
