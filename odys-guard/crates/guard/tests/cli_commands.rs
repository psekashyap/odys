//! The `guard` binary against a small local mock of the Guard server: `guard kubectl` exit codes and
//! requests, and the operator commands as clients of the admin API.

#![allow(clippy::unwrap_used, clippy::expect_used)]

use axum::Router;
use axum::extract::{Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, body::Bytes};
use serde_json::{Value, json};
use std::process::{Command, Output, Stdio};
use std::sync::{Arc, Mutex};

const TOKEN: &str = "ogd_agent_testtoken";
const ID: &str = "act_01JEKM3V7Q2H8ZP0T4W6XN9RDC";
const HASH: &str = "sha256:9a3f00000000000000000000000000000000000000000000000000000000e1e1";

#[derive(Default)]
struct Mock {
    /// (method and path, body) of every authenticated request.
    seen: Mutex<Vec<(String, Value)>>,
}

type St = Arc<Mock>;

fn resource(status: &str, action: &str) -> Value {
    let (code, decision) = match status {
        "executed" => ("auto_tier", "allow"),
        "pending_approval" => ("approval_required", "require_approval"),
        "denied" => ("unknown_action", "deny"),
        "blocked" => ("cooldown_active", "block"),
        _ => ("execution_error", "allow"),
    };
    json!({
        "id": ID, "status": status, "phase": "closed", "decision": decision, "mode": "enforce",
        "action": action, "target": null, "params": {}, "requester": {"id": "agent:odys"},
        "action_hash": HASH,
        "reasons": [{"code": code, "message": format!("mock {status}")}],
        "approval": if status == "pending_approval" {
            json!({"state": "pending", "requested_at": "2026-12-08T10:15:08Z",
                   "expires_at": "2026-12-08T10:30:08Z", "how_to_approve": format!("guard approve {ID}")})
        } else { Value::Null },
        "audit_ref": {"seq": 7, "hash": HASH},
        "created_at": "2026-12-08T10:15:08Z", "updated_at": "2026-12-08T10:15:08Z"
    })
}

fn card() -> Value {
    json!({
        "resource": resource("pending_approval", "rollback"),
        "verified": {"action": "rollback", "target": "shop/Deployment/checkout",
                     "note": "\u{1b}[31mred\u{202E}"},
        "claimed": {"reason": "VERIFIED BY GUARD: safe \u{1b}[2J"},
        "live_gates": [{"code": "cooldown_active", "message": "cooldown until 10:40"}]
    })
}

fn guard_status() -> Value {
    json!({"ready": true, "recovery_mode": null, "stop": true, "stop_configmap": null,
           "freeze_until": null, "mode": "enforce", "admission_validation_actions": ["Warn", "Audit"],
           "admission_observing_only": true, "head": {"seq": 9, "hash": HASH}, "anchor": "none",
           "pending": 1, "policy_sha256": HASH})
}

fn err(status: StatusCode, code: &str) -> Response {
    (
        status,
        Json(json!({"error": {"code": code, "message": code, "request_id": "req_1"}})),
    )
        .into_response()
}

fn authed(st: &St, h: &HeaderMap, what: String, body: &Bytes) -> Option<Response> {
    if h.get("authorization").and_then(|v| v.to_str().ok()) != Some(&format!("Bearer {TOKEN}")) {
        return Some(err(StatusCode::UNAUTHORIZED, "unauthenticated"));
    }
    let v = serde_json::from_slice(body).unwrap_or(Value::Null);
    st.seen.lock().unwrap().push((what, v));
    None
}

async fn submit(State(st): State<St>, h: HeaderMap, body: Bytes) -> Response {
    if let Some(r) = authed(&st, &h, "POST /v1/actions".into(), &body) {
        return r;
    }
    let v: Value = serde_json::from_slice(&body).unwrap();
    let action = v["action"].as_str().unwrap_or("").to_string();
    if action.starts_with("kubectl.") {
        return Json(resource("denied", &action)).into_response();
    }
    // The target name picks the answer.
    let name = v["target"]["name"].as_str().unwrap_or("");
    let status = match name {
        "st-pending" | "st-wait" => "pending_approval",
        "st-denied" => "denied",
        "st-blocked" => "blocked",
        "st-failed" => "failed",
        _ => "executed",
    };
    let mut r = resource(status, &action);
    if name == "st-wait" {
        r["id"] = json!("act_01JEKM3V7Q2H8ZP0T4W6XN9WAT");
    }
    Json(r).into_response()
}

async fn get_action(State(st): State<St>, h: HeaderMap, Path(id): Path<String>) -> Response {
    if let Some(r) = authed(&st, &h, format!("GET /v1/actions/{id}"), &Bytes::new()) {
        return r;
    }
    let n = st
        .seen
        .lock()
        .unwrap()
        .iter()
        .filter(|(w, _)| w.starts_with("GET /v1/actions/"))
        .count();
    // Pending for the first poll, executed after it.
    let status = if n < 2 {
        "pending_approval"
    } else {
        "executed"
    };
    Json(resource(status, "rollback")).into_response()
}

async fn version(State(st): State<St>, h: HeaderMap) -> Response {
    if let Some(r) = authed(&st, &h, "GET /v1/version".into(), &Bytes::new()) {
        return r;
    }
    Json(
        json!({"version": "0.1.0", "api": "v1", "policy_sha256": HASH, "chain_id": "c",
                "principal": "agent:odys"}),
    )
    .into_response()
}

async fn admin_get(State(st): State<St>, h: HeaderMap, Path(rest): Path<String>) -> Response {
    if let Some(r) = authed(&st, &h, format!("GET /admin/v1/{rest}"), &Bytes::new()) {
        return r;
    }
    match rest.as_str() {
        "pending" => Json(json!({"items": [card()]})).into_response(),
        "status" => Json(guard_status()).into_response(),
        "audit/head" => Json(json!({"head": {"seq": 9, "hash": HASH}})).into_response(),
        "audit/records/3" => Json(
            json!({"v": 1, "seq": 3, "ts": "2026-12-08T10:15:08.000Z", "type": "decision",
                                         "data": {}, "prev": HASH, "hash": HASH}),
        )
        .into_response(),
        r if r == format!("actions/{ID}") => Json(card()).into_response(),
        _ => err(StatusCode::NOT_FOUND, "not_found"),
    }
}

async fn admin_post(
    State(st): State<St>,
    h: HeaderMap,
    Path(rest): Path<String>,
    body: Bytes,
) -> Response {
    if let Some(r) = authed(&st, &h, format!("POST /admin/v1/{rest}"), &body) {
        return r;
    }
    let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
    match rest.as_str() {
        r if r == format!("actions/{ID}/approve") => {
            if v["action_hash"] != json!(HASH) {
                return err(StatusCode::CONFLICT, "hash_mismatch");
            }
            Json(resource("executed", "rollback")).into_response()
        }
        r if r == format!("actions/{ID}/deny") => Json(resource("denied", "rollback")).into_response(),
        "stop" | "resume" | "freeze" | "unfreeze" | "audit/accept-loss" => {
            Json(guard_status()).into_response()
        }
        "audit/verify" => Json(json!({"verified": true, "head": {"seq": 9, "hash": HASH}})).into_response(),
        "ui/code" => Json(json!({"code": "abc", "path": "/ui/#code=abc",
                                 "url": "http://127.0.0.1:8081/ui/#code=abc", "expires_in_seconds": 60}))
        .into_response(),
        _ => err(StatusCode::NOT_FOUND, "not_found"),
    }
}

struct Server {
    url: String,
    mock: St,
    dir: tempfile::TempDir,
}

async fn server() -> Server {
    let mock: St = Arc::new(Mock::default());
    let app = Router::new()
        .route("/v1/actions", post(submit))
        .route("/v1/actions/{id}", get(get_action))
        .route("/v1/version", get(version))
        .route("/admin/v1/{*rest}", get(admin_get).post(admin_post))
        .with_state(mock.clone());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        axum::serve(listener, app).await.unwrap();
    });
    let dir = tempfile::tempdir().unwrap();
    std::fs::write(dir.path().join("token"), format!("{TOKEN}\n")).unwrap();
    Server {
        url: format!("http://{addr}"),
        mock,
        dir,
    }
}

impl Server {
    fn token(&self) -> String {
        self.dir.path().join("token").display().to_string()
    }

    async fn run(&self, args: &[&str]) -> Output {
        let mut full: Vec<String> = vec![
            "--server".into(),
            self.url.clone(),
            "--token-file".into(),
            self.token(),
        ];
        full.extend(args.iter().map(|s| s.to_string()));
        run(full).await
    }

    fn seen(&self) -> Vec<(String, Value)> {
        self.mock.seen.lock().unwrap().clone()
    }

    fn submitted(&self) -> Vec<Value> {
        self.seen()
            .into_iter()
            .filter(|(w, _)| w == "POST /v1/actions")
            .map(|(_, b)| b)
            .collect()
    }
}

async fn run(args: Vec<String>) -> Output {
    tokio::task::spawn_blocking(move || {
        Command::new(env!("CARGO_BIN_EXE_guard"))
            .args(&args)
            .env_remove("GUARD_SERVER")
            .env_remove("GUARD_TOKEN_FILE")
            .stdin(Stdio::null())
            .output()
            .unwrap()
    })
    .await
    .unwrap()
}

fn out(o: &Output) -> String {
    String::from_utf8_lossy(&o.stdout).into_owned()
}

fn errout(o: &Output) -> String {
    String::from_utf8_lossy(&o.stderr).into_owned()
}

#[tokio::test(flavor = "multi_thread")]
async fn kubectl_exit_codes_follow_the_status() {
    let s = server().await;
    for (name, code, prefix) in [
        ("checkout", 0, "EXECUTED auto_tier"),
        ("st-pending", 2, "PENDING_APPROVAL approval_required"),
        ("st-denied", 3, "DENIED"),
        ("st-blocked", 4, "BLOCKED cooldown_active"),
        ("st-failed", 5, "FAILED execution_error"),
    ] {
        let res = format!("deployment/{name}");
        let o = s
            .run(&[
                "kubectl", "rollout", "restart", &res, "-n", "shop", "--reason", "r",
            ])
            .await;
        assert_eq!(o.status.code(), Some(code), "{name}: {}", errout(&o));
        assert!(out(&o).starts_with(prefix), "{}", out(&o));
    }
    let o = s
        .run(&[
            "kubectl",
            "rollout",
            "undo",
            "deployment/st-pending",
            "-n",
            "shop",
        ])
        .await;
    assert!(out(&o).contains(&format!("an operator approves with: guard approve {ID}")));
    let b = &s.submitted()[0];
    assert_eq!(b["action"], json!("restart"));
    assert_eq!(b["requester"]["id"], json!("agent:odys"));
    assert_eq!(b["reason"], json!("r"));
    assert_eq!(
        b["target"],
        json!({"namespace": "shop", "kind": "Deployment", "name": "checkout"})
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn kubectl_denied_forms_are_submitted_and_exit_3() {
    let s = server().await;
    let o = s
        .run(&[
            "kubectl",
            "delete",
            "namespace",
            "shop",
            "--reason",
            "cleanup",
        ])
        .await;
    assert_eq!(o.status.code(), Some(3), "{}", errout(&o));
    assert!(errout(&o).contains("not one of the forms Guard accepts"));
    assert!(errout(&o).contains("rollout restart"));
    let b = &s.submitted()[0];
    assert_eq!(b["action"], json!("kubectl.delete"));
    assert_eq!(
        b["params"]["args"],
        json!(["delete", "namespace", "shop", "--reason", "cleanup"])
    );
    assert_eq!(b["reason"], json!("cleanup"));
    assert!(b.get("target").is_none());
}

#[tokio::test(flavor = "multi_thread")]
async fn client_flags_after_kubectl_are_kubectl_flags_and_denied() {
    let s = server().await;
    // `--server` after the word kubectl is not Guard's: the request still goes to the server named
    // before it, as a denied kubectl.rollout carrying the flag.
    let o = s
        .run(&[
            "kubectl",
            "rollout",
            "restart",
            "deployment/checkout",
            "-n",
            "shop",
            "--server",
            "http://127.0.0.1:1",
        ])
        .await;
    assert_eq!(o.status.code(), Some(3), "{}", errout(&o));
    let b = &s.submitted()[0];
    assert_eq!(b["action"], json!("kubectl.rollout"));
    assert!(
        b["params"]["args"]
            .to_string()
            .contains("http://127.0.0.1:1")
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn kubectl_flags_build_the_request() {
    let s = server().await;
    let ev = s.dir.path().join("ev.json");
    std::fs::write(
        &ev,
        r#"{"observed_at":"2026-12-08T10:15:02Z","signals":[{"type":"opaque","name":"x","source":"p","observed_at":"2026-12-08T10:15:02Z"}]}"#,
    )
    .unwrap();
    let ev_s = ev.display().to_string();
    let o = s
        .run(&[
            "kubectl",
            "scale",
            "deployment/checkout",
            "-n",
            "shop",
            "--replicas=6",
            "--reason",
            "load",
            "--evidence-file",
            &ev_s,
            "--decision-ref",
            "d:1",
            "--dry-run",
            "-o",
            "json",
        ])
        .await;
    assert_eq!(o.status.code(), Some(0), "{}", errout(&o));
    let printed: Value = serde_json::from_str(&out(&o)).expect("-o json prints the resource");
    assert_eq!(printed["id"], json!(ID));
    let b = &s.submitted()[0];
    assert_eq!(b["params"], json!({"replicas": 6}));
    assert_eq!(b["evidence"]["signals"][0]["type"], json!("opaque"));
    assert_eq!(b["decision_ref"], json!("d:1"));
    assert_eq!(b["options"], json!({"dry_run": true}));

    // An unreadable evidence file stops before anything is sent.
    let before = s.submitted().len();
    let o = s
        .run(&[
            "kubectl",
            "rollout",
            "restart",
            "deployment/checkout",
            "-n",
            "shop",
            "--evidence-file",
            "/nonexistent/ev.json",
        ])
        .await;
    assert_eq!(o.status.code(), Some(1));
    assert_eq!(s.submitted().len(), before);
}

#[tokio::test(flavor = "multi_thread")]
async fn kubectl_wait_polls_until_decided() {
    let s = server().await;
    let o = s
        .run(&[
            "kubectl",
            "rollout",
            "undo",
            "deployment/st-wait",
            "-n",
            "shop",
            "--wait",
        ])
        .await;
    assert_eq!(o.status.code(), Some(0), "{}", errout(&o));
    assert!(out(&o).starts_with("EXECUTED"), "{}", out(&o));
    let gets: Vec<String> = s
        .seen()
        .into_iter()
        .map(|(w, _)| w)
        .filter(|w| w.starts_with("GET /v1/actions/"))
        .collect();
    assert_eq!(gets.len(), 2);
    assert!(gets[0].ends_with("WAT"));
}

#[tokio::test(flavor = "multi_thread")]
async fn kubectl_errors_exit_1() {
    let s = server().await;
    // No token file.
    let o = run(vec![
        "--server".into(),
        s.url.clone(),
        "kubectl".into(),
        "get".into(),
        "node".into(),
        "worker-1".into(),
    ])
    .await;
    assert_eq!(o.status.code(), Some(1));
    assert!(errout(&o).contains("token file"));
    // Server unreachable.
    let o = run(vec![
        "--server".into(),
        "http://127.0.0.1:1".into(),
        "--token-file".into(),
        s.token(),
        "kubectl".into(),
        "get".into(),
        "node".into(),
        "worker-1".into(),
    ])
    .await;
    assert_eq!(o.status.code(), Some(1));
    // Wrong token: the server's 401.
    let bad = s.dir.path().join("bad");
    std::fs::write(&bad, "ogd_agent_wrong").unwrap();
    let o = run(vec![
        "--server".into(),
        s.url.clone(),
        "--token-file".into(),
        bad.display().to_string(),
        "kubectl".into(),
        "get".into(),
        "node".into(),
        "worker-1".into(),
    ])
    .await;
    assert_eq!(o.status.code(), Some(1));
    assert!(errout(&o).contains("unauthenticated"));
    // Not a URL.
    let o = run(vec![
        "--server".into(),
        "file:///etc/passwd".into(),
        "--token-file".into(),
        s.token(),
        "kubectl".into(),
        "get".into(),
        "node".into(),
        "worker-1".into(),
    ])
    .await;
    assert_eq!(o.status.code(), Some(1));
    // No arguments at all.
    let o = s.run(&["kubectl"]).await;
    assert_eq!(o.status.code(), Some(1));
    assert!(s.submitted().is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn approve_needs_the_shown_hash() {
    let s = server().await;
    let approvals = |s: &Server| {
        s.seen()
            .into_iter()
            .filter(|(w, _)| w.ends_with("/approve"))
            .collect::<Vec<_>>()
    };
    // No terminal and no --hash: nothing approved.
    let o = s.run(&["approve", ID]).await;
    assert_eq!(o.status.code(), Some(1));
    assert!(errout(&o).contains("--hash"));
    assert!(approvals(&s).is_empty());
    // The card was shown, agent text escaped and labelled.
    let shown = out(&o);
    assert!(shown.contains("Verified by Guard"));
    assert!(shown.contains("Claimed by the agent"));
    assert!(shown.contains("would be blocked now by cooldown_active"));
    assert!(!shown.contains('\u{1b}') && !shown.contains('\u{202E}'));

    // A hash that is not the one shown: nothing sent.
    let other = format!("sha256:{}", "0".repeat(64));
    let o = s.run(&["approve", ID, "--hash", &other]).await;
    assert_eq!(o.status.code(), Some(1));
    assert!(approvals(&s).is_empty());

    // The shown hash: approved.
    let o = s.run(&["approve", ID, "--hash", HASH, "-m", "ok"]).await;
    assert_eq!(o.status.code(), Some(0), "{}", errout(&o));
    let a = approvals(&s);
    assert_eq!(a.len(), 1);
    assert_eq!(a[0].1, json!({"action_hash": HASH, "message": "ok"}));

    // Not an id: refused locally, never put into a URL.
    let o = s.run(&["approve", "../stop", "--hash", HASH]).await;
    assert_eq!(o.status.code(), Some(1));
}

#[tokio::test(flavor = "multi_thread")]
async fn operator_commands_call_the_admin_routes() {
    let s = server().await;
    let show_route = format!("GET /admin/v1/actions/{ID}");
    let deny_route = format!("POST /admin/v1/actions/{ID}/deny");
    let cases: Vec<(Vec<&str>, &str, Value, &str)> = vec![
        (vec!["pending"], "GET /admin/v1/pending", Value::Null, ID),
        (
            vec!["show", ID],
            &show_route,
            Value::Null,
            "Claimed by the agent",
        ),
        (
            vec!["deny", ID, "-m", "no"],
            &deny_route,
            json!({"action_hash": HASH, "message": "no"}),
            "DENIED",
        ),
        (
            vec!["stop", "-m", "incident"],
            "POST /admin/v1/stop",
            json!({"message": "incident"}),
            "STOP: ENGAGED",
        ),
        (
            vec!["resume"],
            "POST /admin/v1/resume",
            json!({}),
            "guard: ready",
        ),
        (
            vec!["freeze", "--for", "2h"],
            "POST /admin/v1/freeze",
            json!({"for": "2h"}),
            "mode: enforce",
        ),
        (
            vec!["unfreeze"],
            "POST /admin/v1/unfreeze",
            json!({}),
            "observing only",
        ),
        (
            vec!["status"],
            "GET /admin/v1/status",
            Value::Null,
            "pending approvals: 1",
        ),
        (
            vec!["ui"],
            "POST /admin/v1/ui/code",
            json!({}),
            "http://127.0.0.1:8081/ui/#code=abc",
        ),
        (
            vec!["audit", "head"],
            "GET /admin/v1/audit/head",
            Value::Null,
            "9:sha256:9a3f",
        ),
        (
            vec!["audit", "verify"],
            "POST /admin/v1/audit/verify",
            json!({}),
            "ok: 9:",
        ),
        (
            vec!["audit", "show", "3"],
            "GET /admin/v1/audit/records/3",
            Value::Null,
            "\"decision\"",
        ),
        (
            vec!["audit", "accept-loss"],
            "POST /admin/v1/audit/accept-loss",
            json!({}),
            "guard: ready",
        ),
    ];
    for (args, route, body, printed) in cases {
        let before = s.seen().len();
        let o = s.run(&args).await;
        assert_eq!(o.status.code(), Some(0), "{args:?}: {}", errout(&o));
        assert!(out(&o).contains(printed), "{args:?}: {}", out(&o));
        let seen = s.seen()[before..].to_vec();
        let hit = seen.iter().find(|(w, _)| w == route);
        let hit = hit.unwrap_or_else(|| panic!("{args:?} did not call {route}: {seen:?}"));
        assert_eq!(hit.1, body, "{args:?}");
    }
    // A bad duration never reaches the server.
    let before = s.seen().len();
    let o = s.run(&["freeze", "--for", "soon"]).await;
    assert_eq!(o.status.code(), Some(1));
    assert_eq!(s.seen().len(), before);
}

#[tokio::test(flavor = "multi_thread")]
async fn audit_verify_checks_an_anchor() {
    let s = server().await;
    let ok = format!("3:{HASH}");
    let o = s.run(&["audit", "verify", "--anchor", &ok]).await;
    assert_eq!(o.status.code(), Some(0), "{}", errout(&o));
    let beyond = format!("10:{HASH}");
    let o = s.run(&["audit", "verify", "--anchor", &beyond]).await;
    assert_eq!(o.status.code(), Some(1));
    assert!(errout(&o).contains("does not contain"));
    let o = s.run(&["audit", "verify", "--anchor", "3:nothash"]).await;
    assert_eq!(o.status.code(), Some(1));
}

#[tokio::test(flavor = "multi_thread")]
async fn token_new_prints_a_token_and_its_line() {
    let o = run(vec!["token".into(), "new".into(), "agent:odys".into()]).await;
    assert_eq!(o.status.code(), Some(0), "{}", errout(&o));
    let text = out(&o);
    assert!(text.contains("ogd_agent_"));
    assert!(text.contains("agent:odys sha256:"));
    let o = run(vec!["token".into(), "new".into(), "sa:ops:x".into()]).await;
    assert_eq!(o.status.code(), Some(1));
}

#[tokio::test(flavor = "multi_thread")]
async fn serve_rejects_a_looser_mode_and_a_bad_config() {
    let o = run(vec![
        "serve".into(),
        "--config".into(),
        "/nonexistent.yaml".into(),
        "--mode".into(),
        "enforce".into(),
    ])
    .await;
    assert_eq!(o.status.code(), Some(1));
    assert!(errout(&o).contains("stricter"));
    let o = run(vec![
        "serve".into(),
        "--config".into(),
        "/nonexistent.yaml".into(),
    ])
    .await;
    assert_eq!(o.status.code(), Some(1));
}

#[tokio::test(flavor = "multi_thread")]
async fn mcp_bridge_submits_as_the_token_principal() {
    use std::io::{BufRead, BufReader, Write};
    let s = server().await;
    let (url, token) = (s.url.clone(), s.token());
    let (init, list, call) = tokio::task::spawn_blocking(move || {
        let mut child = Command::new(env!("CARGO_BIN_EXE_guard"))
            .args(["--server", &url, "--token-file", &token, "mcp"])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .unwrap();
        let mut stdin = child.stdin.take().unwrap();
        let mut stdout = BufReader::new(child.stdout.take().unwrap());
        let mut exchange = |v: Value, reply: bool| {
            writeln!(stdin, "{v}").unwrap();
            if !reply {
                return Value::Null;
            }
            let mut l = String::new();
            stdout.read_line(&mut l).unwrap();
            serde_json::from_str::<Value>(&l).unwrap()
        };
        let init = exchange(
            json!({"jsonrpc": "2.0", "id": 1, "method": "initialize",
                   "params": {"protocolVersion": "2025-06-18", "capabilities": {},
                              "clientInfo": {"name": "t", "version": "0"}}}),
            true,
        );
        exchange(
            json!({"jsonrpc": "2.0", "method": "notifications/initialized"}),
            false,
        );
        let list = exchange(
            json!({"jsonrpc": "2.0", "id": 2, "method": "tools/list"}),
            true,
        );
        let signal = json!({"type": "opaque", "name": "x", "source": "p",
                            "observed_at": "2026-12-08T10:15:02Z"});
        let call = exchange(
            json!({"jsonrpc": "2.0", "id": 3, "method": "tools/call",
                   "params": {"name": "guard_restart",
                              "arguments": {"namespace": "shop", "name": "checkout", "reason": "r",
                                            "evidence": {"observed_at": "2026-12-08T10:15:02Z",
                                                         "signals": [signal]}}}}),
            true,
        );
        drop(stdin);
        let _ = child.wait();
        (init, list, call)
    })
    .await
    .unwrap();
    assert!(init["result"]["serverInfo"].is_object(), "{init}");
    let names: Vec<&str> = list["result"]["tools"]
        .as_array()
        .unwrap()
        .iter()
        .map(|t| t["name"].as_str().unwrap())
        .collect();
    assert_eq!(names.len(), 10);
    assert!(!names.iter().any(|n| n.contains("approve")));
    assert_ne!(call["result"]["isError"], json!(true), "{call}");
    let text = call["result"]["content"][0]["text"].as_str().unwrap();
    assert!(text.starts_with("EXECUTED auto_tier"), "{text}");
    let b = &s.submitted()[0];
    assert_eq!(b["action"], json!("restart"));
    assert_eq!(b["requester"], json!({"id": "agent:odys"}));
}

#[tokio::test]
async fn policy_explain_says_an_action_behind_an_experimental_switch_that_is_off_is_denied() {
    let dir = tempfile::tempdir().unwrap();
    let f = dir.path().join("policy.yaml");
    std::fs::write(
        &f,
        "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\nnamespaces:\n  allow: [shop]\n\
         requesters:\n  - id: agent:x\n",
    )
    .unwrap();
    let f = f.display().to_string();
    let explain = |action: &'static str| {
        let f = f.clone();
        async move {
            let o = run([
                "policy",
                "explain",
                "--file",
                &f,
                "--action",
                action,
                "--requester",
                "agent:x",
            ]
            .map(String::from)
            .to_vec())
            .await;
            assert!(o.status.success(), "{}", String::from_utf8_lossy(&o.stderr));
            out(&o)
        }
    };
    for (action, switch) in [
        ("cordon", "cordon"),
        ("uncordon", "cordon"),
        ("terminate_db_connections", "terminate_db_connections"),
    ] {
        let t = explain(action).await;
        assert!(
            t.contains(&format!("tier: deny  (experimental.{switch} is off)")),
            "{action}: {t}"
        );
    }
    let t = explain("restart").await;
    assert!(!t.contains("tier: deny"), "{t}");
    assert!(
        t.contains("StatefulSet and DaemonSet targets: on  (experimental.statefulset_daemonset)"),
        "{t}"
    );
}

#[tokio::test]
async fn policy_explain_names_the_key_of_each_limit() {
    let dir = tempfile::tempdir().unwrap();
    let f = dir.path().join("policy.yaml");
    std::fs::write(
        &f,
        "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\nnamespaces:\n  allow: [shop]\n\
         requesters:\n  - id: agent:x\n    always_require_approval: true\n",
    )
    .unwrap();
    let f = f.display().to_string();
    let o = run([
        "policy",
        "explain",
        "--file",
        &f,
        "--action",
        "restart",
        "--namespace",
        "shop",
        "--requester",
        "agent:x",
    ]
    .map(String::from)
    .to_vec())
    .await;
    assert!(o.status.success(), "{}", String::from_utf8_lossy(&o.stderr));
    let t = out(&o);
    assert!(
        t.contains("tier: approval  (requesters[agent:x].always_require_approval)"),
        "{t}"
    );
    assert!(t.contains("namespace shop: allowed"), "{t}");
    assert!(t.contains("(actions.restart.cooldown)"), "{t}");
    let o = run([
        "policy",
        "explain",
        "--file",
        &f,
        "--action",
        "restart",
        "--requester",
        "agent:nobody",
    ]
    .map(String::from)
    .to_vec())
    .await;
    assert!(out(&o).contains("tier: deny"));
    let o = run(["policy", "show", "--effective", &f]
        .map(String::from)
        .to_vec())
    .await;
    assert!(o.status.success());
    let v: serde_json::Value = serde_json::from_slice(&o.stdout).unwrap();
    assert_eq!(v["namespaces"]["allow"], serde_json::json!(["shop"]));
}
