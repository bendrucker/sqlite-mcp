# Rust example client

A typed layer over [rmcp](https://crates.io/crates/rmcp), the official Rust MCP
SDK, that talks to a local sqlite-mcp server on its Unix socket. It is example
code to copy, not a published crate.

```rust
use sqlite_mcp_example_client::{Client, Code, Error};

#[derive(serde::Deserialize)]
struct Task {
    uuid: String,
    title: String,
}

let db = Client::connect(Client::default_socket().expect("HOME is set")).await?;
match db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10", None).await {
    Ok(res) => {
        let tasks: Vec<Task> = res.scan()?;
    }
    Err(Error::Tool { code: Code::UnknownDatabase, .. }) => {
        // missing, or not in this caller's databases
    }
    Err(e) => return Err(e),
}
db.close().await;
```

| Piece | Where |
|---|---|
| Socket transport | rmcp's `StreamableHttpClientTransport::from_unix_socket_with_config` |
| Protocol revision | `ClientLifecycleMode::Discover` with `2026-07-28` |
| Missing socket | `io::ErrorKind::NotFound` or `ConnectionRefused` → `Error::NotRunning` |
| 403 from the server | `Error::NotAuthorized`, matched on rmcp's message text (hence `rmcp = "~3.15"`) |
| Tool error codes | `_meta["com.bendrucker.sqlite-mcp/error"].code` → `Error::Tool { code }` |
| Large integers | `serde_json` keeps `i64` and `u64` exact |
| Sharing | `Client` is `Clone`; clones share one session, which ends when the last clone is closed or dropped |
| Results | `CallToolResult::into_typed`; `describe` returns a typed `Description` |

```sh
# from the repo root, against a real server:
sh examples/clients/conformance.sh sh -c 'cd examples/clients/rust && cargo test -- --include-ignored'
```

Plain `cargo test` runs only the tests that need no server.
