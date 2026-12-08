//! The streamable-HTTP `/mcp` endpoint behind the agent listener's middleware: bearer authentication,
//! credential class and readiness shared with `/v1/*`, the caller taken from the token, and the Host
//! and Origin checks against DNS rebinding.

#![allow(clippy::unwrap_used)]

mod mcp_common;

use axum::body::{Body, to_bytes};
use guard_core::principal::Principal;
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
const ODYS: &str = "ogd_agent_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const ALICE: &str = "ogd_op_cccccccccccccccccccccccccccccccccccccccccccccccccccc";

fn cfg(hosts: &[&str]) -> McpConfig {
    McpConfig {
        allowed_hosts: hosts.iter().map(|s| s.to_string()).collect(),
    }
}

fn state(api: Arc<MockApi>) -> AgentState {
    let p = |s: &str| Principal::parse(s).unwrap();
    let auth = Authenticator::new(
        TokenTable::from_tokens([(p("agent:claude-code"), CLAUDE), (p("agent:odys"), ODYS)]),
        TokenTable::from_tokens([(p("operator:alice"), ALICE)]),
    );
    AgentState::new(api, Arc::new(auth))
}

fn app(api: Arc<MockApi>, hosts: &[&str]) -> axum::Router {
    mcp::router(state(api), &cfg(hosts)).expect("valid config")
}

fn post(host: &str, token: Option<&str>, body: Value, session: Option<&str>) -> Request<Body> {
    let mut b = Request::post("/mcp")
        .header("host", host)
        .header("content-type", "application/json")
        .header("accept", "application/json, text/event-stream");
    if let Some(t) = token {
        b = b.header("authorization", format!("Bearer {t}"));
    }
    if let Some(s) = session {
        b = b
            .header("mcp-session-id", s)
            .header("mcp-protocol-version", "2025-11-25");
    }
    b.body(Body::from(body.to_string())).unwrap()
}

fn initialize() -> Value {
    json!({"jsonrpc": "2.0", "id": 1, "method": "initialize",
           "params": {"protocolVersion": "2025-11-25", "capabilities": {},
                      "clientInfo": {"name": "test", "version": "0"}}})
}

/// The JSON-RPC message of a response, whether it came as JSON or as one SSE event.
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

/// Initialise a session and call one tool; returns the tool result.
async fn call_tool(app: axum::Router, host: &str, token: &str, tool: &str, args: Value) -> Value {
    let t = Some(token);
    let resp = app
        .clone()
        .oneshot(post(host, t, initialize(), None))
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let session = resp
        .headers()
        .get("mcp-session-id")
        .map(|v| v.to_str().unwrap().to_string());
    let init = message(resp).await;
    assert_eq!(init["result"]["serverInfo"]["name"], json!("odys-guard"));
    let s = session.as_deref();
    let resp = app
        .clone()
        .oneshot(post(
            host,
            t,
            json!({"jsonrpc": "2.0", "method": "notifications/initialized"}),
            s,
        ))
        .await
        .unwrap();
    assert!(resp.status().is_success(), "{}", resp.status());
    let resp = app
        .oneshot(post(
            host,
            t,
            json!({"jsonrpc": "2.0", "id": 2, "method": "tools/call",
                   "params": {"name": tool, "arguments": args}}),
            s,
        ))
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    message(resp).await["result"].clone()
}

fn restart_args() -> Value {
    json!({"namespace": "shop", "name": "checkout", "reason": "r", "evidence": evidence()})
}

#[tokio::test]
async fn caller_comes_from_the_token() {
    let api = Arc::new(MockApi::default());
    let result = call_tool(
        app(api.clone(), &["localhost"]),
        "localhost",
        CLAUDE,
        "guard_restart",
        restart_args(),
    )
    .await;
    assert_eq!(result["isError"], json!(false), "{result}");
    assert_eq!(
        result["structuredContent"]["requester"]["id"],
        json!("agent:claude-code")
    );
    assert_eq!(api.last().principal.to_string(), "agent:claude-code");
}

#[tokio::test]
async fn configured_service_name_is_accepted() {
    let api = Arc::new(MockApi::default());
    let host = "odys-guard.odys-guard.svc";
    let result = call_tool(
        app(api.clone(), &[host]),
        host,
        ODYS,
        "guard_list_pending",
        json!({}),
    )
    .await;
    assert_eq!(result["isError"], json!(false), "{result}");
    assert_eq!(api.last().principal.to_string(), "agent:odys");
}

#[tokio::test]
async fn missing_unknown_or_operator_token_is_refused_before_mcp() {
    let api = Arc::new(MockApi::default());
    let app = app(api.clone(), &["localhost"]);
    for (token, status) in [
        (None, StatusCode::UNAUTHORIZED),
        (Some("ogd_agent_zzzz"), StatusCode::UNAUTHORIZED),
        (Some(ALICE), StatusCode::FORBIDDEN),
    ] {
        let resp = app
            .clone()
            .oneshot(post("localhost", token, initialize(), None))
            .await
            .unwrap();
        assert_eq!(resp.status(), status, "{token:?}");
    }
    assert!(api.submitted.lock().unwrap().is_empty());
}

#[tokio::test]
async fn not_ready_answers_503() {
    let api = Arc::new(MockApi::default());
    *api.not_ready.lock().unwrap() = Some("recovery mode".into());
    let resp = app(api.clone(), &["localhost"])
        .oneshot(post("localhost", Some(ODYS), initialize(), None))
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
}

#[tokio::test]
async fn foreign_host_is_refused() {
    let api = Arc::new(MockApi::default());
    let app = app(api.clone(), &["localhost", "127.0.0.1"]);
    for host in [
        "evil.example",
        "localhost.evil.example",
        "127.0.0.2",
        "odys-guard.odys-guard.svc",
    ] {
        let resp = app
            .clone()
            .oneshot(post(host, Some(ODYS), initialize(), None))
            .await
            .unwrap();
        assert!(resp.status().is_client_error(), "{host}: {}", resp.status());
    }
    assert!(api.submitted.lock().unwrap().is_empty());
}

#[tokio::test]
async fn any_origin_header_is_refused() {
    let api = Arc::new(MockApi::default());
    let app = app(api.clone(), &["localhost"]);
    for origin in ["http://evil.example", "http://localhost", "null"] {
        let mut req = post("localhost", Some(ODYS), initialize(), None);
        req.headers_mut().insert("origin", origin.parse().unwrap());
        let resp = app.clone().oneshot(req).await.unwrap();
        assert!(
            resp.status().is_client_error(),
            "{origin}: {}",
            resp.status()
        );
    }
}

#[tokio::test]
async fn oversized_body_is_refused() {
    let api = Arc::new(MockApi::default());
    let app = app(api.clone(), &["localhost"]);
    let mut big = initialize();
    big["params"]["padding"] = json!("x".repeat(80 * 1024));
    let resp = app
        .oneshot(post("localhost", Some(ODYS), big, None))
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::PAYLOAD_TOO_LARGE);
}

#[test]
fn empty_allowed_hosts_is_a_configuration_error() {
    let api = Arc::new(MockApi::default());
    assert!(mcp::router(state(api.clone()), &cfg(&[])).is_err());
    assert!(mcp::router(state(api), &cfg(&["localhost", " "])).is_err());
}
