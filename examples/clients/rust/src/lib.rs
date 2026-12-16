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
//! let db = Client::connect(Client::default_socket()).await?;
//! let res = db.query("things", "SELECT uuid, title FROM TMTask LIMIT 10", None).await?;
//! let tasks: Vec<Task> = res.scan()?;
//! db.close().await;
//! # Ok(())
//! # }
//! ```
//!
//! The server identifies the calling process by its code signature, so a
//! program using this needs its own `[[callers]]` entry.

use std::{io, path::Path, sync::Arc};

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
use serde::{Deserialize, de::DeserializeOwned};
use serde_json::{Map, Value};

const ERROR_META: &str = "com.bendrucker.sqlite-mcp/error";

/// Why a call failed.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// Nothing is listening on the socket.
    #[error("nothing is listening on the socket")]
    NotRunning(#[source] io::Error),
    /// The server matched this process to no caller.
    #[error("the server does not recognize this process as a caller")]
    NotAuthorized,
    /// The tool ran and failed.
    #[error("{code}: {message}")]
    Tool { code: Code, message: String },
    /// The connection or protocol failed.
    #[error(transparent)]
    Transport(Box<dyn std::error::Error + Send + Sync>),
    /// The result did not have the expected shape.
    #[error("decoding the result: {0}")]
    Decode(#[from] serde_json::Error),
}

/// A tool error code. Codes are only added, never repurposed; treat
/// [`Code::Other`] like [`Code::Internal`].
#[derive(Debug, Clone, PartialEq, Eq)]
#[non_exhaustive]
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

impl std::fmt::Display for Code {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.as_str())
    }
}

/// One entry from [`Client::list_databases`].
#[derive(Debug, Clone, Deserialize)]
#[non_exhaustive]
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

/// The result of [`Client::query`].
#[derive(Debug, Clone, Deserialize)]
#[non_exhaustive]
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
            .map(|row| {
                let obj: Map<String, Value> = self
                    .columns
                    .iter()
                    .cloned()
                    .zip(row.iter().cloned())
                    .collect();
                serde_json::from_value(Value::Object(obj))
            })
            .collect()
    }
}

/// A session with one server. Clone it to share; calls may run concurrently.
#[derive(Clone)]
pub struct Client {
    service: Arc<RunningService<RoleClient, ClientConfig>>,
}

impl Client {
    /// The socket path in the example configuration.
    pub fn default_socket() -> std::path::PathBuf {
        let home = std::env::var_os("HOME").unwrap_or_default();
        Path::new(&home).join(".local/state/sqlite-mcp/sqlite-mcp.sock")
    }

    /// Opens a session with the server listening at `socket`.
    pub async fn connect(socket: impl AsRef<Path>) -> Result<Self, Error> {
        let socket = socket.as_ref().to_str().ok_or_else(|| {
            Error::NotRunning(io::Error::new(
                io::ErrorKind::InvalidInput,
                "socket path is not UTF-8",
            ))
        })?;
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

    /// Ends the session. Other clones stop working.
    pub async fn close(self) {
        self.service.cancellation_token().cancel();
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
    pub async fn describe(&self, db: &str, table: Option<&str>) -> Result<Value, Error> {
        let mut args = Map::from_iter([("db".into(), db.into())]);
        if let Some(table) = table {
            args.insert("table".into(), table.into());
        }
        self.call("describe", args).await
    }

    /// Runs one read-only statement against a snapshot of `db`.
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
            .await
            .map_err(|e: ServiceError| Error::Transport(Box::new(e)))?;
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
        let value = res.structured_content.ok_or_else(|| {
            Error::Decode(serde::de::Error::custom(
                "the result has no structured content",
            ))
        })?;
        Ok(serde_json::from_value(value)?)
    }
}

fn connect_error(err: ClientInitializeError) -> Error {
    let ClientInitializeError::TransportError { error, .. } = &err else {
        return Error::Transport(Box::new(err));
    };
    match error
        .error
        .downcast_ref::<StreamableHttpError<UnixSocketError>>()
    {
        Some(StreamableHttpError::Client(UnixSocketError::Io(io)))
            if matches!(
                io.kind(),
                io::ErrorKind::NotFound | io::ErrorKind::ConnectionRefused
            ) =>
        {
            Error::NotRunning(io::Error::new(io.kind(), io.to_string()))
        }
        // rmcp's Unix socket client reports a status only in this message.
        Some(StreamableHttpError::UnexpectedServerResponse(msg))
            if msg.starts_with("HTTP 403 ") =>
        {
            Error::NotAuthorized
        }
        _ => Error::Transport(Box::new(err)),
    }
}
