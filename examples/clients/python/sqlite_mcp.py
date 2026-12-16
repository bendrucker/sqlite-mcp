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
from enum import StrEnum
from types import TracebackType
from typing import Any, NotRequired, Self, TypedDict

import httpx2
from fastmcp import Client as MCPClient
from fastmcp.client.transports import StreamableHttpTransport
from mcp.shared.exceptions import MCPError
from mcp.types import TextContent

ERROR_META = "com.bendrucker.sqlite-mcp/error"
# The SDK's JSON-RPC code for a request that hit the client's timeout.
_REQUEST_TIMEOUT = -32001

__all__ = [
    "Client",
    "Code",
    "Database",
    "Description",
    "Result",
    "SqliteMcpError",
    "NotRunningError",
    "NotAuthorizedError",
    "ToolError",
    "default_socket",
]


def default_socket() -> str:
    """The socket path in the example configuration."""
    return os.path.expanduser("~/.local/state/sqlite-mcp/sqlite-mcp.sock")


class SqliteMcpError(Exception):
    """Base class for this module's errors."""


class NotRunningError(SqliteMcpError):
    """Nothing is listening on the socket."""


class NotAuthorizedError(SqliteMcpError):
    """The server matched this process to no caller."""


class Code(StrEnum):
    """Stable tool error codes. New ones may be added, so ToolError.code may
    also be a plain str; treat an unknown one like INTERNAL."""

    UNKNOWN_DATABASE = "unknown_database"
    UNKNOWN_TABLE = "unknown_table"
    DENIED = "denied"
    SQL_ERROR = "sql_error"
    TIMEOUT = "timeout"
    UNAVAILABLE = "unavailable"
    INVALID_ARGUMENT = "invalid_argument"
    INTERNAL = "internal"


class ToolError(SqliteMcpError):
    """A tool call that ran and failed."""

    def __init__(self, code: str, message: str) -> None:
        super().__init__(f"{code}: {message}")
        try:
            self.code: Code | str = Code(code)
        except ValueError:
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


class Column(TypedDict):
    name: str
    type: NotRequired[str]
    not_null: NotRequired[bool]
    default: NotRequired[str]
    primary_key: NotRequired[int]


class Index(TypedDict):
    name: str
    unique: NotRequired[bool]
    columns: list[str]


# "from" is a keyword, so this one uses the functional form.
ForeignKey = TypedDict("ForeignKey", {"from": str, "table": str, "to": NotRequired[str]})


class Object(TypedDict):
    type: str
    name: str
    sql: NotRequired[str]
    rows: NotRequired[int]


class Table(Object):
    columns: list[Column]
    indexes: NotRequired[list[Index]]
    foreign_keys: NotRequired[list[ForeignKey]]


class Description(TypedDict):
    """The JSON describe returns. The server may add keys."""

    db: str
    notes: NotRequired[str]
    objects: NotRequired[list[Object]]
    table: NotRequired[Table]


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
    may run concurrently. timeout bounds each call, in seconds."""

    def __init__(self, socket: str | None = None, *, timeout: float = 30.0) -> None:
        self.socket = socket or default_socket()
        self._http = _Transport(uds=self.socket)

        # FastMCP passes more keywords (follow_redirects) than its declared
        # factory type lists, so take them all.
        def factory(**kwargs: Any) -> httpx2.AsyncClient:
            return httpx2.AsyncClient(transport=self._http, **kwargs)

        # The host is ignored; every request goes to the socket.
        transport = StreamableHttpTransport(
            "http://sqlite-mcp/mcp",
            httpx_client_factory=factory,  # type: ignore[arg-type]
        )
        self._mcp = MCPClient(transport, timeout=timeout)

    async def __aenter__(self) -> Self:
        self._http.forbidden = False
        try:
            await self._mcp.__aenter__()  # type: ignore[no-untyped-call]
        except Exception as e:
            if self._http.forbidden:
                raise NotAuthorizedError(f"{self.socket}: this process matches no caller") from e
            if _caused_by(e, (FileNotFoundError, ConnectionRefusedError)):
                raise NotRunningError(f"nothing is listening on {self.socket}") from e
            raise
        return self

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        await self._mcp.__aexit__(exc_type, exc, tb)  # type: ignore[no-untyped-call]

    async def list_databases(self) -> list[Database]:
        """The databases this caller can use."""
        out = await self._call("list_databases", {})
        return [Database.from_json(d) for d in out["databases"]]

    async def describe(self, db: str, table: str | None = None) -> Description:
        """A database's objects, or one table's columns, indexes and keys."""
        args = {"db": db} | ({"table": table} if table else {})
        return await self._call("describe", args)  # type: ignore[return-value]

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
        """Raises TimeoutError when the client's timeout passes first."""
        try:
            res = await self._mcp.call_tool(name, args, raise_on_error=False)
        except MCPError as e:
            if e.code == _REQUEST_TIMEOUT:
                raise TimeoutError(f"{name} timed out") from e
            raise
        if res.is_error:
            code = ((res.meta or {}).get(ERROR_META) or {}).get("code", Code.INTERNAL)
            text = " ".join(c.text for c in res.content if isinstance(c, TextContent)).strip()
            raise ToolError(code, text)
        if res.structured_content is None:
            raise SqliteMcpError(f"{name} returned no structured content")
        return res.structured_content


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
