//! Example client for a local sqlite-mcp server: [`rmcp`] on the server's Unix
//! socket, with typed results and errors on top. Copy it into a project; it is
//! not a published crate.
//!
//! ```no_run
//! # async fn run() -> Result<(), sqlite_mcp_example_client::Error> {
//! use sqlite_mcp_example_client::Client;
//!
//! #[derive(serde::Deserialize)]
//! struct Task {
//!     uuid: String,
//!     title: String,
//! }
//!
//! let socket = Client::default_socket().expect("HOME is set");
//! let db = Client::connect(socket).await?;
//! let res = db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10", None).await?;
//! let tasks: Vec<Task> = res.scan()?;
//! db.close().await;
//! # Ok(())
//! # }
//! ```
//!
//! The server identifies the calling process by its code signature, so a
//! program using this needs its own `[[callers]]` entry.

use std::{
    fmt, io,
    path::{Path, PathBuf},
    sync::Arc,
};

use rmcp::{
    RoleClient,
    model::{CallToolRequestParams, ClientConfig, Implementation, ProtocolVersion},
    service::{
        ClientInitializeError, ClientLifecycleMode, ClientServiceExt, RunningService, ServiceError,
    },
    transport::{
        StreamableHttpClientTransport,
        common::unix_socket::UnixSocketError,
        streamable_http_client::{StreamableHttpClientTransportConfig, StreamableHttpError},
    },
};
use serde::{
    Deserialize,
    de::{DeserializeOwned, value::MapDeserializer},
};
use serde_json::{Map, Value};

const ERROR_META: &str = "com.bendrucker.sqlite-mcp/error";

/// Why a call failed.
///
/// Each variant that wraps another error exposes it through
/// [`std::error::Error::source`], so the whole chain is kept.
#[derive(Debug, thiserror::Error)]
pub enum Error {
    /// The socket path is empty, not UTF-8, or starts with `@` (which rmcp
    /// would treat as a Linux abstract socket).
    #[error("invalid socket path {0:?}")]
    InvalidSocketPath(PathBuf),
    /// Nothing is listening on the socket.
    #[error("nothing is listening on the socket")]
    NotRunning(#[source] Box<ClientInitializeError>),
    /// The server matched this process to no caller.
    #[error("the server does not recognize this process as a caller")]
    NotAuthorized(#[source] Box<ClientInitializeError>),
    /// Opening the session failed for another reason.
    #[error("connecting: {0}")]
    Connect(#[source] Box<ClientInitializeError>),
    /// The tool ran and failed.
    #[error("{code}: {message}")]
    Tool { code: Code, message: String },
    /// A request failed in transit, or the session is closed.
    #[error(transparent)]
    Service(#[from] ServiceError),
    /// The result did not have the expected shape.
    #[error("decoding the result: {0}")]
    Decode(#[from] serde_json::Error),
}

/// A tool error code. Codes are only added, never repurposed; treat
/// [`Code::Other`] like [`Code::Internal`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Code {
    UnknownDatabase,
    UnknownTable,
    Denied,
    SqlError,
    Timeout,
    Unavailable,
    InvalidArgument,
    Internal,
    Other(String),
}

impl Code {
    fn parse(s: &str) -> Self {
        match s {
            "unknown_database" => Self::UnknownDatabase,
            "unknown_table" => Self::UnknownTable,
            "denied" => Self::Denied,
            "sql_error" => Self::SqlError,
            "timeout" => Self::Timeout,
            "unavailable" => Self::Unavailable,
            "invalid_argument" => Self::InvalidArgument,
            "internal" => Self::Internal,
            other => Self::Other(other.to_owned()),
        }
    }

    pub fn as_str(&self) -> &str {
        match self {
            Self::UnknownDatabase => "unknown_database",
            Self::UnknownTable => "unknown_table",
            Self::Denied => "denied",
            Self::SqlError => "sql_error",
            Self::Timeout => "timeout",
            Self::Unavailable => "unavailable",
            Self::InvalidArgument => "invalid_argument",
            Self::Internal => "internal",
            Self::Other(s) => s,
        }
    }
}

impl fmt::Display for Code {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// One entry from [`Client::list_databases`].
#[derive(Debug, Clone, Deserialize)]
pub struct Database {
    pub name: String,
    pub path: String,
    pub size_bytes: Option<u64>,
    pub snapshot_taken_at: Option<String>,
    pub snapshot_age_seconds: Option<f64>,
    /// Why the last snapshot failed. Queries use the previous one, if any.
    pub error: Option<String>,
    pub notes_summary: Option<String>,
}

/// The result of [`Client::describe`].
#[derive(Debug, Clone, Deserialize)]
pub struct Description {
    pub db: String,
    pub notes: Option<String>,
    #[serde(default)]
    pub objects: Vec<Object>,
    pub table: Option<Table>,
}

/// A table, view or index.
#[derive(Debug, Clone, Deserialize)]
pub struct Object {
    #[serde(rename = "type")]
    pub kind: String,
    pub name: String,
    pub sql: Option<String>,
    pub rows: Option<i64>,
}

/// One table or view in detail.
#[derive(Debug, Clone, Deserialize)]
pub struct Table {
    #[serde(flatten)]
    pub object: Object,
    pub columns: Vec<Column>,
    #[serde(default)]
    pub indexes: Vec<Index>,
    #[serde(default)]
    pub foreign_keys: Vec<ForeignKey>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Column {
    pub name: String,
    #[serde(rename = "type")]
    pub kind: Option<String>,
    #[serde(default)]
    pub not_null: bool,
    pub default: Option<String>,
    #[serde(default)]
    pub primary_key: u32,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Index {
    pub name: String,
    #[serde(default)]
    pub unique: bool,
    pub columns: Vec<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct ForeignKey {
    pub from: String,
    pub table: String,
    pub to: Option<String>,
}

/// The result of [`Client::query`]. Integers stay exact as `i64` or `u64`
/// inside each [`Value`].
#[derive(Debug, Clone, Deserialize)]
pub struct QueryResult {
    pub columns: Vec<String>,
    pub rows: Vec<Vec<Value>>,
    pub row_count: u64,
    #[serde(default)]
    pub truncated: bool,
    pub truncated_reason: Option<String>,
    #[serde(default)]
    pub snapshot_age_seconds: f64,
    /// Why the latest snapshot failed; the result came from an older one.
    pub snapshot_error: Option<String>,
}

impl QueryResult {
    /// Deserializes each row into `T`, matching columns to field names.
    pub fn scan<T: DeserializeOwned>(&self) -> Result<Vec<T>, serde_json::Error> {
        self.rows
            .iter()
            .enumerate()
            .map(|(i, row)| {
                if row.len() != self.columns.len() {
                    return Err(serde::de::Error::custom(format_args!(
                        "row {i} has {} values for {} columns",
                        row.len(),
                        self.columns.len()
                    )));
                }
                // Borrows each name and value instead of building a map.
                let pairs = self.columns.iter().map(String::as_str).zip(row);
                T::deserialize(MapDeserializer::new(pairs))
            })
            .collect()
    }
}

/// A session with one server. Clones share the session, and calls may run
/// concurrently. The session ends when the last clone is dropped or closed.
#[derive(Clone)]
pub struct Client {
    service: Arc<RunningService<RoleClient, ClientConfig>>,
}

impl fmt::Debug for Client {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Client").finish_non_exhaustive()
    }
}

impl Client {
    /// The socket path in the example configuration, if there is a home
    /// directory.
    pub fn default_socket() -> Option<PathBuf> {
        Some(std::env::home_dir()?.join(".local/state/sqlite-mcp/sqlite-mcp.sock"))
    }

    /// Opens a session with the server listening at `socket`.
    pub async fn connect(socket: impl AsRef<Path>) -> Result<Self, Error> {
        let path = socket.as_ref();
        let socket = path
            .to_str()
            .filter(|s| !s.is_empty() && !s.starts_with('@'))
            .ok_or_else(|| Error::InvalidSocketPath(path.to_owned()))?;
        // The host is ignored; every request goes to the socket.
        let config = StreamableHttpClientTransportConfig::with_uri("http://sqlite-mcp/mcp");
        let transport = StreamableHttpClientTransport::from_unix_socket_with_config(socket, config);
        let info = ClientConfig::new(
            Default::default(),
            Implementation::new("sqlite-mcp-rust-example", "0"),
        );
        let lifecycle = ClientLifecycleMode::Discover {
            preferred_versions: vec![ProtocolVersion::V_2026_07_28],
        };
        let service = info
            .serve_with_lifecycle(transport, lifecycle)
            .await
            .map_err(connect_error)?;
        Ok(Self {
            service: Arc::new(service),
        })
    }

    /// Drops this handle. If it was the last one, ends the session and waits
    /// for its background task to stop; otherwise the other clones keep
    /// working.
    pub async fn close(self) {
        if let Some(mut service) = Arc::into_inner(self.service) {
            let _ = service.close().await;
        }
    }

    /// The databases this caller can use.
    pub async fn list_databases(&self) -> Result<Vec<Database>, Error> {
        #[derive(Deserialize)]
        struct Out {
            databases: Vec<Database>,
        }
        let out: Out = self.call("list_databases", Map::new()).await?;
        Ok(out.databases)
    }

    /// A database's objects, or one table's columns, indexes and keys.
    pub async fn describe(&self, db: &str, table: Option<&str>) -> Result<Description, Error> {
        let mut args = Map::from_iter([("db".into(), db.into())]);
        if let Some(table) = table {
            args.insert("table".into(), table.into());
        }
        self.call("describe", args).await
    }

    /// Runs one read-only statement against a snapshot of `db`, stopping
    /// after `max_rows` rows if given.
    pub async fn query(
        &self,
        db: &str,
        sql: &str,
        max_rows: Option<u32>,
    ) -> Result<QueryResult, Error> {
        let mut args = Map::from_iter([("db".into(), db.into()), ("sql".into(), sql.into())]);
        if let Some(n) = max_rows {
            args.insert("max_rows".into(), n.into());
        }
        self.call("query", args).await
    }

    async fn call<T: DeserializeOwned>(
        &self,
        name: &'static str,
        args: Map<String, Value>,
    ) -> Result<T, Error> {
        let res = self
            .service
            .call_tool(CallToolRequestParams::new(name).with_arguments(args))
            .await?;
        if res.is_error == Some(true) {
            let code = res
                .meta
                .as_ref()
                .and_then(|m| m.get(ERROR_META))
                .and_then(|e| e.get("code"))
                .and_then(Value::as_str)
                .map_or(Code::Internal, Code::parse);
            let message = res
                .content
                .iter()
                .filter_map(|c| c.as_text())
                .map(|t| t.text.as_str())
                .collect();
            return Err(Error::Tool { code, message });
        }
        Ok(res.into_typed()?)
    }
}

fn connect_error(err: ClientInitializeError) -> Error {
    let inner = match &err {
        ClientInitializeError::TransportError { error, .. } => error
            .error
            .downcast_ref::<StreamableHttpError<UnixSocketError>>(),
        _ => None,
    };
    match inner {
        Some(StreamableHttpError::Client(UnixSocketError::Io(io)))
            if matches!(
                io.kind(),
                io::ErrorKind::NotFound | io::ErrorKind::ConnectionRefused
            ) =>
        {
            Error::NotRunning(Box::new(err))
        }
        // rmcp's Unix socket client reports this status only in its message.
        // `rmcp = "~3.15"` and the not_authorized test guard against a change.
        Some(StreamableHttpError::UnexpectedServerResponse(msg))
            if msg.starts_with("HTTP 403 ") =>
        {
            Error::NotAuthorized(Box::new(err))
        }
        _ => Error::Connect(Box::new(err)),
    }
}
