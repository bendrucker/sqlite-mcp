# Go example client

A typed wrapper over the official [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk)
that talks to a local sqlite-mcp server on its Unix socket. It is example code
to copy, not a published module.

```go
import sqlitemcp "github.com/bendrucker/sqlite-mcp/examples/clients/go"

c, err := sqlitemcp.Connect(ctx, socket) // socket from sqlitemcp.DefaultSocket()
switch {
case errors.Is(err, sqlitemcp.ErrNotRunning):    // nothing on the socket
case errors.Is(err, sqlitemcp.ErrNotAuthorized): // this binary matches no [[callers]] entry
}
defer c.Close()

res, err := c.Query(ctx, "things", "SELECT uuid, title FROM TMTask LIMIT 10")
if sqlitemcp.HasCode(err, sqlitemcp.CodeUnknownDatabase) {
	// missing, or not in this caller's databases
}

type task struct {
	UUID  string `json:"uuid"`
	Title string `json:"title"`
}
tasks, err := sqlitemcp.Scan[task](res)
```

| Piece | Where |
|---|---|
| Socket transport | `Connect`: an `http.Transport` that dials the socket |
| 403 from the server | `rejectForbidden` → `ErrNotAuthorized` |
| Tool error codes | `_meta["com.bendrucker.sqlite-mcp/error"].code` → `*Error` |
| Large integers | decoded as `json.Number` |

The server identifies the calling process by its code signature, so a program
using this needs its own `[[callers]]` entry. `cmd/sqlite-mcp/conformance_test.go`
runs it against the real server.
