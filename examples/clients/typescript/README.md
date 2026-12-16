# TypeScript example client

A typed layer over the MCP TypeScript SDK (`@modelcontextprotocol/client`)
that talks to a local sqlite-mcp server on its Unix socket. Runs on Node 22.18+
and Bun. It is example code to copy, not a published package.

```ts
import { NotAuthorizedError, SqliteMcpError, connect, rowObjects } from "./sqlite-mcp.ts";

const db = await connect(); // or: await using db = await connect(); on Node 24+ and Bun
try {
  const res = await db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10");
  for (const row of rowObjects(res)) console.log(row.title);
} catch (err) {
  if (err instanceof SqliteMcpError && err.code === "unknown_database") {
    // missing, or not in this caller's databases
  }
} finally {
  await db.close();
}
```

| Piece | Where |
|---|---|
| Socket transport | `socketFetch`: undici's `Agent` with `socketPath` on Node, `fetch(…, { unix })` on Bun |
| Protocol revision | pinned to `2026-07-28` through `versionNegotiation` |
| 403 from the server | `SdkHttpError` with status 403 → `NotAuthorizedError` |
| Tool error codes | `_meta["com.bendrucker.sqlite-mcp/error"].code` → `SqliteMcpError` |
| Large integers | the text content parsed with `lossless-json`; unsafe integers become `bigint` |

```sh
npm ci
npm run typecheck
# from the repo root, against a real server:
sh examples/clients/conformance.sh sh -c 'cd examples/clients/typescript && node --test'
```
