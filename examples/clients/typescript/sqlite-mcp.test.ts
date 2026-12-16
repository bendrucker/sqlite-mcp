// Runs against a real server from the repo root:
//
//   sh examples/clients/conformance.sh sh -c 'cd examples/clients/typescript && node --test'
//
// Without SQLITE_MCP_SOCKET only the connection tests run.

import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { join } from "node:path";
import { after, before, describe, test } from "node:test";

import { NotAuthorizedError, NotRunningError, SqliteMcpError, connect, rowObjects, type SqliteMcp } from "./sqlite-mcp.ts";

const socket = process.env.SQLITE_MCP_SOCKET;

describe("conformance", { skip: socket ? false : "SQLITE_MCP_SOCKET is not set" }, () => {
  let db: SqliteMcp;
  before(async () => {
    db = await connect(socket);
  });
  after(() => db?.close());

  test("lists only the caller's databases", async () => {
    assert.deepEqual((await db.listDatabases()).map((d) => d.name), ["app"]);
  });

  test("queries", async () => {
    const res = await db.query("app", "SELECT id, name FROM item ORDER BY id");
    assert.deepEqual(res.columns, ["id", "name"]);
    assert.deepEqual(rowObjects(res)[0], { id: 1, name: "Tubeless tire 700x28" });
    assert.equal(res.row_count, 2);
  });

  test("keeps 64-bit integers", async () => {
    const res = await db.query("app", "SELECT 9007199254740993 AS n, 1.5 AS f");
    assert.deepEqual(res.rows[0], [9007199254740993n, 1.5]);
  });

  test("runs calls concurrently", async () => {
    const results = await Promise.all([0, 1, 2, 3, 4].map((i) => db.query("app", `SELECT ${i} AS n`)));
    assert.deepEqual(results.map((r) => r.rows[0]![0]), [0, 1, 2, 3, 4]);
  });

  test("limits rows", async () => {
    const res = await db.query("app", "SELECT id FROM item", { maxRows: 1 });
    assert.equal(res.rows.length, 1);
    assert.equal(res.truncated, true);
  });

  test("describes a table", async () => {
    const desc = await db.describe("app", { table: "item" });
    assert.deepEqual(desc.table?.columns.slice(0, 2).map((c) => c.name), ["id", "name"]);
  });

  test("returns error codes", async () => {
    const cases: [string, string, string][] = [
      ["hidden", "SELECT 1", "unknown_database"],
      ["app", "DELETE FROM item", "denied"],
      ["app", "SELEC 1", "sql_error"],
    ];
    for (const [name, sql, code] of cases) {
      await assert.rejects(db.query(name, sql), (err) => err instanceof SqliteMcpError && err.code === code);
    }
    await assert.rejects(db.describe("app", { table: "nope" }), (err) => err instanceof SqliteMcpError && err.code === "unknown_table");
  });
});

test("close is idempotent", { skip: socket ? false : "SQLITE_MCP_SOCKET is not set" }, async () => {
  const db = await connect(socket);
  await db.close();
  await db.close();
});

test("not running", async () => {
  const dir = mkdtempSync("/tmp/smc");
  try {
    await assert.rejects(connect(join(dir, "missing.sock")), NotRunningError);
  } finally {
    rmSync(dir, { recursive: true });
  }
});

test("not authorized", async () => {
  const dir = mkdtempSync("/tmp/smc");
  const path = join(dir, "s.sock");
  // What the server sends a peer it won't serve.
  const server = createServer((conn) => {
    conn.once("data", () => conn.end("HTTP/1.1 403 Forbidden\r\nContent-Length: 9\r\nConnection: close\r\n\r\nforbidden"));
  });
  await new Promise<void>((resolve) => server.listen(path, resolve));
  try {
    await assert.rejects(connect(path), NotAuthorizedError);
  } finally {
    server.close();
    rmSync(dir, { recursive: true });
  }
});
