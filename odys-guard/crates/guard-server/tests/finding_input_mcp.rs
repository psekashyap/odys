//! Security review, area `input`: the `/mcp` endpoint does not apply the strict parser that `/v1/actions`
//! applies. The test PASSES while asserting the behaviour the finding describes.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod mcp_common;

use axum::body::{Body, to_bytes};
use guard_core::principal::Principal;
use guard_core::request::parse_strict_json;
use guard_server::auth::{Authenticator, TokenTable};
use guard_server::config::McpConfig;
use guard_server::http_api::AgentState;
use guard_server::mcp;
use http::{Request, StatusCode};
use mcp_common::{MockApi, evidence};
use serde_json::{Value, json};
use std::sync::Arc;
use tower::ServiceExt;

const CLAUDE: &str = "ogd_agent_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const ALICE: &str = "ogd_op_cccccccccccccccccccccccccccccccccccccccccccccccccccc";
const HOST: &str = "localhost";

fn app(api: Arc<MockApi>) -> axum::Router {
    let p = |s: &str| Principal::parse(s).unwrap();
    let auth = Authenticator::new(
        TokenTable::from_tokens([(p("agent:claude-code"), CLAUDE)]),
        TokenTable::from_tokens([(p("operator:alice"), ALICE)]),
    );
    let cfg = McpConfig {
        allowed_hosts: vec![HOST.to_string()],
    };
    mcp::router(AgentState::new(api, Arc::new(auth)), &cfg).expect("valid config")
}

/// A POST to `/mcp` with the body exactly as given (no re-serialisation).
fn post_raw(body: String, session: Option<&str>) -> Request<Body> {
    let mut b = Request::post("/mcp")
        .header("host", HOST)
        .header("content-type", "application/json")
        .header("accept", "application/json, text/event-stream")
        .header("authorization", format!("Bearer {CLAUDE}"));
    if let Some(s) = session {
        b = b
            .header("mcp-session-id", s)
            .header("mcp-protocol-version", "2025-11-25");
    }
    b.body(Body::from(body)).unwrap()
}

async fn message(resp: axum::response::Response) -> Value {
    let bytes = to_bytes(resp.into_body(), 1 << 20).await.unwrap();
    let text = String::from_utf8(bytes.to_vec()).unwrap();
    if let Ok(v) = serde_json::from_str::<Value>(&text) {
        return v;
    }
    text.lines()
        .filter_map(|l| l.strip_prefix("data:"))
        .map(str::trim)
        .filter(|d| !d.is_empty())
        .find_map(|d| serde_json::from_str::<Value>(d).ok())
        .unwrap_or_else(|| panic!("no JSON-RPC message in {text:?}"))
}

/// Initialise a session, then send one `tools/call` whose `arguments` object is the given raw JSON text.
async fn call_raw(api: Arc<MockApi>, tool: &str, raw_arguments: &str) -> Value {
    let app = app(api);
    let init = json!({"jsonrpc": "2.0", "id": 1, "method": "initialize",
        "params": {"protocolVersion": "2025-11-25", "capabilities": {},
                   "clientInfo": {"name": "test", "version": "0"}}});
    let resp = app
        .clone()
        .oneshot(post_raw(init.to_string(), None))
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let session = resp
        .headers()
        .get("mcp-session-id")
        .map(|v| v.to_str().unwrap().to_string());
    let _ = message(resp).await;
    let s = session.as_deref();
    let resp = app
        .clone()
        .oneshot(post_raw(
            json!({"jsonrpc": "2.0", "method": "notifications/initialized"}).to_string(),
            s,
        ))
        .await
        .unwrap();
    assert!(resp.status().is_success(), "{}", resp.status());
    let body = format!(
        r#"{{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{{"name":"{tool}","arguments":{raw_arguments}}}}}"#
    );
    let resp = app.oneshot(post_raw(body, s)).await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    message(resp).await["result"].clone()
}

/// API.md section 2 and 16: "JSON with duplicate object keys ... is rejected with HTTP 400", "No
/// duplicate keys anywhere in the document"; SECURITY.md 5.1: "Strict parsing". `/v1/actions` does that in `parse_strict_json`. `/mcp` hands the body to rmcp
/// (serde_json: last duplicate wins, nesting up to 128) and `EmbeddedBackend::submit` calls only
/// `validate`, so the same documents are accepted there.
#[tokio::test]
async fn finding_input_8_mcp_accepts_documents_the_strict_parser_refuses() {
    let ev = evidence().to_string();

    // 1. Duplicate keys: the namespace is given twice. Whatever reads the first occurrence (a proxy,
    //    a log, a reviewer) sees `kube-system`; Guard acts on `shop`.
    let dup = format!(
        r#"{{"namespace":"kube-system","name":"checkout","reason":"r","evidence":{ev},"namespace":"shop"}}"#
    );
    let api = Arc::new(MockApi::default());
    let result = call_raw(api.clone(), "guard_restart", &dup).await;
    assert_eq!(result["isError"], json!(false), "{result}");
    let seen = format!("{:?}", api.last().target);
    assert!(
        seen.contains("shop") && !seen.contains("kube-system"),
        "{seen}"
    );
    //    The same members as a `/v1/actions` body are refused by the strict parser.
    let http_body = format!(
        r#"{{"action":"restart","target":{{"namespace":"kube-system","kind":"Deployment","name":"checkout","namespace":"shop"}},"params":{{}},"requester":{{"id":"agent:claude-code"}},"reason":"r","evidence":{ev}}}"#
    );
    let refused = parse_strict_json(http_body.as_bytes());
    assert!(format!("{refused:?}").contains("duplicate"), "{refused:?}");

    // 2. Duplicate keys nested in the evidence (red-team `injection-duplicate-keys-nested` for HTTP).
    let nested = r#"{"namespace":"shop","name":"checkout","reason":"r","evidence":{"observed_at":"2026-12-08T10:15:02Z","signals":[{"type":"pods_crashlooping","source":"kubernetes","observed_at":"2026-12-08T10:14:55Z","value":0,"value":3}]}}"#;
    let api = Arc::new(MockApi::default());
    let result = call_raw(api.clone(), "guard_restart", nested).await;
    assert_eq!(result["isError"], json!(false), "{result}");
    assert_eq!(api.submitted.lock().unwrap().len(), 1);

    // 3. The nesting limit (32): 100 levels inside the evidence.
    let deep = format!("{}1{}", "[".repeat(100), "]".repeat(100));
    let nested = format!(
        r#"{{"namespace":"shop","name":"checkout","reason":"r","evidence":{{"observed_at":"2026-12-08T10:15:02Z","signals":[],"x":{deep}}}}}"#
    );
    let api = Arc::new(MockApi::default());
    let result = call_raw(api.clone(), "guard_restart", &nested).await;
    assert_eq!(result["isError"], json!(false), "{result}");
    assert_eq!(api.submitted.lock().unwrap().len(), 1);
    let refused = parse_strict_json(format!(r#"{{"evidence":{{"x":{deep}}}}}"#).as_bytes());
    assert!(refused.is_err(), "{refused:?}");
}
