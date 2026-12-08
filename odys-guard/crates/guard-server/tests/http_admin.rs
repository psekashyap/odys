//! The admin listener against a mock engine: every operator endpoint, class separation, recovery mode.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod http_support;

use axum::Router;
use axum::body::Body;
use axum::http::Request;
use guard_server::admin::{AdminState, router};
use http_support::*;
use serde_json::{Value, json};
use std::net::SocketAddr;
use std::sync::Arc;

fn admin(api: Arc<MockApi>) -> Router {
    let bind: SocketAddr = "127.0.0.1:8081".parse().unwrap();
    with_peer(router(AdminState::new(
        api,
        Arc::new(authenticator()),
        bind,
    )))
}

fn get(token: Option<&str>, uri: &str) -> Request<Body> {
    let mut b = Request::get(uri);
    if let Some(t) = token {
        b = b.header("authorization", format!("Bearer {t}"));
    }
    b.body(Body::empty()).unwrap()
}

fn post(token: Option<&str>, uri: &str, body: Option<Value>) -> Request<Body> {
    let mut b = Request::post(uri);
    if let Some(t) = token {
        b = b.header("authorization", format!("Bearer {t}"));
    }
    match body {
        Some(v) => b
            .header("content-type", "application/json")
            .body(Body::from(serde_json::to_vec(&v).unwrap()))
            .unwrap(),
        None => b.body(Body::empty()).unwrap(),
    }
}

#[tokio::test]
async fn auth_matrix_on_the_admin_listener() {
    let api = MockApi::new();
    let app = admin(api.clone());
    assert_error(
        send(&app, get(None, "/admin/v1/status")).await,
        401,
        "unauthenticated",
    )
    .await;
    assert_error(
        send(
            &app,
            get(Some("ogd_op_wrongwrongwrong"), "/admin/v1/status"),
        )
        .await,
        401,
        "unauthenticated",
    )
    .await;
    // A requester credential never reaches an admin route.
    for (method_post, path) in [
        (false, "/admin/v1/pending".to_string()),
        (false, format!("/admin/v1/actions/{ID1}")),
        (true, format!("/admin/v1/actions/{ID1}/approve")),
        (true, format!("/admin/v1/actions/{ID1}/deny")),
        (true, "/admin/v1/stop".to_string()),
        (true, "/admin/v1/resume".to_string()),
        (true, "/admin/v1/audit/accept-loss".to_string()),
        (true, "/admin/v1/ui/code".to_string()),
    ] {
        let req = if method_post {
            post(
                Some(AGENT_TOKEN),
                &path,
                Some(json!({"action_hash": HASH1})),
            )
        } else {
            get(Some(AGENT_TOKEN), &path)
        };
        assert_error(send(&app, req).await, 403, "wrong_credential_class").await;
    }
    // A ServiceAccount-shaped bearer is not reviewed here: 401.
    assert_error(
        send(&app, get(Some("eyJ.sa.token"), "/admin/v1/status")).await,
        401,
        "unauthenticated",
    )
    .await;
    assert!(api.decisions.lock().unwrap().is_empty());
    assert!(!api.called("stop"));
    let resp = send(&app, get(Some(OP_TOKEN), "/admin/v1/status")).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(body_json(resp).await["mode"], "enforce");
}

#[tokio::test]
async fn pending_and_show() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "reason"));
    let app = admin(api);
    let v = body_json(send(&app, get(Some(OP_TOKEN), "/admin/v1/pending")).await).await;
    assert_eq!(v["items"][0]["resource"]["id"], ID1);
    assert_eq!(v["items"][0]["live_gates"][0]["code"], "cooldown_active");
    let v = body_json(
        send(
            &app,
            get(Some(OP_TOKEN), &format!("/admin/v1/actions/{ID1}")),
        )
        .await,
    )
    .await;
    assert_eq!(v["resource"]["action_hash"], HASH1);
    assert_error(
        send(
            &app,
            get(Some(OP_TOKEN), &format!("/admin/v1/actions/{ID2}")),
        )
        .await,
        404,
        "not_found",
    )
    .await;
    assert_error(
        send(&app, get(Some(OP_TOKEN), "/admin/v1/actions/nope")).await,
        404,
        "not_found",
    )
    .await;
}

#[tokio::test]
async fn approve_needs_the_hash_and_passes_it_to_the_engine() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "reason"));
    let app = admin(api.clone());
    let uri = format!("/admin/v1/actions/{ID1}/approve");
    // No hash: approval is never given to "whatever is pending".
    assert_error(
        send(&app, post(Some(OP_TOKEN), &uri, Some(json!({})))).await,
        400,
        "invalid_request",
    )
    .await;
    assert_error(
        send(&app, post(Some(OP_TOKEN), &uri, None)).await,
        400,
        "invalid_request",
    )
    .await;
    assert_error(
        send(
            &app,
            post(
                Some(OP_TOKEN),
                &uri,
                Some(json!({"action_hash": "sha256:abc"})),
            ),
        )
        .await,
        400,
        "invalid_request",
    )
    .await;
    assert!(api.decisions.lock().unwrap().is_empty());
    // A wrong (well-formed) hash: the engine refuses.
    let other = format!("sha256:{}", "0".repeat(64));
    assert_error(
        send(
            &app,
            post(Some(OP_TOKEN), &uri, Some(json!({"action_hash": other}))),
        )
        .await,
        409,
        "action_hash_mismatch",
    )
    .await;
    // The right hash.
    let resp = send(
        &app,
        post(
            Some(OP_TOKEN),
            &uri,
            Some(json!({"action_hash": HASH1, "message": "ok"})),
        ),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(body_json(resp).await["status"], "executed");
    let d = api.decisions.lock().unwrap();
    let last = d.last().unwrap();
    assert_eq!(last.0, principal("operator:alice"));
    assert!(last.2);
    assert_eq!(last.3, HASH1);
    assert_eq!(last.4.as_deref(), Some("ok"));
}

#[tokio::test]
async fn approve_refuses_unknown_fields_and_wrong_media_type() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "reason"));
    let app = admin(api.clone());
    let uri = format!("/admin/v1/actions/{ID1}/approve");
    assert_error(
        send(
            &app,
            post(
                Some(OP_TOKEN),
                &uri,
                Some(json!({"action_hash": HASH1, "all": true})),
            ),
        )
        .await,
        400,
        "invalid_request",
    )
    .await;
    let req = Request::post(uri.as_str())
        .header("authorization", format!("Bearer {OP_TOKEN}"))
        .header("content-type", "text/plain")
        .body(Body::from(format!("{{\"action_hash\":\"{HASH1}\"}}")))
        .unwrap();
    assert_error(send(&app, req).await, 415, "unsupported_media_type").await;
    let big = json!({"action_hash": HASH1, "message": "m".repeat(20_000)});
    assert_error(
        send(&app, post(Some(OP_TOKEN), &uri, Some(big))).await,
        413,
        "payload_too_large",
    )
    .await;
    let long = json!({"action_hash": HASH1, "message": "m".repeat(3000)});
    assert_error(
        send(&app, post(Some(OP_TOKEN), &uri, Some(long))).await,
        400,
        "invalid_request",
    )
    .await;
    assert!(api.decisions.lock().unwrap().is_empty());
}

#[tokio::test]
async fn deny_with_and_without_hash() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "reason"));
    let app = admin(api.clone());
    let uri = format!("/admin/v1/actions/{ID1}/deny");
    let resp = send(
        &app,
        post(Some(OP_TOKEN), &uri, Some(json!({"message": "no"}))),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(body_json(resp).await["status"], "denied");
    let resp = send(
        &app,
        post(Some(OP_TOKEN), &uri, Some(json!({"action_hash": HASH1}))),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    let d = api.decisions.lock().unwrap();
    assert!(!d[0].2 && d[0].3.is_empty() && d[0].4.as_deref() == Some("no"));
    assert_eq!(d[1].3, HASH1);
}

#[tokio::test]
async fn stop_resume_freeze_unfreeze() {
    let api = MockApi::new();
    let app = admin(api.clone());
    let v = body_json(
        send(
            &app,
            post(
                Some(OP_TOKEN),
                "/admin/v1/stop",
                Some(json!({"message": "incident"})),
            ),
        )
        .await,
    )
    .await;
    assert_eq!(v["stop"], true);
    assert_eq!(
        send(&app, post(Some(OP_TOKEN), "/admin/v1/resume", None))
            .await
            .status()
            .as_u16(),
        200
    );
    let v = body_json(
        send(
            &app,
            post(
                Some(OP_TOKEN),
                "/admin/v1/freeze",
                Some(json!({"for": "2h", "message": "release"})),
            ),
        )
        .await,
    )
    .await;
    assert_eq!(v["freeze_until"], "2026-12-08T12:00:00Z");
    assert!(api.called(&format!("freeze:{}", 2 * 3_600_000)));
    for bad in [
        json!({"for": "2 hours"}),
        json!({"for": "0s"}),
        json!({"for": "-1h"}),
        json!({}),
    ] {
        assert_error(
            send(&app, post(Some(OP_TOKEN), "/admin/v1/freeze", Some(bad))).await,
            400,
            "invalid_request",
        )
        .await;
    }
    assert_eq!(
        send(
            &app,
            post(Some(OP_TOKEN), "/admin/v1/unfreeze", Some(json!({})))
        )
        .await
        .status()
        .as_u16(),
        200
    );
    assert!(api.called("stop") && api.called("resume") && api.called("unfreeze"));
}

#[tokio::test]
async fn audit_commands() {
    let api = MockApi::new();
    let app = admin(api.clone());
    let v = body_json(send(&app, get(Some(OP_TOKEN), "/admin/v1/audit/head")).await).await;
    assert_eq!(v["head"]["seq"], 42);
    let v = body_json(send(&app, get(Some(OP_TOKEN), "/admin/v1/audit/records/42")).await).await;
    assert_eq!(v["type"], "stop_set");
    assert_error(
        send(&app, get(Some(OP_TOKEN), "/admin/v1/audit/records/41")).await,
        404,
        "not_found",
    )
    .await;
    assert_error(
        send(&app, get(Some(OP_TOKEN), "/admin/v1/audit/records/-1")).await,
        404,
        "not_found",
    )
    .await;
    let v = body_json(send(&app, post(Some(OP_TOKEN), "/admin/v1/audit/verify", None)).await).await;
    assert_eq!(v["verified"], true);
    assert_eq!(v["head"]["seq"], 42);
    assert_eq!(
        send(
            &app,
            post(Some(OP_TOKEN), "/admin/v1/audit/accept-loss", None)
        )
        .await
        .status()
        .as_u16(),
        200
    );
    assert!(api.called("accept_loss"));
}

#[tokio::test]
async fn recovery_mode_serves_only_status_verify_and_accept_loss() {
    let api = MockApi::new();
    *api.recovery.lock().unwrap() = Some("chain_broken".into());
    api.cards.lock().unwrap().push(card(ID1, "reason"));
    let app = admin(api.clone());
    for req in [
        get(Some(OP_TOKEN), "/admin/v1/pending"),
        get(Some(OP_TOKEN), &format!("/admin/v1/actions/{ID1}")),
        post(
            Some(OP_TOKEN),
            &format!("/admin/v1/actions/{ID1}/approve"),
            Some(json!({"action_hash": HASH1})),
        ),
        post(
            Some(OP_TOKEN),
            &format!("/admin/v1/actions/{ID1}/deny"),
            None,
        ),
        post(Some(OP_TOKEN), "/admin/v1/stop", None),
        post(Some(OP_TOKEN), "/admin/v1/resume", None),
        post(
            Some(OP_TOKEN),
            "/admin/v1/freeze",
            Some(json!({"for": "1h"})),
        ),
        post(Some(OP_TOKEN), "/admin/v1/unfreeze", None),
        get(Some(OP_TOKEN), "/admin/v1/audit/head"),
        get(Some(OP_TOKEN), "/admin/v1/audit/records/42"),
    ] {
        assert_error(send(&app, req).await, 503, "not_ready").await;
    }
    assert!(api.decisions.lock().unwrap().is_empty());
    let v = body_json(send(&app, get(Some(OP_TOKEN), "/admin/v1/status")).await).await;
    assert_eq!(v["recovery_mode"], "chain_broken");
    assert_eq!(
        send(&app, post(Some(OP_TOKEN), "/admin/v1/audit/verify", None))
            .await
            .status()
            .as_u16(),
        200
    );
    assert_eq!(
        send(
            &app,
            post(Some(OP_TOKEN), "/admin/v1/audit/accept-loss", None)
        )
        .await
        .status()
        .as_u16(),
        200
    );
}

#[tokio::test]
async fn ui_code_only_when_bound_to_loopback() {
    let api = MockApi::new();
    let app = admin(api.clone());
    let v = body_json(send(&app, post(Some(OP_TOKEN), "/admin/v1/ui/code", None)).await).await;
    let code = v["code"].as_str().unwrap();
    assert_eq!(code.len(), 52);
    assert_eq!(
        v["url"],
        format!("http://127.0.0.1:8081/ui/login?code={code}")
    );
    assert_eq!(v["expires_in_seconds"], 60);

    let bind: SocketAddr = "0.0.0.0:8081".parse().unwrap();
    let exposed = with_peer(router(AdminState::new(
        api,
        Arc::new(authenticator()),
        bind,
    )));
    assert_error(
        send(&exposed, post(Some(OP_TOKEN), "/admin/v1/ui/code", None)).await,
        404,
        "not_found",
    )
    .await;
    let resp = send(
        &exposed,
        Request::get("/ui/login?code=x")
            .header("host", "127.0.0.1:8081")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 404);
}

#[tokio::test]
async fn admin_failed_auth_limit_is_separate_from_the_agent_listener() {
    use guard_server::auth::{Authenticator, TokenTable};
    use guard_server::http_api::{AgentState, router as agent_router};
    use std::time::Duration;
    let api = MockApi::new();
    let auth = Arc::new(Authenticator::with_limits(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::from_tokens([(principal("operator:alice"), OP_TOKEN)]),
        1000,
        2,
        Duration::from_secs(60),
    ));
    let agent = with_peer(agent_router(AgentState::new(api.clone(), auth.clone())));
    let bind: SocketAddr = "127.0.0.1:8081".parse().unwrap();
    let adm = with_peer(router(AdminState::new(api, auth, bind)));
    for _ in 0..3 {
        send(&agent, get(Some("ogd_agent_bad"), "/v1/version")).await;
    }
    assert_error(
        send(&agent, get(Some("ogd_agent_bad"), "/v1/version")).await,
        429,
        "rate_limited",
    )
    .await;
    // A valid credential still gets through: the limit only slows down failures.
    assert_eq!(
        send(&agent, get(Some(AGENT_TOKEN), "/v1/version"))
            .await
            .status()
            .as_u16(),
        200
    );
    // The operator can still reach STOP.
    assert_eq!(
        send(&adm, post(Some(OP_TOKEN), "/admin/v1/stop", None))
            .await
            .status()
            .as_u16(),
        200
    );
}

#[tokio::test]
async fn unauthenticated_traffic_cannot_hold_off_stop() {
    use guard_server::auth::{Authenticator, TokenTable};
    use std::time::Duration;
    let api = MockApi::new();
    let auth = Arc::new(Authenticator::with_limits(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::from_tokens([(principal("operator:alice"), OP_TOKEN)]),
        1000,
        2,
        Duration::from_secs(60),
    ));
    let bind: SocketAddr = "127.0.0.1:8081".parse().unwrap();
    let adm = with_peer(router(AdminState::new(api, auth, bind)));
    // Blind requests from the same address as the operator (every port-forward is 127.0.0.1).
    for _ in 0..5 {
        send(&adm, post(None, "/admin/v1/stop", None)).await;
        send(&adm, post(Some(AGENT_TOKEN), "/admin/v1/stop", None)).await;
    }
    assert_error(
        send(&adm, post(Some("ogd_op_bad"), "/admin/v1/stop", None)).await,
        429,
        "rate_limited",
    )
    .await;
    assert_eq!(
        send(&adm, post(Some(OP_TOKEN), "/admin/v1/stop", None))
            .await
            .status()
            .as_u16(),
        200
    );
}
