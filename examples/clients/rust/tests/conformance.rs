//! Tests marked `#[ignore]` need a real server. Run them from the repo root:
//!
//!     sh examples/clients/conformance.sh sh -c 'cd examples/clients/rust && cargo test -- --include-ignored'

use serde::Deserialize;
use serde_json::json;
use sqlite_mcp_example_client::{Client, Code, Error};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

async fn client() -> Client {
    let socket = std::env::var_os("SQLITE_MCP_SOCKET").expect("SQLITE_MCP_SOCKET is set");
    Client::connect(socket).await.expect("connect")
}

#[tokio::test]
#[ignore = "needs a server; see the module docs"]
async fn lists_only_the_callers_databases() {
    let db = client().await;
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
#[ignore = "needs a server; see the module docs"]
async fn queries_and_scans() {
    let db = client().await;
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
#[ignore = "needs a server; see the module docs"]
async fn keeps_64_bit_integers() {
    let db = client().await;
    let res = db
        .query("app", "SELECT 9007199254740993 AS n", None)
        .await
        .unwrap();
    assert_eq!(res.rows[0][0], json!(9007199254740993_i64));
}

#[tokio::test]
#[ignore = "needs a server; see the module docs"]
async fn runs_calls_concurrently() {
    let db = client().await;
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
#[ignore = "needs a server; see the module docs"]
async fn limits_rows() {
    let db = client().await;
    let res = db
        .query("app", "SELECT id FROM item", Some(1))
        .await
        .unwrap();
    assert_eq!(res.rows.len(), 1);
    assert!(res.truncated);
}

#[tokio::test]
#[ignore = "needs a server; see the module docs"]
async fn describes_a_table() {
    let db = client().await;
    let desc = db.describe("app", Some("item")).await.unwrap();
    let table = desc.table.expect("table");
    assert_eq!(table.object.name, "item");
    assert_eq!(table.columns[0].name, "id");
}

#[tokio::test]
#[ignore = "needs a server; see the module docs"]
async fn returns_error_codes() {
    let db = client().await;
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

#[tokio::test]
async fn not_running() {
    let dir = tempfile::tempdir_in("/tmp").unwrap();
    let err = Client::connect(dir.path().join("missing.sock"))
        .await
        .expect_err("connect should fail");
    assert!(matches!(err, Error::NotRunning(_)), "{err:?}");
}

#[tokio::test]
async fn not_authorized() {
    let dir = tempfile::tempdir_in("/tmp").unwrap();
    let path = dir.path().join("s.sock");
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
        .expect_err("connect should fail");
    assert!(matches!(err, Error::NotAuthorized(_)), "{err:?}");
}

#[tokio::test]
async fn rejects_invalid_socket_paths() {
    for path in ["", "@abstract"] {
        let err = Client::connect(path)
            .await
            .expect_err("connect should fail");
        assert!(
            matches!(err, Error::InvalidSocketPath(_)),
            "{path:?}: {err:?}"
        );
    }
}

#[test]
fn scan_rejects_short_rows() {
    let res: sqlite_mcp_example_client::QueryResult = serde_json::from_value(json!({
        "columns": ["a", "b"],
        "rows": [[1]],
        "row_count": 1,
    }))
    .unwrap();
    #[derive(Deserialize, Debug)]
    #[allow(dead_code)]
    struct Row {
        a: i64,
        b: Option<i64>,
    }
    assert!(res.scan::<Row>().is_err());
}
