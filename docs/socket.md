# Connections are the interface

sqlite-mcp is used only over connections to a running server, made through its
Unix socket or, on macOS, [over XPC](#connections-over-xpc). Other processes,
such as Tailgate or another MCP server, connect as clients. Each one is matched
to a `[[callers]]` entry by its code signature and sees only that entry's
databases. The server is the only process that needs a Files & Folders grant.

## Components and trust boundaries

```mermaid
flowchart LR
  subgraph user["Ben's user account"]
    subgraph callers["Callers (separate processes)"]
      tg["Tailgate<br/>signed"]
      other["Another MCP server<br/>signed executable"]
      script["Script under bun, node, python3<br/>interpreter's identity"]
    end
    launchd["launchd<br/>owns the socket"]
    sock[/"sqlite-mcp.sock<br/>dir 0700, socket 0600"/]
    subgraph app["SQLite MCP.app (signed, holds the TCC grant)"]
      pc["peercheck<br/>uid + code requirement"]
      mcp["go-sdk handler<br/>stateless, JSON responses"]
      tools["tools<br/>list_databases, describe, query"]
      snap[("in-memory snapshots")]
    end
    src[("app databases<br/>in protected containers")]
  end
  web["Claude on the web"] -- "OAuth" --> tg
  tg --> sock
  other --> sock
  script -. "only via an<br/>interpreter entry" .-> sock
  launchd -- "creates at login" --> sock
  sock --> pc --> mcp --> tools --> snap
  snap -- "reads into memory" --> src
```

| Boundary | Enforced by |
|---|---|
| Other users | Directory mode 0700, socket mode 0600, peer uid check |
| Other processes of the same user | Code requirement checked against the peer's audit token, on accept and for each request, or against the XPC message that asks for the connection |
| Databases a caller may not read | `[[callers]].databases`; the rest answer `unknown_database` |
| Writes to app data | Queries run on snapshots; the authorizer refuses writes |
| Remote clients | Tailgate's OAuth; the server sees Tailgate as one caller |

No in-process bindings ship. A library loaded into `python3` or `node` would
read files under the host's TCC identity, so the host would need the grant, and
a grant on an interpreter covers every script it runs.

## Request sequence

```mermaid
sequenceDiagram
  participant C as Client (MCP SDK)
  participant L as Listener + peercheck
  participant H as MCP handler
  participant T as Tool
  C->>L: connect(sqlite-mcp.sock)
  L->>L: accept, read audit token
  alt no caller matches
    L-->>C: after first byte, HTTP/1.1 403 forbidden, close
  else caller matches
    L->>H: conn tagged with Peer{caller, identity}
    C->>H: POST /mcp tools/call (Mcp-Protocol-Version 2026-07-28)
    H->>H: check the peer again, 403 and close if it changed
    H->>H: drop client X-Sqlite-Mcp-* headers, set Peer and Caller
    H->>T: call(caller, args)
    T->>T: check db is in the caller's list
    T-->>H: structuredContent, or isError with a _meta code
    H-->>C: 200 application/json
  end
```

Each call is one `POST` under the sessionless MCP revision `2026-07-28`, and the
server keeps no session state. Cancelling a call on the client does not stop
its query on the server, which runs until it finishes or hits `query_timeout`.

## Caller authorization

```mermaid
flowchart TD
  A[connection accepted] --> B{"peer uid is<br/>the server's uid?"}
  B -- no --> R[403, close]
  B -- yes --> C[next caller in config order]
  C --> D{requirement set?}
  D -- yes --> E{"code behind the audit token<br/>satisfies it?<br/>SecCodeCheckValidity"}
  D -- "no, -allow-same-user" --> M
  E -- yes --> M[caller matched]
  E -- no --> F{more callers?}
  F -- yes --> C
  F -- no --> R
  M --> G[serve with that caller's databases]
```

On Linux only the uid check runs (`SO_PEERCRED`). A caller without a
`requirement` matches any process of the same user, so on macOS the server
refuses one unless an unsigned build is passed `-allow-same-user`, and it must
come last.

The rules live in the config. A signed build reads only
`/Library/Application Support/sqlite-mcp/config.toml` and refuses it, or a notes
file or pack it names, unless root alone can change them.

A caller that passes its connected socket to another process with
`SCM_RIGHTS` passes on its scope. The server can't see that.

## Connections over XPC

On macOS the agent also registers a Mach service, `com.bendrucker.sqlite-mcp`,
that hands out connections. Both sides check the other's code signature: the
server matches the client to a caller, and the client names a requirement the
server has to satisfy.

```mermaid
sequenceDiagram
  participant C as Client
  participant LD as launchd
  participant S as sqlite-mcp serve
  C->>LD: XPC message to com.bendrucker.sqlite-mcp, reply wanted
  LD->>S: start ProgramArguments if it isn't running
  S->>S: match the message's sender to a caller
  alt no caller matches
    S-->>C: error = forbidden
  else caller matches
    S->>S: socketpair()
    S-->>C: fd = one end
    C->>C: macOS drops a reply from a server that fails the requirement
    C->>S: HTTP and MCP over the socket, as in the request sequence
  end
```

| Message | Contents |
|---|---|
| Request | A dictionary. The server ignores its keys |
| Reply | `fd`, a connected stream socket, or `error`: `forbidden` when no caller matches, `unavailable` when the server is stopping or can't take more connections |

A connection belongs to the caller that asked for it, so the server doesn't
check it again for each request. It outlives the XPC connection, and closing it
is how either side ends it.

`examples/clients/go` has a dialer, `DialXPC`, to copy. The other example
clients use the socket. For the requirement, use the server's designated one:
what `codesign -d -r- "SQLite MCP.app"` prints after `designated =>`.

The socket stays as long as the config has `socket`. Remove it once every client
uses XPC, then run `install-agent`. Linux has only the socket.

## launchd activation

```mermaid
sequenceDiagram
  participant I as sqlite-mcp install-agent
  participant LD as launchd
  participant C as Client
  participant S as sqlite-mcp serve
  I->>I: write the agent plist from the config
  I->>LD: launchctl bootstrap gui/UID
  LD->>LD: create socket from Sockets.Listener, mode 0600
  C->>LD: connect
  LD->>S: start ProgramArguments
  S->>LD: launch_activate_socket("Listener")
  LD-->>S: listening fd
  S->>S: wrap the fd in peercheck
  S-->>C: accept, queued in the backlog until now
  Note over S: stays up, so snapshots stay in memory
```

Started any other way, `launch_activate_socket` reports no socket and the server
listens on the configured `socket`, removing a stale socket file first. It has
no Mach service then, since only launchd can register one. The
plist is generated from the config, so the two can't disagree about the path.
There is no idle exit: a restart would drop the snapshots, and the next query
would wait for a full copy.

## Configuration

| Key | Type | Default | Notes |
|---|---|---|---|
| `socket` | path | | Its directory must be 0700. Optional on macOS, where clients can use XPC |
| `query_timeout` | duration | `5s` | Per call |
| `max_rows` | int | 200 | Default and ceiling; a call's `max_rows` can only lower it |
| `max_bytes` | int | 256 KiB | Result size cap |
| `query_log` | path | none | Records the caller of each query |
| `[[callers]].name` | string | | Shown in the server log and query log |
| `[[callers]].requirement` | code requirement | | Usually from `codesign -d -r- <client>`; unset only with `-allow-same-user`, which signed builds don't have |
| `[[callers]].databases` | list | | Database names, or `["*"]` |
| `peer_requirement` | code requirement | | Deprecated; read as a caller named `default` with every database |

```toml
[[callers]]
name = "tailgate"
requirement = 'identifier "com.bendrucker.tailgate" and certificate leaf = H"..."'
databases = ["*"]

[[callers]]
name = "things-mcp"
requirement = 'identifier "com.bendrucker.things-mcp" and certificate leaf = H"..."'
databases = ["things"]
```

### Interpreted callers

A requirement identifies an executable, and for a script that is the
interpreter: an entry for `bun` admits every Bun script running as Ben.
Homebrew's interpreters are usually signed ad hoc, so their requirement is a
cdhash that changes on every upgrade. A caller written in an interpreted
language should ship as a signed single-file executable, such as
`bun build --compile` output, or PyInstaller for Python.

## Errors

A failed tool call is a result with `isError` set and
`_meta["com.bendrucker.sqlite-mcp/error"].code`. Its text content is the message
for people.

| Code | Meaning |
|---|---|
| `unknown_database` | No such database, or not in the caller's list |
| `unknown_table` | `describe` named no table or view |
| `denied` | The authorizer refused the statement |
| `sql_error` | SQLite rejected the statement for another reason |
| `timeout` | The call ran past `query_timeout` |
| `unavailable` | The database has never produced a snapshot |
| `invalid_argument` | An argument is missing or has the wrong type |
| `internal` | Anything else |

| Connection failure | On the wire | Example clients report |
|---|---|---|
| Socket missing, or nothing listening | `ENOENT` or `ECONNREFUSED` | not running |
| Peer matches no caller | HTTP 403, body `forbidden` | not authorized |
| No agent registered the Mach service | XPC connection invalid | not running |
| Peer matches no caller over XPC | `error`: `forbidden` | not authorized |
| Server fails the client's requirement | XPC drops the reply | wrong server |

## Versioning

| Surface | Rule |
|---|---|
| Tools | Additive only: new optional arguments, output fields and tools. A breaking change ships as a new tool, such as `query_v2`, beside the old one for a release |
| Output fields | Clients ignore fields they don't know |
| Error codes | Added, never repurposed; clients treat an unknown code as `internal` |
| MCP protocol | Clients pin `2026-07-28`; the conformance tests fail if an SDK upgrade drops it |
| Config | `peer_requirement` is read for one more release, with a warning |
| Clients | Example code, not published; each pins the SDK version it was tested with |

## Example clients

Each client in `examples/clients/<language>` is a thin layer over that
language's MCP SDK, with typed results and errors, meant to be copied.
`examples/clients/conformance.sh` builds the server, writes fixture databases,
starts `serve` on a temporary socket and runs a client's tests against it. CI
runs it for every client on Linux.

| Language | SDK | Socket transport | Concurrency | How a 403 is detected |
|---|---|---|---|---|
| Go | `modelcontextprotocol/go-sdk` | `http.Transport` with a Unix or XPC `DialContext` | goroutines | a RoundTripper maps 403 to `ErrNotAuthorized` |
| Python | FastMCP 4 | `httpx2.AsyncHTTPTransport(uds=...)` | asyncio | the transport records the 403 |
| TypeScript | `@modelcontextprotocol/client` 2 | undici `Agent` on Node 22.19+, `fetch` with `unix` on Bun | promises | `SdkHttpError.status` |
| Rust | `rmcp` 3.15 | `from_unix_socket_with_config` | tokio; `Client` clones share a session | rmcp's error text, hence `rmcp = "~3.15"` |

Every client keeps 64-bit integers exact: `json.Number` in Go, `int` in Python,
`bigint` above 2^53 in TypeScript through `lossless-json`, `i64` and `u64` in
Rust.

## Unverified on macOS

CI on `macos-latest` covers the code requirement check with test clients it
signs itself. Nothing below has been checked on a real install yet.

| # | Claim | How to check on the Studio |
|---|---|---|
| 1 | A socket-activated launch keeps the Files & Folders grant | `launchctl kickstart -k gui/$(id -u)/com.bendrucker.sqlite-mcp`, then `query` a protected database through Tailgate; expect rows and no "Data Access Blocked" notification |
| 2 | The grant survives a re-sign | `make install` after a code change, then repeat 1 |
| 3 | Callers need no grant | From a signed caller with no Files & Folders entry, `query` a protected database; expect rows |
| 4 | A stdio child of Claude Desktop presents its own signature | Run a signed caller under Claude Desktop; the server log's peer names the caller's identifier, not Claude Desktop's |
| 5 | Interpreter identities | `codesign -d -r- "$(command -v bun)" "$(command -v node)" "$(command -v python3)"`; note which are ad hoc |
| 6 | A compiled Bun caller can be matched | `bun build --compile`, then `codesign -f -s "$SIGN_IDENTITY" -i com.bendrucker.things-mcp`, add a caller entry and connect; expect `caller=things-mcp` in the log |
| 7 | Embedded code is attributed to its host | Load a dylib signed with Ben's certificate into `python3` under launchd and read a protected database; expect a denial naming `python3`. Only confirms the rejection of bindings |
| 8 | Hosts' library validation | Whether `python3`, `node` and Claude Desktop's helper load a dylib signed by another team. Only matters for the rejected design |

Check 1 gates relying on socket activation. Checks 3 to 6 gate the first
external caller.
