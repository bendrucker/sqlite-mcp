"""Example asyncio client for a local sqlite-mcp server.

A typed layer over FastMCP's client, talking to the server on its Unix socket.
Copy it into a project; it is not a published package.

    async with sqlite_mcp.Client() as db:
        res = await db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10")
        for row in res.dicts():
            ...

The server checks the calling process's code signature. A Python program is
checked as its interpreter, so ship it as a signed executable before giving it
its own [[callers]] entry.
"""

from __future__ import annotations

import os
from collections.abc import Iterator, Mapping
from dataclasses import dataclass, fields
from types import TracebackType
from typing import Any, Self

import httpx2
from fastmcp import Client as MCPClient
from fastmcp.client.transports import StreamableHttpTransport

ERROR_META = "com.bendrucker.sqlite-mcp/error"

__all__ = ["Client", "Database", "Result", "Error", "NotRunning", "NotAuthorized", "default_socket"]


def default_socket() -> str:
    """The socket path in the example configuration."""
    return os.path.expanduser("~/.local/state/sqlite-mcp/sqlite-mcp.sock")


class NotRunning(Exception):
    """Nothing is listening on the socket."""


class NotAuthorized(Exception):
    """The server matched this process to no caller."""


class Error(Exception):
    """A failed tool call, with a stable code such as "unknown_database".

    New codes may be added; treat an unknown one like "internal".
    """

    def __init__(self, code: str, message: str) -> None:
        super().__init__(f"{code}: {message}")
        self.code = code
        self.message = message


@dataclass(frozen=True, slots=True)
class Database:
    name: str
    path: str
    size_bytes: int | None = None
    snapshot_taken_at: str | None = None
    snapshot_age_seconds: float | None = None
    error: str | None = None
    """Why the last snapshot failed. Queries use the previous one, if any."""
    notes_summary: str | None = None

    @classmethod
    def from_json(cls, d: Mapping[str, Any]) -> Self:
        # The server may add fields.
        return cls(**{f.name: d[f.name] for f in fields(cls) if f.name in d})


@dataclass(frozen=True, slots=True)
class Result:
    columns: list[str]
    rows: list[list[Any]]
    row_count: int
    truncated: bool = False
    truncated_reason: str | None = None
    snapshot_age_seconds: float = 0.0
    snapshot_error: str | None = None
    """Why the latest snapshot failed; the result came from an older one."""

    def dicts(self) -> Iterator[dict[str, Any]]:
        """Each row as a dict keyed by column name."""
        for row in self.rows:
            yield dict(zip(self.columns, row, strict=True))


class _Transport(httpx2.AsyncHTTPTransport):
    """Dials the socket and remembers a 403, which FastMCP reports only as a
    generic error."""

    forbidden = False

    async def handle_async_request(self, request: httpx2.Request) -> httpx2.Response:
        response = await super().handle_async_request(request)
        if response.status_code == 403:
            self.forbidden = True
        return response


class Client:
    """A session with one server. Use it as an async context manager; calls
    may run concurrently."""

    def __init__(self, socket: str | None = None, *, timeout: float = 30.0) -> None:
        self.socket = socket or default_socket()
        self._http = _Transport(uds=self.socket)

        def factory(**kwargs: Any) -> httpx2.AsyncClient:
            # Reads wait for the query's own timeout on the server.
            kwargs.setdefault("timeout", httpx2.Timeout(timeout, read=None))
            return httpx2.AsyncClient(transport=self._http, **kwargs)

        # The host is ignored; every request goes to the socket.
        transport = StreamableHttpTransport("http://sqlite-mcp/mcp", httpx_client_factory=factory)
        self._mcp = MCPClient(transport, timeout=timeout)

    async def __aenter__(self) -> Self:
        try:
            await self._mcp.__aenter__()
        except Exception as e:
            if self._http.forbidden:
                raise NotAuthorized(f"{self.socket}: this process matches no caller") from e
            if _caused_by(e, (FileNotFoundError, ConnectionRefusedError)):
                raise NotRunning(f"nothing is listening on {self.socket}") from e
            raise
        return self

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        await self._mcp.__aexit__(exc_type, exc, tb)

    async def list_databases(self) -> list[Database]:
        """The databases this caller can use."""
        out = await self._call("list_databases", {})
        return [Database.from_json(d) for d in out["databases"]]

    async def describe(self, db: str, table: str | None = None) -> dict[str, Any]:
        """A database's objects, or one table's columns, indexes and keys."""
        args = {"db": db} | ({"table": table} if table else {})
        return await self._call("describe", args)

    async def query(self, db: str, sql: str, *, max_rows: int | None = None) -> Result:
        """Run one read-only statement against a snapshot of db."""
        args: dict[str, Any] = {"db": db, "sql": sql}
        if max_rows is not None:
            args["max_rows"] = max_rows
        out = await self._call("query", args)
        return Result(
            columns=out["columns"],
            rows=out["rows"],
            row_count=out["row_count"],
            truncated=out.get("truncated", False),
            truncated_reason=out.get("truncated_reason"),
            snapshot_age_seconds=out.get("snapshot_age_seconds", 0.0),
            snapshot_error=out.get("snapshot_error"),
        )

    async def _call(self, name: str, args: dict[str, Any]) -> dict[str, Any]:
        res = await self._mcp.call_tool(name, args, raise_on_error=False)
        if res.is_error:
            code = ((res.meta or {}).get(ERROR_META) or {}).get("code", "internal")
            text = " ".join(getattr(c, "text", "") for c in res.content).strip()
            raise Error(code, text)
        return res.structured_content or {}


def _caused_by(e: BaseException, types: tuple[type[BaseException], ...]) -> bool:
    seen: set[int] = set()
    stack: list[BaseException | None] = [e]
    while stack:
        cur = stack.pop()
        if cur is None or id(cur) in seen:
            continue
        seen.add(id(cur))
        if isinstance(cur, types):
            return True
        if isinstance(cur, BaseExceptionGroup):
            stack.extend(cur.exceptions)
        stack += [cur.__cause__, cur.__context__]
    return False
