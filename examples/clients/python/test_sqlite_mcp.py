"""Run against a real server from the repo root:

    sh examples/clients/conformance.sh sh -c 'cd examples/clients/python && python -m unittest -v'
"""

import asyncio
import os
import tempfile
import unittest

import sqlite_mcp

SOCKET = os.environ.get("SQLITE_MCP_SOCKET")


@unittest.skipUnless(SOCKET, "SQLITE_MCP_SOCKET is not set; run through conformance.sh")
class Conformance(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.db = await self.enterAsyncContext(sqlite_mcp.Client(SOCKET))

    async def test_list_databases(self):
        dbs = await self.db.list_databases()
        self.assertEqual([d.name for d in dbs], ["app"])

    async def test_query(self):
        res = await self.db.query("app", "SELECT id, name FROM item ORDER BY id")
        self.assertEqual(res.columns, ["id", "name"])
        self.assertEqual(next(res.dicts()), {"id": 1, "name": "Tubeless tire 700x28"})
        self.assertEqual(res.row_count, 2)

    async def test_max_rows(self):
        res = await self.db.query("app", "SELECT id FROM item", max_rows=1)
        self.assertEqual(len(res.rows), 1)
        self.assertTrue(res.truncated)

    async def test_large_integer(self):
        res = await self.db.query("app", "SELECT 9007199254740993 AS n")
        self.assertEqual(res.rows[0][0], 9007199254740993)

    async def test_concurrent(self):
        results = await asyncio.gather(*(self.db.query("app", f"SELECT {i} AS n") for i in range(5)))
        self.assertEqual([r.rows[0][0] for r in results], list(range(5)))

    async def test_describe(self):
        desc = await self.db.describe("app", "item")
        self.assertEqual([c["name"] for c in desc["table"]["columns"]][:2], ["id", "name"])

    async def test_timeout(self):
        async with sqlite_mcp.Client(SOCKET, timeout=0.2) as db:
            with self.assertRaises(TimeoutError):
                await db.query("app", "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT count(*) FROM c")

    async def test_error_codes(self):
        cases = [
            ("hidden", "SELECT 1", "unknown_database"),
            ("app", "DELETE FROM item", "denied"),
            ("app", "SELEC 1", "sql_error"),
        ]
        for db, sql, code in cases:
            with self.subTest(sql=sql):
                with self.assertRaises(sqlite_mcp.ToolError) as cm:
                    await self.db.query(db, sql)
                self.assertEqual(cm.exception.code, code)
        with self.assertRaises(sqlite_mcp.ToolError) as cm:
            await self.db.describe("app", "nope")
        self.assertIs(cm.exception.code, sqlite_mcp.Code.UNKNOWN_TABLE)


class Connect(unittest.IsolatedAsyncioTestCase):
    async def test_not_running(self):
        with tempfile.TemporaryDirectory(dir="/tmp") as d:
            with self.assertRaises(sqlite_mcp.NotRunningError):
                async with sqlite_mcp.Client(os.path.join(d, "missing.sock")):
                    pass

    async def test_not_authorized(self):
        async def forbidden(reader, writer):
            await reader.read(1)
            writer.write(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 9\r\nConnection: close\r\n\r\nforbidden")
            await writer.drain()
            writer.close()

        with tempfile.TemporaryDirectory(dir="/tmp") as d:
            path = os.path.join(d, "s.sock")
            async with await asyncio.start_unix_server(forbidden, path):
                with self.assertRaises(sqlite_mcp.NotAuthorizedError):
                    async with sqlite_mcp.Client(path):
                        pass


if __name__ == "__main__":
    unittest.main()
