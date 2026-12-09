//! Security review (area `auth`): tests that pass while asserting a behaviour the review reports.
//! Each `finding_*` test documents one finding listed in docs/SECURITY-REVIEW.md; each `probe_*` test documents
//! something that was attacked and held.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod http_support;

use async_trait::async_trait;
use axum::Router;
use axum::body::Body;
use axum::http::{HeaderMap, Request};
use guard_server::admin::{AdminState, router as admin_router};
use guard_server::api::ApiError;
use guard_server::auth::{Authenticator, Listener, TokenReviewStatus, TokenReviewer, TokenTable};
use guard_server::http_api::{self, AgentState, router as agent_router};
use http_support::*;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

/// The limiter keeps at most this many keys (`MAX_LIMITER_KEYS` in auth.rs, private).
const LIMITER_KEYS: u32 = 16_384;

fn bearer(token: &str) -> HeaderMap {
    let mut h = HeaderMap::new();
    h.insert("authorization", format!("Bearer {token}").parse().unwrap());
    h
}

fn get(token: Option<&str>, uri: &str) -> Request<Body> {
    let mut b = Request::get(uri);
    if let Some(t) = token {
        b = b.header("authorization", format!("Bearer {t}"));
    }
    b.body(Body::empty()).unwrap()
}

/// A TokenReview that counts its calls. With `per_token_identity` every distinct bearer is a
/// distinct, valid ServiceAccount (`system:serviceaccount:tenant:<bearer>`); without it nothing is
/// authenticated.
struct Reviewer {
    calls: AtomicUsize,
    per_token_identity: bool,
}

#[async_trait]
impl TokenReviewer for Reviewer {
    async fn review(&self, token: &str, audience: &str) -> Result<TokenReviewStatus, String> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        if !self.per_token_identity {
            return Ok(TokenReviewStatus::default());
        }
        Ok(TokenReviewStatus {
            authenticated: true,
            username: Some(format!("system:serviceaccount:tenant:{token}")),
            audiences: vec![audience.to_string()],
        })
    }
}

// ------------------------------------------------------------------------------------------------
// AUTH-2: the limiter's key table
// ------------------------------------------------------------------------------------------------

/// The failed-authentication limit (API.md section 2: 30 per minute per source address, "applied
/// before any TokenReview") stops existing for every new source address once the limiter holds
/// 16,384 live keys: `record_failure` drops the `Err` of `WindowLimiter::hit`, and `check` answers
/// `Ok` for a key it does not hold. Such an address is never answered 429 and every one of its
/// bearers is sent to TokenReview.
#[tokio::test]
async fn finding_failed_auth_limit_is_off_for_new_addresses_once_the_table_is_full() {
    let reviewer = Arc::new(Reviewer {
        calls: AtomicUsize::new(0),
        per_token_identity: false,
    });
    let auth = Authenticator::with_limits(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::default(),
        1000,
        3,
        Duration::from_secs(60),
    )
    .with_serviceaccount(reviewer.clone(), "odys-guard");

    // Baseline: the limit works for one address (3 failures, then 429 and no TokenReview).
    let a = Some(IpAddr::V4(Ipv4Addr::new(192, 0, 2, 1)));
    for _ in 0..3 {
        let r = auth
            .authenticate(Listener::Agent, &bearer("eyJ.not.valid"), a)
            .await;
        assert_eq!(r, Err(ApiError::Unauthenticated));
    }
    let r = auth
        .authenticate(Listener::Agent, &bearer("eyJ.not.valid"), a)
        .await;
    assert!(matches!(r, Err(ApiError::RateLimited { .. })), "{r:?}");
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 3);

    // One failure from each of 16,384 other addresses inside the window (no TokenReview: `ogd_`).
    for i in 0..LIMITER_KEYS {
        let ip = Some(IpAddr::V4(Ipv4Addr::from(0x0a00_0000 + i)));
        let r = auth
            .authenticate(Listener::Agent, &bearer("ogd_agent_wrong"), ip)
            .await;
        assert_eq!(r, Err(ApiError::Unauthenticated));
    }
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 3);

    // A new address: 200 failures, never 429, and every bearer reaches TokenReview. Expected by
    // the documented limit: 3 x 401, then 429, and 3 TokenReviews.
    let b = Some(IpAddr::V4(Ipv4Addr::new(198, 51, 100, 7)));
    for n in 0..200 {
        let r = auth
            .authenticate(Listener::Agent, &bearer("eyJ.not.valid"), b)
            .await;
        assert_eq!(r, Err(ApiError::Unauthenticated), "attempt {n}");
    }
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 3 + 200);
}

/// The same table bound on the per-principal request limiter fails the other way: once 16,384
/// principals have a live window, a principal without one is answered 429 for the rest of the
/// window, whatever its own rate. With ServiceAccount authentication on, every ServiceAccount
/// whose token carries Guard's audience is a principal (listed in the policy or not), so whoever can
/// mint such tokens for many ServiceAccounts locks every other agent out.
#[tokio::test]
async fn finding_request_limiter_table_full_locks_out_a_configured_agent() {
    let reviewer = Arc::new(Reviewer {
        calls: AtomicUsize::new(0),
        per_token_identity: true,
    });
    let auth = Authenticator::new(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::default(),
    )
    .with_serviceaccount(reviewer.clone(), "odys-guard");
    let api = MockApi::new();
    let app = with_peer(agent_router(AgentState::new(api, Arc::new(auth))));

    // 16,384 ServiceAccounts make one request each (all from one address; none of them fails).
    for i in 0..LIMITER_KEYS {
        let resp = send(&app, get(Some(&format!("sa-{i}")), "/v1/version")).await;
        assert_eq!(resp.status().as_u16(), 200, "sa-{i}");
    }
    // The configured agent's first request of the minute, with its valid token.
    let resp = send(&app, get(Some(AGENT_TOKEN), "/v1/version")).await;
    assert_eq!(
        resp.headers()["retry-after"].to_str().unwrap(),
        "60",
        "retry-after"
    );
    assert_error(resp, 429, "rate_limited").await;
}

/// How an unprivileged local process gets as many source addresses as it wants on a loopback
/// listener (the admin listener always, the agent listener in the local shape): it binds its client
/// socket to any address of 127.0.0.0/8. Each one has its own failed-authentication budget, so the
/// "30 per minute" of API.md section 2 is 30 per minute times 16 million there, and the 16,384 keys
/// of the test above are a loop.
#[tokio::test]
async fn finding_each_loopback_source_address_has_its_own_failed_auth_budget() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let auth = Arc::new(Authenticator::with_limits(
        TokenTable::default(),
        TokenTable::from_tokens([(principal("operator:alice"), OP_TOKEN)]),
        1000,
        2,
        Duration::from_secs(60),
    ));
    let admin_l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let admin_addr = admin_l.local_addr().unwrap();
    tokio::spawn(http_api::serve(
        admin_l,
        admin_router(AdminState::new(MockApi::new(), auth, admin_addr)),
        http_api::ConnLimits::ADMIN,
    ));
    async fn guess(from: Ipv4Addr, to: SocketAddr) -> String {
        let sock = tokio::net::TcpSocket::new_v4().unwrap();
        sock.bind(SocketAddr::from((from, 0))).unwrap();
        let mut c = sock.connect(to).await.unwrap();
        c.write_all(
            b"POST /admin/v1/resume HTTP/1.1\r\nHost: 127.0.0.1\r\n\
              Authorization: Bearer ogd_op_guess\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
        )
        .await
        .unwrap();
        let mut buf = Vec::new();
        c.read_to_end(&mut buf).await.unwrap();
        String::from_utf8_lossy(&buf)[..12].to_string()
    }
    let one = Ipv4Addr::new(127, 0, 0, 1);
    assert_eq!(guess(one, admin_addr).await, "HTTP/1.1 401");
    assert_eq!(guess(one, admin_addr).await, "HTTP/1.1 401");
    assert_eq!(guess(one, admin_addr).await, "HTTP/1.1 429");
    // The same process, limited a moment ago, from other loopback addresses: never limited.
    for i in 2..=40u8 {
        let from = Ipv4Addr::new(127, 0, 0, i);
        assert_eq!(guess(from, admin_addr).await, "HTTP/1.1 401", "{from}");
        assert_eq!(guess(from, admin_addr).await, "HTTP/1.1 401", "{from}");
    }
}

// ------------------------------------------------------------------------------------------------
// AUTH-3: TokenReview is not bounded by the request rate limit
// ------------------------------------------------------------------------------------------------

/// The per-principal request limit is checked after authentication, and a ServiceAccount token is
/// authenticated by a TokenReview every time (nothing is cached). A principal over its limit still
/// costs the API server one TokenReview per request: the only bound on TokenReviews is the
/// failed-authentication limit, which a valid token never touches.
#[tokio::test]
async fn finding_token_review_is_sent_for_requests_over_the_rate_limit() {
    let reviewer = Arc::new(Reviewer {
        calls: AtomicUsize::new(0),
        per_token_identity: true,
    });
    let auth = Authenticator::with_limits(
        TokenTable::default(),
        TokenTable::default(),
        2,
        30,
        Duration::from_secs(60),
    )
    .with_serviceaccount(reviewer.clone(), "odys-guard");
    let app = with_peer(agent_router(AgentState::new(
        MockApi::new(),
        Arc::new(auth),
    )));
    let mut ok = 0;
    let mut limited = 0;
    for _ in 0..500 {
        match send(&app, get(Some("unlisted-sa"), "/v1/version"))
            .await
            .status()
            .as_u16()
        {
            200 => ok += 1,
            429 => limited += 1,
            other => panic!("unexpected status {other}"),
        }
    }
    assert_eq!((ok, limited), (2, 498));
    // Expected if the limit bounded the cost: 2 (or a few). Actual: one per request.
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 500);
}

/// The other side of "the failed-authentication limit is applied before any TokenReview": a valid
/// ServiceAccount token is refused (429, no TokenReview) while its source address is over the
/// limit, and anybody who shares that address (another container of the pod, anything behind the
/// same SNAT or load balancer) puts it there with 30 bad bearers a minute, no token needed. A static
/// `ogd_agent_` token from the same address is not affected.
#[tokio::test]
async fn finding_serviceaccount_agent_is_locked_out_by_failures_from_its_source_address() {
    let reviewer = Arc::new(Reviewer {
        calls: AtomicUsize::new(0),
        per_token_identity: true,
    });
    let auth = Authenticator::new(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::default(),
    )
    .with_serviceaccount(reviewer.clone(), "odys-guard");
    let app = with_peer(agent_router(AgentState::new(
        MockApi::new(),
        Arc::new(auth),
    )));
    // The ServiceAccount agent works.
    let resp = send(&app, get(Some("odys-brain"), "/v1/version")).await;
    assert_eq!(resp.status().as_u16(), 200);
    // 30 requests without any credential from the same source address.
    for _ in 0..30 {
        let resp = send(&app, get(None, "/v1/version")).await;
        assert_eq!(resp.status().as_u16(), 401);
    }
    // The ServiceAccount agent's valid token is now refused for the rest of the minute.
    let reviews = reviewer.calls.load(Ordering::SeqCst);
    let resp = send(&app, get(Some("odys-brain"), "/v1/version")).await;
    assert_error(resp, 429, "rate_limited").await;
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), reviews);
    // A static agent token from that address still gets through.
    let resp = send(&app, get(Some(AGENT_TOKEN), "/v1/version")).await;
    assert_eq!(resp.status().as_u16(), 200);
}

// ------------------------------------------------------------------------------------------------
// AUTH-5: what the admin listener serves in recovery mode
// ------------------------------------------------------------------------------------------------

/// SECURITY.md section 5.6 and the module comment of admin.rs: in recovery mode the admin listener
/// serves only status, audit verify and accept-loss. `POST /admin/v1/ui/code` is served as well, and
/// the code opens a page session (which then decides nothing).
#[tokio::test]
async fn finding_ui_code_and_page_login_are_served_in_recovery_mode() {
    let api = MockApi::new();
    *api.recovery.lock().unwrap() = Some("chain_broken".into());
    let bind: SocketAddr = "127.0.0.1:8081".parse().unwrap();
    let app = with_peer(admin_router(AdminState::new(
        api,
        Arc::new(authenticator()),
        bind,
    )));
    let req = Request::post("/admin/v1/ui/code")
        .header("authorization", format!("Bearer {OP_TOKEN}"))
        .body(Body::empty())
        .unwrap();
    let resp = send(&app, req).await;
    assert_eq!(resp.status().as_u16(), 200); // the doc says 503 not_ready
    let code = body_json(resp).await["code"].as_str().unwrap().to_string();
    let resp = send(
        &app,
        Request::get(format!("/ui/login?code={code}"))
            .header("host", "127.0.0.1:8081")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    assert!(resp.headers().contains_key("set-cookie"));
}

// ------------------------------------------------------------------------------------------------
// Probes: attacked and held
// ------------------------------------------------------------------------------------------------

fn admin_app(api: Arc<MockApi>, auth: Authenticator) -> Router {
    let bind: SocketAddr = "127.0.0.1:8081".parse().unwrap();
    with_peer(admin_router(AdminState::new(api, Arc::new(auth), bind)))
}

/// No spelling of a requester credential is accepted on the admin listener, and a ServiceAccount
/// token presented there is never sent to TokenReview.
#[tokio::test]
async fn probe_no_requester_credential_is_accepted_on_the_admin_listener() {
    let reviewer = Arc::new(Reviewer {
        calls: AtomicUsize::new(0),
        per_token_identity: true,
    });
    // A high failure limit, so that every answer below is the refusal itself and not a 429.
    let auth = Authenticator::with_limits(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::from_tokens([(principal("operator:alice"), OP_TOKEN)]),
        1000,
        100_000,
        Duration::from_secs(60),
    )
    .with_serviceaccount(reviewer.clone(), "odys-guard");
    let api = MockApi::new();
    let app = admin_app(api.clone(), auth);
    let upper = AGENT_TOKEN.to_uppercase();
    let op_prefixed_agent = format!("ogd_op_{AGENT_TOKEN}");
    let padded = format!("{OP_TOKEN}%20");
    for (token, status) in [
        (AGENT_TOKEN, 403),
        (upper.as_str(), 401),
        (op_prefixed_agent.as_str(), 401),
        ("eyJ.sa.token", 401),
        ("odys-brain", 401),
        (padded.as_str(), 401),
        (
            "OGD_OP_cccccccccccccccccccccccccccccccccccccccccccccccccccc",
            401,
        ),
    ] {
        for (method, path) in [
            ("POST", "/admin/v1/stop"),
            ("POST", "/admin/v1/resume"),
            ("POST", "/admin/v1/audit/accept-loss"),
            ("POST", "/admin/v1/ui/code"),
            ("GET", "/admin/v1/pending"),
            ("GET", "/admin/v1/status"),
            ("HEAD", "/admin/v1/status"),
            ("OPTIONS", "/admin/v1/stop"),
            ("DELETE", "/admin/v1/stop"),
        ] {
            let req = Request::builder()
                .method(method)
                .uri(path)
                .header("authorization", format!("Bearer {token}"))
                .header("x-http-method-override", "GET")
                .body(Body::empty())
                .unwrap();
            let resp = send(&app, req).await;
            assert_eq!(resp.status().as_u16(), status, "{method} {path} {token}");
        }
    }
    // Two Authorization headers, the valid one first or second: refused.
    let req = Request::post("/admin/v1/stop")
        .header("authorization", format!("Bearer {OP_TOKEN}"))
        .header("authorization", format!("Bearer {AGENT_TOKEN}"))
        .body(Body::empty())
        .unwrap();
    assert_eq!(send(&app, req).await.status().as_u16(), 401);
    assert!(api.calls.lock().unwrap().is_empty());
    assert_eq!(reviewer.calls.load(Ordering::SeqCst), 0);
}

/// No operator endpoint and no page route answers on the agent listener, whatever the path
/// spelling, and an operator token is refused there before any lookup.
#[tokio::test]
async fn probe_no_operator_route_on_the_agent_listener() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "x"));
    let app = with_peer(agent_router(AgentState::new(
        api.clone(),
        Arc::new(authenticator()),
    )));
    for token in [AGENT_TOKEN, OP_TOKEN] {
        for (method, path) in [
            ("POST", "/admin/v1/stop".to_string()),
            ("POST", "/admin/v1/resume".to_string()),
            ("POST", "//admin/v1/resume".to_string()),
            ("POST", "/v1/../admin/v1/resume".to_string()),
            ("POST", "/v1/actions/../../admin/v1/resume".to_string()),
            ("POST", "/admin/v1/audit/accept-loss".to_string()),
            ("POST", "/admin/v1/ui/code".to_string()),
            ("GET", "/admin/v1/pending".to_string()),
            ("GET", "/admin/v1/status".to_string()),
            ("GET", "/ui/login?code=x".to_string()),
            ("POST", "/ui/approve".to_string()),
            ("POST", format!("/v1/actions/{ID1}/approve")),
            ("POST", format!("/admin/v1/actions/{ID1}/approve")),
            ("POST", format!("/v1/actions/{ID1}%2Fapprove")),
        ] {
            let req = Request::builder()
                .method(method)
                .uri(path.as_str())
                .header("authorization", format!("Bearer {token}"))
                .header("host", "127.0.0.1:8081")
                .header("content-type", "application/json")
                .body(Body::from(format!("{{\"action_hash\":\"{HASH1}\"}}")))
                .unwrap();
            let status = send(&app, req).await.status().as_u16();
            assert!(
                matches!(status, 403..=405),
                "{method} {path} with {token}: {status}"
            );
        }
    }
    assert!(api.decisions.lock().unwrap().is_empty());
    assert!(api.calls.lock().unwrap().is_empty());
}

/// TokenReview answers that must not authenticate: an error, `authenticated: false` with a
/// username, the right user without the audience, and usernames that are not exactly
/// `system:serviceaccount:<ns>:<name>` (colons, case, `agent:`/`operator:` look-alikes).
#[tokio::test]
async fn probe_token_review_answers_that_must_not_authenticate() {
    struct Fixed(Result<TokenReviewStatus, String>);
    #[async_trait]
    impl TokenReviewer for Fixed {
        async fn review(&self, _: &str, _: &str) -> Result<TokenReviewStatus, String> {
            self.0.clone()
        }
    }
    let st = |authenticated: bool, user: &str, aud: &[&str]| TokenReviewStatus {
        authenticated,
        username: Some(user.to_string()),
        audiences: aud.iter().map(|s| s.to_string()).collect(),
    };
    let sa = "system:serviceaccount:ops:odys-brain";
    for answer in [
        Err("the API server is unreachable".to_string()),
        Ok(st(false, sa, &["odys-guard"])),
        Ok(st(true, sa, &[])),
        Ok(st(true, sa, &["https://kubernetes.default.svc"])),
        Ok(st(true, sa, &["odys-guard "])),
        Ok(st(
            true,
            "system:serviceaccount:ops:odys:brain",
            &["odys-guard"],
        )),
        Ok(st(true, "system:serviceaccount:ops", &["odys-guard"])),
        Ok(st(
            true,
            "system:serviceaccount:Ops:odys-brain",
            &["odys-guard"],
        )),
        Ok(st(
            true,
            "system:serviceaccount::odys-brain",
            &["odys-guard"],
        )),
        Ok(st(
            true,
            "System:ServiceAccount:ops:odys-brain",
            &["odys-guard"],
        )),
        Ok(st(true, "agent:odys", &["odys-guard"])),
        Ok(st(true, "operator:alice", &["odys-guard"])),
        Ok(st(true, "system:node:worker-1", &["odys-guard"])),
        Ok(st(true, "kubernetes-admin", &["odys-guard"])),
        Ok(TokenReviewStatus {
            authenticated: true,
            username: None,
            audiences: vec!["odys-guard".into()],
        }),
    ] {
        let auth = Authenticator::new(TokenTable::default(), TokenTable::default())
            .with_serviceaccount(Arc::new(Fixed(answer.clone())), "odys-guard");
        let r = auth
            .authenticate(Listener::Agent, &bearer("eyJ.sa.token"), None)
            .await;
        assert_eq!(r, Err(ApiError::Unauthenticated), "{answer:?}");
    }
}

/// Tokens files: nothing authenticates with an empty file, an empty bearer or an all-zero hash, and
/// a line that could make a class ambiguous fails the whole file.
#[tokio::test]
async fn probe_tokens_file_parsing_and_empty_tables() {
    use guard_server::auth::{TokenClass, token_hash};
    // Empty tables: nobody.
    let auth = Authenticator::new(TokenTable::default(), TokenTable::default());
    for token in ["", "ogd_agent_", "ogd_op_", "ogd_agent_x", "ogd_op_x", "x"] {
        for l in [Listener::Agent, Listener::Admin] {
            assert!(auth.authenticate(l, &bearer(token), None).await.is_err());
        }
    }
    let no_header = auth
        .authenticate(Listener::Admin, &HeaderMap::new(), None)
        .await;
    assert_eq!(no_header, Err(ApiError::Unauthenticated));
    // Comments, blank lines, two tokens for one principal: accepted.
    let h1 = token_hash("ogd_agent_one");
    let h2 = token_hash("ogd_agent_two");
    let ok = TokenTable::parse(
        &format!("# c\n\n  \nagent:odys {h1} # first\nagent:odys {h2}\n"),
        TokenClass::Agent,
    )
    .unwrap();
    assert_eq!(ok.lookup("ogd_agent_one"), Some(principal("agent:odys")));
    assert_eq!(ok.lookup("ogd_agent_two"), Some(principal("agent:odys")));
    assert_eq!(ok.lookup(""), None);
    // Refused files.
    for text in [
        "agent:odys sha256:".to_string(),
        "agent:odys sha256:00".to_string(),
        "agent:odys".to_string(),
        format!("agent:odys {h1} {h2}"),
        format!("agent:odys:x {h1}"),
        format!("operator:alice {h1}"),
        format!("sa:ops:brain {h1}"),
        format!("guard:compensation {h1}"),
        format!("agent:Odys {h1}"),
        format!("agent:odys {h1}\nagent:other {h1}"),
    ] {
        assert!(
            TokenTable::parse(&text, TokenClass::Agent).is_err(),
            "{text}"
        );
    }
    assert!(TokenTable::parse(&format!("agent:odys {h1}"), TokenClass::Operator).is_err());
}

/// X-Forwarded-For and Forwarded are not trusted for the failed-authentication limit.
#[tokio::test]
async fn probe_forwarded_headers_do_not_reset_the_failed_auth_limit() {
    let auth = Authenticator::with_limits(
        TokenTable::from_tokens([(principal("agent:odys"), AGENT_TOKEN)]),
        TokenTable::default(),
        1000,
        3,
        Duration::from_secs(60),
    );
    let app = with_peer(agent_router(AgentState::new(
        MockApi::new(),
        Arc::new(auth),
    )));
    let mut statuses = Vec::new();
    for i in 0..6 {
        let req = Request::get("/v1/version")
            .header("authorization", "Bearer ogd_agent_wrong")
            .header("x-forwarded-for", format!("203.0.113.{i}"))
            .header("forwarded", format!("for=203.0.113.{i}"))
            .header("x-real-ip", format!("203.0.113.{i}"))
            .body(Body::empty())
            .unwrap();
        statuses.push(send(&app, req).await.status().as_u16());
    }
    assert_eq!(statuses, [401, 401, 401, 429, 429, 429]);
}

/// Nothing an unauthenticated or agent-authenticated caller can read on the agent listener holds
/// token material, a token hash or a file path.
#[tokio::test]
async fn probe_agent_listener_answers_hold_no_credential_material() {
    let api = MockApi::new();
    let app = with_peer(agent_router(AgentState::new(
        api,
        Arc::new(authenticator()),
    )));
    let op_hash = guard_server::auth::token_hash(OP_TOKEN);
    let agent2_hash = guard_server::auth::token_hash(AGENT2_TOKEN);
    let mut seen = String::new();
    for (token, uri) in [
        (None, "/healthz"),
        (None, "/readyz"),
        (None, "/metrics"),
        (None, "/v1/version"),
        (Some(OP_TOKEN), "/v1/version"),
        (Some("ogd_agent_wrong"), "/v1/version"),
        (Some(AGENT_TOKEN), "/v1/version"),
        (Some(AGENT_TOKEN), "/v1/policy"),
        (Some(AGENT_TOKEN), "/v1/actions"),
        (Some(AGENT_TOKEN), "/v1/actions?x=ogd_op_secret"),
        (Some(AGENT_TOKEN), "/nope"),
    ] {
        let resp = send(&app, get(token, uri)).await;
        for (k, v) in resp.headers() {
            seen.push_str(&format!("{k}: {}\n", v.to_str().unwrap_or("")));
        }
        seen.push_str(&String::from_utf8_lossy(&body_bytes(resp).await));
    }
    // The metrics after the failures above.
    seen.push_str(&String::from_utf8_lossy(
        &body_bytes(send(&app, get(None, "/metrics")).await).await,
    ));
    for needle in [
        OP_TOKEN,
        AGENT_TOKEN,
        AGENT2_TOKEN,
        "ogd_",
        &op_hash[7..],
        &agent2_hash[7..],
        "operator:",
        "agent:other",
        "/etc/",
        "/var/",
    ] {
        assert!(!seen.contains(needle), "answers contain {needle:?}");
    }
}

// ------------------------------------------------------------------------------------------------
// AUTH-6: a token cannot be revoked without restarting Guard
// ------------------------------------------------------------------------------------------------

/// The tokens files are read once, in `Authenticator::from_config` at start. Removing a principal's
/// line (the way to revoke a stolen token: the chart mounts the files from a Secret the operator
/// owns, and the kubelet updates the mounted file) changes nothing in a running Guard: the removed
/// token keeps authenticating, on the admin listener too, and a newly added one is refused. Nothing
/// restarts the pod when that Secret changes (the pod's `checksum/config` annotation covers only the
/// chart's ConfigMaps), and no document says a restart is needed.
#[tokio::test]
async fn finding_a_token_removed_from_the_tokens_file_stays_valid_until_restart() {
    use guard_server::auth::token_line;
    let dir = tempfile::tempdir().unwrap();
    let agents = dir.path().join("agents");
    let operators = dir.path().join("operators");
    std::fs::write(
        &agents,
        format!("{}\n", token_line(&principal("agent:odys"), AGENT_TOKEN)),
    )
    .unwrap();
    std::fs::write(
        &operators,
        format!("{}\n", token_line(&principal("operator:alice"), OP_TOKEN)),
    )
    .unwrap();
    let cfg_path = dir.path().join("server.yaml");
    std::fs::write(
        &cfg_path,
        format!(
            "state_dir: {}\ntokens:\n  agents_file: {}\n  operators_file: {}\n",
            dir.path().display(),
            agents.display(),
            operators.display()
        ),
    )
    .unwrap();
    let cfg = guard_server::config::load_config(&cfg_path).unwrap();
    let auth = Authenticator::from_config(&cfg, None).unwrap();
    let peer = Some(IpAddr::V4(Ipv4Addr::new(10, 0, 0, 1)));
    assert_eq!(
        auth.authenticate(Listener::Agent, &bearer(AGENT_TOKEN), peer)
            .await,
        Ok(principal("agent:odys"))
    );

    // The operator revokes both tokens and issues a new agent token.
    std::fs::write(
        &agents,
        format!("{}\n", token_line(&principal("agent:odys"), AGENT2_TOKEN)),
    )
    .unwrap();
    std::fs::write(&operators, "# alice's token was stolen: removed\n").unwrap();

    // The running Guard still accepts the revoked tokens and refuses the new one.
    assert_eq!(
        auth.authenticate(Listener::Agent, &bearer(AGENT_TOKEN), peer)
            .await,
        Ok(principal("agent:odys"))
    );
    assert_eq!(
        auth.authenticate(Listener::Admin, &bearer(OP_TOKEN), peer)
            .await,
        Ok(principal("operator:alice"))
    );
    assert_eq!(
        auth.authenticate(Listener::Agent, &bearer(AGENT2_TOKEN), peer)
            .await,
        Err(ApiError::Unauthenticated)
    );
    // Only a new process reads the files again.
    let restarted = Authenticator::from_config(&cfg, None).unwrap();
    assert_eq!(
        restarted
            .authenticate(Listener::Admin, &bearer(OP_TOKEN), peer)
            .await,
        Err(ApiError::Unauthenticated)
    );
}
