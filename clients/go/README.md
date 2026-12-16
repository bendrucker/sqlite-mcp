# sqlite-mcp Go client

Calls a local sqlite-mcp server over its Unix socket. No dependencies.

```go
import sqlitemcp "github.com/bendrucker/sqlite-mcp/clients/go"

c := sqlitemcp.New(sqlitemcp.DefaultSocket())
res, err := c.Query(ctx, "things", "SELECT uuid, title FROM TMTask LIMIT 10")
switch {
case errors.Is(err, sqlitemcp.ErrNotRunning):    // nothing on the socket
case errors.Is(err, sqlitemcp.ErrNotAuthorized): // this binary is not a [[callers]] entry
case sqlitemcp.HasCode(err, sqlitemcp.CodeUnknownDatabase):
}

type task struct {
	UUID  string `json:"uuid"`
	Title string `json:"title"`
}
tasks, err := sqlitemcp.Scan[task](res)
```

The server identifies the calling process by its code signature, so a program
using this package needs its own `[[callers]]` entry. Interpreted programs are
checked as their interpreter; see the main README.

Each call is one HTTP request in the sessionless MCP revision (`2026-07-28`),
so there is nothing to open or close. `cmd/sqlite-mcp/conformance_test.go`
runs this client against the real server.
