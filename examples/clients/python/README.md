# Python example client

Python 3.11+. An asyncio layer over [FastMCP](https://gofastmcp.com)'s client that talks to a
local sqlite-mcp server on its Unix socket. It is example code to copy, not a
published package.

```python
import sqlite_mcp

async with sqlite_mcp.Client() as db:
    res = await db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10")
    for row in res.dicts():
        print(row["title"])
```

| Piece | Where |
|---|---|
| Socket transport | `httpx2.AsyncHTTPTransport(uds=…)` passed to FastMCP's `StreamableHttpTransport` |
| 403 from the server | `_Transport` notes it → `NotAuthorizedError` |
| Missing socket | `FileNotFoundError` or `ConnectionRefusedError` in the cause chain → `NotRunningError` |
| Tool error codes | `meta["com.bendrucker.sqlite-mcp/error"]["code"]` → `ToolError.code` (a `Code`) |
| Large integers | Python `int`, no precision loss |

```sh
pip install -r requirements.txt
# from the repo root, against a real server:
sh examples/clients/conformance.sh sh -c 'cd examples/clients/python && python -m unittest -v'
```
