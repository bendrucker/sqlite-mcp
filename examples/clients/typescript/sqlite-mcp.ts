// Example client for a local sqlite-mcp server: the MCP TypeScript SDK on the
// server's Unix socket, with typed results and errors on top. Copy it into a
// project; it is not a published package.
//
//   const db = await connect();
//   try {
//     const res = await db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10");
//   } finally {
//     await db.close(); // or `await using db = ...` on Node 24+ and Bun
//   }
//
// Calls take an AbortSignal. An abort rejects with the SDK's SdkError, not a
// DOMException named AbortError.
//
// The server checks the calling process's code signature, and a script is
// checked as its runtime, so compile it (`bun build --compile`) and sign it
// before giving it its own [[callers]] entry.

import { Client, SdkHttpError, StreamableHTTPClientTransport, type CallToolResult, type FetchLike } from "@modelcontextprotocol/client";
import { isInteger, isSafeNumber, parse } from "lossless-json";
import { homedir } from "node:os";
import { join } from "node:path";
import { Agent, fetch as undiciFetch } from "undici";

// The sessionless revision the server speaks. Pinning skips the SDK's legacy
// initialize handshake, which the server doesn't need.
const PROTOCOL_VERSION = "2026-07-28";
const ERROR_META = "com.bendrucker.sqlite-mcp/error";

/**
 * A value in a row. Integers beyond Number.MAX_SAFE_INTEGER are bigint, so one
 * column can mix number and bigint, and JSON.stringify throws on a bigint.
 */
export type Value = string | number | bigint | boolean | null | { blob_bytes: number; content_type: string };

export interface Database {
  name: string;
  path: string;
  size_bytes?: number;
  snapshot_taken_at?: string;
  snapshot_age_seconds?: number;
  /** Why the last snapshot failed. Queries use the previous one, if any. */
  error?: string;
  notes_summary?: string;
}

export interface Result {
  columns: string[];
  rows: Value[][];
  row_count: number;
  truncated?: boolean;
  truncated_reason?: string;
  snapshot_age_seconds: number;
  snapshot_error?: string;
}

export interface CallOptions {
  signal?: AbortSignal;
}

export interface Column {
  name: string;
  type?: string;
  not_null?: boolean;
  default?: string;
  primary_key?: number;
}

export interface DbObject {
  type: string;
  name: string;
  sql?: string;
  rows?: number;
}

export interface Table extends DbObject {
  columns: Column[];
  indexes?: { name: string; unique?: boolean; columns: string[] }[];
  foreign_keys?: { from: string; table: string; to?: string }[];
}

/** The result of describe. The server may add fields. */
export interface Description {
  db: string;
  notes?: string;
  objects?: DbObject[];
  table?: Table;
}

/** Codes are only added, never repurposed; treat an unknown one like "internal". */
export type Code =
  | "unknown_database"
  | "unknown_table"
  | "denied"
  | "sql_error"
  | "timeout"
  | "unavailable"
  | "invalid_argument"
  | "internal"
  | (string & {});

/** A failed tool call. */
export class SqliteMcpError extends Error {
  override name = "SqliteMcpError";
  readonly code: Code;
  constructor(code: Code, message: string) {
    super(`${code}: ${message}`);
    this.code = code;
  }
}

/** Nothing is listening on the socket. */
export class NotRunningError extends Error {
  override name = "NotRunningError";
}

/** The server matched this process to no caller. */
export class NotAuthorizedError extends Error {
  override name = "NotAuthorizedError";
}

/** The socket path in the example configuration. */
export function defaultSocket(): string {
  return join(homedir(), ".local", "state", "sqlite-mcp", "sqlite-mcp.sock");
}

/** Each row as an object keyed by column name. */
export function rowObjects(result: Result): Record<string, Value>[] {
  return result.rows.map((row) => Object.fromEntries(result.columns.map((c, i) => [c, row[i]!])));
}

/** Opens a session with the server listening at socket. */
export async function connect(socket = defaultSocket()): Promise<SqliteMcp> {
  const { fetch, close } = socketFetch(socket);
  // The host is ignored; every request goes to the socket.
  const transport = new StreamableHTTPClientTransport(new URL("http://sqlite-mcp/mcp"), { fetch });
  const client = new Client(
    { name: "sqlite-mcp-typescript-example", version: "0" },
    { versionNegotiation: { mode: { pin: PROTOCOL_VERSION } } },
  );
  try {
    await client.connect(transport);
  } catch (err) {
    await close();
    throw connectError(socket, err);
  }
  return new SqliteMcp(client, close);
}

/** A session with one server. Calls may run concurrently. */
export class SqliteMcp implements AsyncDisposable {
  readonly #client: Client;
  readonly #closeSocket: () => Promise<void>;
  #closed?: Promise<void>;

  constructor(client: Client, closeSocket: () => Promise<void>) {
    this.#client = client;
    this.#closeSocket = closeSocket;
  }

  /** The databases this caller can use. */
  async listDatabases(opts: CallOptions = {}): Promise<Database[]> {
    return ((await this.#call("list_databases", {}, opts.signal)) as { databases: Database[] }).databases;
  }

  /** A database's objects, or one table's columns, indexes and keys. */
  async describe(db: string, opts: CallOptions & { table?: string } = {}): Promise<Description> {
    const args = opts.table ? { db, table: opts.table } : { db };
    return (await this.#call("describe", args, opts.signal)) as Description;
  }

  /** Runs one read-only statement against a snapshot of db. */
  async query(db: string, sql: string, opts: CallOptions & { maxRows?: number } = {}): Promise<Result> {
    const args = opts.maxRows === undefined ? { db, sql } : { db, sql, max_rows: opts.maxRows };
    return (await this.#call("query", args, opts.signal)) as Result;
  }

  /** Ends the session. Safe to call more than once. */
  close(): Promise<void> {
    this.#closed ??= (async () => {
      try {
        await this.#client.close();
      } finally {
        await this.#closeSocket();
      }
    })();
    return this.#closed;
  }

  [Symbol.asyncDispose](): Promise<void> {
    return this.close();
  }

  async #call(name: string, args: Record<string, unknown>, signal?: AbortSignal): Promise<unknown> {
    const res = (await this.#client.callTool({ name, arguments: args }, { signal })) as CallToolResult;
    const text = res.content.flatMap((c) => (c.type === "text" ? [c.text] : [])).join("");
    if (res.isError) {
      const meta = res._meta?.[ERROR_META] as { code?: string } | undefined;
      throw new SqliteMcpError(meta?.code ?? "internal", text);
    }
    // structuredContent went through JSON.parse; the text keeps 64-bit integers.
    if (text) return parse(text, null, (n) => (isInteger(n) && !isSafeNumber(n) ? BigInt(n) : Number(n)));
    if (res.structuredContent) return res.structuredContent;
    throw new Error(`${name} returned no content`);
  }
}

function socketFetch(socket: string): { fetch: FetchLike; close: () => Promise<void> } {
  if (process.versions.bun) {
    // Bun's fetch dials a socket itself.
    const bunInit = (init?: RequestInit) => ({ ...init, unix: socket }) as RequestInit;
    return { fetch: (url, init) => fetch(url, bunInit(init)), close: async () => {} };
  }
  const dispatcher = new Agent({ connect: { socketPath: socket } });
  return {
    fetch: (url, init) => undiciFetch(url, { ...init, dispatcher } as Parameters<typeof undiciFetch>[1]) as unknown as Promise<Response>,
    close: () => dispatcher.close(),
  };
}

function connectError(socket: string, err: unknown): unknown {
  if (err instanceof SdkHttpError && err.status === 403) {
    return new NotAuthorizedError(`${socket}: this process matches no caller`, { cause: err });
  }
  for (let e: unknown = err; e instanceof Error; e = e.cause) {
    const code = (e as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ECONNREFUSED") {
      return new NotRunningError(`nothing is listening on ${socket}`, { cause: err });
    }
  }
  return err;
}
