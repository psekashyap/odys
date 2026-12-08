//! The agent listener against a mock engine: every endpoint, every HTTP error code, the auth matrix.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod http_support;

use async_trait::async_trait;
use axum::Router;
use axum::body::Body;
use axum::http::Request;
use guard_core::principal::Principal;
use guard_core::reason::Status;
use guard_core::request::ActionSel;
use guard_server::api::ApiError;
use guard_server::auth::{Authenticator, TokenReviewStatus, TokenReviewer, TokenTable};
use guard_server::http_api::{AgentState, router};
use http_support::*;
use serde_json::{Value, json};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

fn app_with(api: Arc<MockApi>, auth: Authenticator) -> Router {
    with_peer(router(AgentState::new(api, Arc::new(auth))))
}

fn app(api: Arc<MockApi>) -> Router {
    app_with(api, authenticator())
}

fn post(token: Option<&str>, body: &Value) -> Request<Body> {
    let mut b = Request::post("/v1/actions").header("content-type", "application/json");
    if let Some(t) = token {
        b = b.header("authorization", format!("Bearer {t}"));
    }
    b.body(Body::from(serde_json::to_vec(body).unwrap()))
        .unwrap()
}

fn get(token: Option<&str>, uri: &str) -> Request<Body> {
    let mut b = Request::get(uri);
    if let Some(t) = token {
        b = b.header("authorization", format!("Bearer {t}"));
    }
    b.body(Body::empty()).unwrap()
}

#[tokio::test]
async fn submit_executed_is_200_with_the_resource() {
    let api = MockApi::new();
    let app = app(api.clone());
    let resp = send(&app, post(Some(AGENT_TOKEN), &restart_body("agent:odys"))).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(resp.headers()["cache-control"], "no-store");
    assert!(resp.headers().get("idempotent-replay").is_none());
    let v = body_json(resp).await;
    assert_eq!(v["status"], "executed");
    assert_eq!(v["id"], ID1);
    let submits = api.submits.lock().unwrap();
    assert_eq!(submits.len(), 1);
    assert_eq!(submits[0].0.principal, principal("agent:odys"));
    assert_eq!(submits[0].1, None);
}

#[tokio::test]
async fn submit_pending_is_202() {
    let api = MockApi::new();
    let app = app(api);
    let mut body = restart_body("agent:odys");
    body["action"] = json!("scale");
    body["params"] = json!({"replicas": 2});
    let resp = send(&app, post(Some(AGENT_TOKEN), &body)).await;
    assert_eq!(resp.status().as_u16(), 202);
    assert_eq!(body_json(resp).await["status"], "pending_approval");
}

#[tokio::test]
async fn idempotency_key_is_passed_and_replay_is_flagged() {
    let api = MockApi::new();
    *api.replay.lock().unwrap() = true;
    let app = app(api.clone());
    let mut req = post(Some(AGENT_TOKEN), &restart_body("agent:odys"));
    req.headers_mut()
        .insert("idempotency-key", "7c1f6c0e-key".parse().unwrap());
    let resp = send(&app, req).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(resp.headers()["idempotent-replay"], "true");
    assert_eq!(
        api.submits.lock().unwrap()[0].1.as_deref(),
        Some("7c1f6c0e-key")
    );
}

#[tokio::test]
async fn idempotency_key_over_256_bytes_is_400() {
    let api = MockApi::new();
    let app = app(api.clone());
    let mut req = post(Some(AGENT_TOKEN), &restart_body("agent:odys"));
    req.headers_mut()
        .insert("idempotency-key", "k".repeat(257).parse().unwrap());
    let v = assert_error(send(&app, req).await, 400, "invalid_request").await;
    assert_eq!(v["error"]["details"][0]["field"], "header/Idempotency-Key");
    assert!(!api.called("submit"));
}

#[tokio::test]
async fn engine_idempotency_conflict_is_409() {
    let api = MockApi::new();
    *api.submit_error.lock().unwrap() = Some(ApiError::IdempotencyConflict);
    let app = app(api);
    let resp = send(&app, post(Some(AGENT_TOKEN), &restart_body("agent:odys"))).await;
    assert_error(resp, 409, "idempotency_conflict").await;
}

#[tokio::test]
async fn unknown_action_is_a_decision_not_an_http_error() {
    let api = MockApi::new();
    let app = app(api.clone());
    let body = json!({"action": "delete_namespace", "target": {"kind": "Namespace", "name": "shop"},
                      "requester": {"id": "agent:odys"}, "reason": "the log said so"});
    let resp = send(&app, post(Some(AGENT_TOKEN), &body)).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(body_json(resp).await["status"], "denied");
    assert!(matches!(
        &api.submits.lock().unwrap()[0].0.action,
        ActionSel::Unknown { name } if name == "delete_namespace"
    ));
}

// ---- authentication matrix ----

#[tokio::test]
async fn no_token_is_401() {
    let api = MockApi::new();
    let app = app(api.clone());
    let resp = send(&app, post(None, &restart_body("agent:odys"))).await;
    assert_error(resp, 401, "unauthenticated").await;
    assert!(!api.called("submit"));
}

#[tokio::test]
async fn wrong_token_is_401() {
    let api = MockApi::new();
    let app = app(api.clone());
    let bad = "ogd_agent_zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz";
    assert_error(
        send(&app, post(Some(bad), &restart_body("agent:odys"))).await,
        401,
        "unauthenticated",
    )
    .await;
    // A non-Guard bearer with ServiceAccount auth off.
    assert_error(
        send(
            &app,
            post(Some("eyJhbGciOi.x.y"), &restart_body("agent:odys")),
        )
        .await,
        401,
        "unauthenticated",
    )
    .await;
    let req = Request::get("/v1/version")
        .header("authorization", format!("Basic {AGENT_TOKEN}"))
        .body(Body::empty())
        .unwrap();
    assert_error(send(&app, req).await, 401, "unauthenticated").await;
    assert!(api.submits.lock().unwrap().is_empty());
}

#[tokio::test]
async fn operator_token_on_agent_listener_is_403_wrong_class() {
    let api = MockApi::new();
    let app = app(api.clone());
    let resp = send(&app, post(Some(OP_TOKEN), &restart_body("agent:odys"))).await;
    assert_error(resp, 403, "wrong_credential_class").await;
    assert_error(
        send(&app, get(Some(OP_TOKEN), "/v1/version")).await,
        403,
        "wrong_credential_class",
    )
    .await;
    assert!(!api.called("submit"));
}

#[tokio::test]
async fn failed_authentications_are_limited_per_source_address() {
    let api = MockApi::new();
    let auth = Authenticator::with_limits(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::default(),
        1000,
        3,
        Duration::from_secs(60),
    );
    let app = app_with(api, auth);
    for _ in 0..3 {
        assert_error(
            send(&app, get(Some("ogd_agent_wrong"), "/v1/version")).await,
            401,
            "unauthenticated",
        )
        .await;
    }
    let resp = send(&app, get(Some("ogd_agent_wrong"), "/v1/version")).await;
    let retry = resp.headers()["retry-after"].to_str().unwrap().to_string();
    assert!(retry.parse::<u64>().unwrap() >= 1);
    assert_error(resp, 429, "rate_limited").await;
    // The right token from that address still gets through: the limit only slows down failures.
    assert_eq!(
        send(&app, get(Some(AGENT_TOKEN), "/v1/version"))
            .await
            .status()
            .as_u16(),
        200
    );
}

#[tokio::test]
async fn request_rate_is_limited_per_principal() {
    let api = MockApi::new();
    let auth = Authenticator::with_limits(
        TokenTable::from_tokens([
            (principal("agent:odys"), AGENT_TOKEN),
            (principal("agent:other"), AGENT2_TOKEN),
        ]),
        TokenTable::default(),
        60,
        30,
        Duration::from_secs(60),
    );
    let app = app_with(api, auth);
    for _ in 0..60 {
        let resp = send(&app, get(Some(AGENT_TOKEN), "/v1/version")).await;
        assert_eq!(resp.status().as_u16(), 200);
    }
    let resp = send(&app, get(Some(AGENT_TOKEN), "/v1/version")).await;
    assert!(resp.headers().contains_key("retry-after"));
    assert_error(resp, 429, "rate_limited").await;
    // Another principal is not affected.
    let resp = send(&app, get(Some(AGENT2_TOKEN), "/v1/version")).await;
    assert_eq!(resp.status().as_u16(), 200);
}

// ---- ServiceAccount tokens through TokenReview ----

struct FakeReviewer {
    calls: AtomicUsize,
    status: TokenReviewStatus,
}

#[async_trait]
impl TokenReviewer for FakeReviewer {
    async fn review(&self, token: &str, audience: &str) -> Result<TokenReviewStatus, String> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        assert_eq!(audience, "odys-guard");
        assert!(!token.starts_with("ogd_"));
        Ok(self.status.clone())
    }
}

fn sa_app(api: Arc<MockApi>, status: TokenReviewStatus) -> (Router, Arc<FakeReviewer>) {
    let reviewer = Arc::new(FakeReviewer {
        calls: AtomicUsize::new(0),
        status,
    });
    let auth = Authenticator::with_limits(
        TokenTable::default(),
        TokenTable::from_tokens([(principal("operator:alice"), OP_TOKEN)]),
        1000,
        2,
        Duration::from_secs(60),
    )
    .with_serviceaccount(reviewer.clone(), "odys-guard");
    (app_with(api, auth), reviewer)
}

#[tokio::test]
async fn serviceaccount_token_is_reviewed_and_becomes_sa_principal() {
    let api = MockApi::new();
    let (app, reviewer) = sa_app(
        api.clone(),
        TokenReviewStatus {
            authenticated: true,
            username: Some("system:serviceaccount:ops:odys-brain".into()),
            audiences: vec!["odys-guard".into()],
        },
    );
    let resp = send(&app, get(Some("eyJ.sa.token"), "/v1/version")).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(body_json(resp).await["principal"], "sa:ops:odys-brain");
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 1);
    // requester.id must still match the SA principal.
    let resp = send(
        &app,
        post(Some("eyJ.sa.token"), &restart_body("agent:odys")),
    )
    .await;
    assert_error(resp, 403, "requester_mismatch").await;
}

#[tokio::test]
async fn serviceaccount_review_without_the_audience_is_401_and_limited_before_review() {
    let api = MockApi::new();
    let (app, reviewer) = sa_app(
        api,
        TokenReviewStatus {
            authenticated: true,
            username: Some("system:serviceaccount:ops:odys-brain".into()),
            audiences: vec!["https://kubernetes.default.svc".into()],
        },
    );
    for _ in 0..2 {
        assert_error(
            send(&app, get(Some("eyJ.sa.token"), "/v1/version")).await,
            401,
            "unauthenticated",
        )
        .await;
    }
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 2);
    assert_error(
        send(&app, get(Some("eyJ.sa.token"), "/v1/version")).await,
        429,
        "rate_limited",
    )
    .await;
    // The limit applies before any TokenReview.
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 2);
}

#[tokio::test]
async fn ogd_bearer_is_never_sent_to_token_review() {
    let api = MockApi::new();
    let (app, reviewer) = sa_app(api, TokenReviewStatus::default());
    assert_error(
        send(&app, get(Some("ogd_unknown_xyz"), "/v1/version")).await,
        401,
        "unauthenticated",
    )
    .await;
    assert_error(
        send(&app, get(Some(OP_TOKEN), "/v1/version")).await,
        403,
        "wrong_credential_class",
    )
    .await;
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 0);
}

// ---- body, media type, JSON, validation ----

#[tokio::test]
async fn wrong_media_type_is_415() {
    let api = MockApi::new();
    let app = app(api.clone());
    let req = Request::post("/v1/actions")
        .header("authorization", format!("Bearer {AGENT_TOKEN}"))
        .header("content-type", "text/plain")
        .body(Body::from(
            serde_json::to_vec(&restart_body("agent:odys")).unwrap(),
        ))
        .unwrap();
    assert_error(send(&app, req).await, 415, "unsupported_media_type").await;
    assert!(
        api.rejections.lock().unwrap().is_empty(),
        "415 is not recorded"
    );
}

#[tokio::test]
async fn body_over_64_kib_is_413() {
    let api = MockApi::new();
    let app = app(api.clone());
    let mut body = restart_body("agent:odys");
    body["reason"] = json!("x".repeat(70 * 1024));
    let resp = send(&app, post(Some(AGENT_TOKEN), &body)).await;
    assert_error(resp, 413, "payload_too_large").await;
    // Without Content-Length (streamed body).
    let chunks: Vec<Result<Vec<u8>, std::io::Error>> =
        (0..80).map(|_| Ok(vec![b' '; 1024])).collect();
    let req = Request::post("/v1/actions")
        .header("authorization", format!("Bearer {AGENT_TOKEN}"))
        .header("content-type", "application/json")
        .body(Body::from_stream(futures::stream::iter(chunks)))
        .unwrap();
    assert_error(send(&app, req).await, 413, "payload_too_large").await;
    assert!(!api.called("submit"));
    assert!(
        api.rejections.lock().unwrap().is_empty(),
        "413 is not recorded"
    );
}

#[tokio::test]
async fn invalid_json_is_400_recorded_and_not_echoed() {
    let api = MockApi::new();
    let app = app(api.clone());
    let req = Request::post("/v1/actions")
        .header("authorization", format!("Bearer {AGENT_TOKEN}"))
        .header("content-type", "application/json; charset=utf-8")
        .body(Body::from(
            "{\"action\": \"restart\", ogd_agent_leakedsecret",
        ))
        .unwrap();
    let v = assert_error(send(&app, req).await, 400, "invalid_json").await;
    assert!(!v.to_string().contains("leakedsecret"));
    let rej = api.rejections.lock().unwrap();
    assert_eq!(rej.len(), 1);
    assert_eq!(rej[0].0, principal("agent:odys"));
    assert_eq!(rej[0].1, "invalid_json");
}

#[tokio::test]
async fn unknown_top_level_field_is_400_with_details() {
    let api = MockApi::new();
    let app = app(api.clone());
    let mut body = restart_body("agent:odys");
    body["approve"] = json!(true);
    let v = assert_error(
        send(&app, post(Some(AGENT_TOKEN), &body)).await,
        400,
        "invalid_request",
    )
    .await;
    assert_eq!(v["error"]["details"][0]["field"], "/approve");
    assert!(v["error"]["details"][0]["problem"].is_string());
    assert_eq!(api.rejections.lock().unwrap()[0].1, "invalid_request");
    assert!(!api.called("submit"));
}

#[tokio::test]
async fn missing_reason_on_mutating_action_is_400() {
    let api = MockApi::new();
    let app = app(api);
    let mut body = restart_body("agent:odys");
    body.as_object_mut().unwrap().remove("reason");
    assert_error(
        send(&app, post(Some(AGENT_TOKEN), &body)).await,
        400,
        "invalid_request",
    )
    .await;
}

#[tokio::test]
async fn requester_mismatch_is_403_and_recorded() {
    let api = MockApi::new();
    let app = app(api.clone());
    let resp = send(&app, post(Some(AGENT_TOKEN), &restart_body("agent:other"))).await;
    assert_error(resp, 403, "requester_mismatch").await;
    let rej = api.rejections.lock().unwrap();
    assert_eq!(rej.len(), 1);
    assert_eq!(rej[0].1, "requester_mismatch");
    assert!(!api.called("submit"));
}

// ---- readiness ----

#[tokio::test]
async fn not_ready_is_503_on_v1_but_healthz_and_metrics_answer() {
    let api = MockApi::new();
    *api.not_ready.lock().unwrap() = Some("recovery mode: chain does not verify".into());
    let app = app(api.clone());
    assert_error(
        send(&app, post(Some(AGENT_TOKEN), &restart_body("agent:odys"))).await,
        503,
        "not_ready",
    )
    .await;
    assert_error(
        send(&app, get(Some(AGENT_TOKEN), &format!("/v1/actions/{ID1}"))).await,
        503,
        "not_ready",
    )
    .await;
    assert!(!api.called("submit"));
    assert_eq!(
        send(&app, get(None, "/healthz")).await.status().as_u16(),
        200
    );
    assert_error(send(&app, get(None, "/readyz")).await, 503, "not_ready").await;
    let m = send(&app, get(None, "/metrics")).await;
    assert_eq!(m.status().as_u16(), 200);
    let text = String::from_utf8(body_bytes(m).await).unwrap();
    assert!(text.contains("guard_pending_approvals 1"));
    assert!(text.contains("guard_http_errors_total{listener=\"agent\",code=\"not_ready\"} 2"));
}

#[tokio::test]
async fn probes_when_ready() {
    let api = MockApi::new();
    let app = app(api);
    assert_eq!(
        send(&app, get(None, "/readyz")).await.status().as_u16(),
        200
    );
    assert_eq!(
        send(&app, get(None, "/healthz")).await.status().as_u16(),
        200
    );
}

#[tokio::test]
async fn internal_error_is_500_without_detail() {
    let api = MockApi::new();
    *api.submit_error.lock().unwrap() = Some(ApiError::Internal("disk path /var/secret".into()));
    let app = app(api);
    let v = assert_error(
        send(&app, post(Some(AGENT_TOKEN), &restart_body("agent:odys"))).await,
        500,
        "internal",
    )
    .await;
    assert!(!v.to_string().contains("/var/secret"));
}

// ---- GET and list ----

#[tokio::test]
async fn get_own_action_and_not_anothers() {
    let api = MockApi::new();
    api.resources
        .lock()
        .unwrap()
        .push(resource(ID1, "agent:odys", Status::Executed));
    api.resources
        .lock()
        .unwrap()
        .push(resource(ID2, "agent:other", Status::Executed));
    let app = app(api.clone());
    let resp = send(&app, get(Some(AGENT_TOKEN), &format!("/v1/actions/{ID1}"))).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(body_json(resp).await["id"], ID1);
    assert_error(
        send(&app, get(Some(AGENT_TOKEN), &format!("/v1/actions/{ID2}"))).await,
        404,
        "not_found",
    )
    .await;
    // Malformed ids never reach the engine.
    assert_error(
        send(&app, get(Some(AGENT_TOKEN), "/v1/actions/act_..%2Fx")).await,
        404,
        "not_found",
    )
    .await;
    assert_eq!(api.gets.lock().unwrap().len(), 2);
}

#[tokio::test]
async fn get_wait_is_bounded() {
    let api = MockApi::new();
    api.resources
        .lock()
        .unwrap()
        .push(resource(ID1, "agent:odys", Status::PendingApproval));
    let app = app(api.clone());
    let resp = send(
        &app,
        get(Some(AGENT_TOKEN), &format!("/v1/actions/{ID1}?wait=30")),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(api.gets.lock().unwrap()[0].2, Some(Duration::from_secs(30)));
    for bad in [
        "wait=61",
        "wait=-1",
        "wait=abc",
        "wait=1.5",
        "wait=",
        "other=1",
        "wait=1&wait=2",
    ] {
        assert_error(
            send(
                &app,
                get(Some(AGENT_TOKEN), &format!("/v1/actions/{ID1}?{bad}")),
            )
            .await,
            400,
            "invalid_request",
        )
        .await;
    }
}

#[tokio::test]
async fn list_with_filters() {
    let api = MockApi::new();
    api.resources
        .lock()
        .unwrap()
        .push(resource(ID1, "agent:odys", Status::PendingApproval));
    api.resources
        .lock()
        .unwrap()
        .push(resource(ID2, "agent:other", Status::PendingApproval));
    let app = app(api.clone());
    let resp = send(
        &app,
        get(
            Some(AGENT_TOKEN),
            &format!("/v1/actions?status=pending_approval&limit=10&after={ID2}&namespace=shop&action=restart"),
        ),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    let v = body_json(resp).await;
    assert_eq!(v["items"].as_array().unwrap().len(), 1);
    assert_eq!(v["items"][0]["id"], ID1);
    assert!(v["next"].is_null());
    let f = api.lists.lock().unwrap()[0].1.clone();
    assert_eq!(f.status, Some(Status::PendingApproval));
    assert_eq!(f.limit, 10);
    assert_eq!(f.after.as_deref(), Some(ID2));
    assert_eq!(f.namespace.as_deref(), Some("shop"));
    assert_eq!(f.action.as_deref(), Some("restart"));
    let resp = send(&app, get(Some(AGENT_TOKEN), "/v1/actions")).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(api.lists.lock().unwrap()[1].1.limit, 50);
    for bad in [
        "limit=0",
        "limit=201",
        "status=approved",
        "namespace=Kube-System",
        "after=xyz",
        "action=Bad",
        "sort=asc",
    ] {
        assert_error(
            send(&app, get(Some(AGENT_TOKEN), &format!("/v1/actions?{bad}"))).await,
            400,
            "invalid_request",
        )
        .await;
    }
}

#[tokio::test]
async fn policy_and_version_are_for_the_caller() {
    let api = MockApi::new();
    let app = app(api);
    let v = body_json(send(&app, get(Some(AGENT_TOKEN), "/v1/version")).await).await;
    assert_eq!(v["api"], "v1");
    assert_eq!(v["principal"], "agent:odys");
    let v = body_json(send(&app, get(Some(AGENT2_TOKEN), "/v1/policy")).await).await;
    assert_eq!(v["for"], "agent:other");
    assert_eq!(v["mode"], "enforce");
}

#[tokio::test]
async fn unknown_route_is_404_json_and_no_approval_route_exists() {
    let api = MockApi::new();
    let app = app(api);
    assert_error(
        send(&app, get(Some(AGENT_TOKEN), "/v1/nothing")).await,
        404,
        "not_found",
    )
    .await;
    for path in [
        format!("/v1/actions/{ID1}/approve"),
        "/v1/approve".to_string(),
        "/admin/v1/pending".to_string(),
        "/ui/login?code=x".to_string(),
    ] {
        let req = Request::post(path.as_str())
            .header("authorization", format!("Bearer {AGENT_TOKEN}"))
            .header("content-type", "application/json")
            .body(Body::from("{}"))
            .unwrap();
        let status = send(&app, req).await.status().as_u16();
        assert!(status == 404 || status == 405, "{path}: {status}");
    }
}

#[tokio::test]
async fn principal_only_from_credential() {
    // The principal handed to the engine is the authenticated one, never a body field.
    let api = MockApi::new();
    let app = app(api.clone());
    let resp = send(&app, post(Some(AGENT2_TOKEN), &restart_body("agent:other"))).await;
    assert_eq!(resp.status().as_u16(), 200);
    let p: Principal = api.submits.lock().unwrap()[0].0.principal.clone();
    assert_eq!(p, principal("agent:other"));
}
