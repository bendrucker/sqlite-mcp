//! Runs against a real server from the repo root:
//!
//!     sh examples/clients/conformance.sh sh -c 'cd examples/clients/rust && cargo test'
//!
//! Without SQLITE_MCP_SOCKET only the connection tests run.

use serde::Deserialize;
use serde_json::json;
use sqlite_mcp_example_client::{Client, Code, Error};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

async fn client() -> Option<Client> {
    let socket = std::env::var_os("SQLITE_MCP_SOCKET")?;
    Some(Client::connect(socket).await.expect("connect"))
}

#[tokio::test]
async fn lists_only_the_callers_databases() {
    let Some(db) = client().await else { return };
    let names: Vec<_> = db
        .list_databases()
        .await
        .unwrap()
        .into_iter()
        .map(|d| d.name)
        .collect();
    assert_eq!(names, ["app"]);
}

#[tokio::test]
async fn queries_and_scans() {
    let Some(db) = client().await else { return };
    #[derive(Deserialize, Debug, PartialEq)]
    struct Item {
        id: i64,
        name: String,
    }
    let res = db
        .query("app", "SELECT id, name FROM item ORDER BY id", None)
        .await
        .unwrap();
    assert_eq!(res.row_count, 2);
    let items: Vec<Item> = res.scan().unwrap();
    assert_eq!(
        items[0],
        Item {
            id: 1,
            name: "Tubeless tire 700x28".into()
        }
    );
}

#[tokio::test]
async fn keeps_64_bit_integers() {
    let Some(db) = client().await else { return };
    let res = db
        .query("app", "SELECT 9007199254740993 AS n", None)
        .await
        .unwrap();
    assert_eq!(res.rows[0][0], json!(9007199254740993_i64));
}

#[tokio::test]
async fn runs_calls_concurrently() {
    let Some(db) = client().await else { return };
    let calls = (0..5).map(|i| {
        let db = db.clone();
        tokio::spawn(async move { db.query("app", &format!("SELECT {i} AS n"), None).await })
    });
    for (i, call) in calls.enumerate() {
        let res = call.await.unwrap().unwrap();
        assert_eq!(res.rows[0][0], json!(i));
    }
}

#[tokio::test]
async fn limits_rows() {
    let Some(db) = client().await else { return };
    let res = db
        .query("app", "SELECT id FROM item", Some(1))
        .await
        .unwrap();
    assert_eq!(res.rows.len(), 1);
    assert!(res.truncated);
}

#[tokio::test]
async fn describes_a_table() {
    let Some(db) = client().await else { return };
    let desc = db.describe("app", Some("item")).await.unwrap();
    assert_eq!(desc["table"]["columns"][0]["name"], "id");
}

#[tokio::test]
async fn returns_error_codes() {
    let Some(db) = client().await else { return };
    for (name, sql, want) in [
        ("hidden", "SELECT 1", Code::UnknownDatabase),
        ("app", "DELETE FROM item", Code::Denied),
        ("app", "SELEC 1", Code::SqlError),
    ] {
        match db.query(name, sql, None).await {
            Err(Error::Tool { code, .. }) => assert_eq!(code, want, "{sql}"),
            other => panic!("{sql}: {other:?}"),
        }
    }
    match db.describe("app", Some("nope")).await {
        Err(Error::Tool { code, .. }) => assert_eq!(code, Code::UnknownTable),
        other => panic!("{other:?}"),
    }
}

fn temp_dir() -> std::path::PathBuf {
    let dir = std::path::Path::new("/tmp").join(format!(
        "smc-rs-{}-{:?}",
        std::process::id(),
        std::thread::current().id()
    ));
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

#[tokio::test]
async fn not_running() {
    let dir = temp_dir();
    let err = Client::connect(dir.join("missing.sock"))
        .await
        .err()
        .expect("connect should fail");
    assert!(matches!(err, Error::NotRunning(_)), "{err:?}");
    std::fs::remove_dir_all(dir).unwrap();
}

#[tokio::test]
async fn not_authorized() {
    let dir = temp_dir();
    let path = dir.join("s.sock");
    let listener = tokio::net::UnixListener::bind(&path).unwrap();
    // What the server sends a peer it won't serve.
    tokio::spawn(async move {
        while let Ok((mut conn, _)) = listener.accept().await {
            let mut b = [0u8; 1];
            let _ = conn.read(&mut b).await;
            let _ = conn
                .write_all(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 9\r\nConnection: close\r\n\r\nforbidden")
                .await;
        }
    });
    let err = Client::connect(&path)
        .await
        .err()
        .expect("connect should fail");
    assert!(matches!(err, Error::NotAuthorized), "{err:?}");
    std::fs::remove_dir_all(dir).unwrap();
}
