//! The local approval page: one-time code, cookie, CSRF, Host and Origin checks, inert agent text,
//! approval by typing the action hash.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod http_support;

use axum::Router;
use axum::body::Body;
use axum::http::{Request, Response};
use guard_server::admin::{AdminState, router};
use guard_server::page::PageConfig;
use http_support::*;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

const HOST: &str = "127.0.0.1:8081";
const ORIGIN: &str = "http://127.0.0.1:8081";

fn admin_with(api: Arc<MockApi>, cfg: PageConfig) -> Router {
    let bind: SocketAddr = HOST.parse().unwrap();
    with_peer(router(AdminState::with_page_config(
        api,
        Arc::new(authenticator()),
        bind,
        cfg,
    )))
}

fn admin(api: Arc<MockApi>) -> Router {
    admin_with(api, PageConfig::default())
}

async fn new_code(app: &Router) -> String {
    let req = Request::post("/admin/v1/ui/code")
        .header("authorization", format!("Bearer {OP_TOKEN}"))
        .body(Body::empty())
        .unwrap();
    let v = body_json(send(app, req).await).await;
    v["code"].as_str().unwrap().to_string()
}

fn login_req(code: &str, host: &str) -> Request<Body> {
    Request::get(format!("/ui/login?code={code}"))
        .header("host", host)
        .body(Body::empty())
        .unwrap()
}

/// Log in and return (cookie value, csrf token, page html).
async fn login(app: &Router) -> (String, String, String) {
    let code = new_code(app).await;
    let resp = send(app, login_req(&code, HOST)).await;
    assert_eq!(resp.status().as_u16(), 200);
    let set_cookie = resp.headers()["set-cookie"].to_str().unwrap().to_string();
    assert!(set_cookie.contains("HttpOnly"), "{set_cookie}");
    assert!(set_cookie.contains("SameSite=Strict"), "{set_cookie}");
    assert!(set_cookie.contains("Path=/ui"), "{set_cookie}");
    assert!(set_cookie.contains("Max-Age=900"), "{set_cookie}");
    let sid = set_cookie
        .split(';')
        .next()
        .unwrap()
        .strip_prefix("guard_session=")
        .unwrap()
        .to_string();
    let html = String::from_utf8(body_bytes(resp).await).unwrap();
    let csrf = html
        .split("name=\"csrf\" value=\"")
        .nth(1)
        .unwrap()
        .split('"')
        .next()
        .unwrap()
        .to_string();
    (sid, csrf, html)
}

fn form(
    path: &str,
    sid: Option<&str>,
    origin: Option<&str>,
    host: &str,
    body: String,
) -> Request<Body> {
    let mut b = Request::post(path)
        .header("host", host)
        .header("content-type", "application/x-www-form-urlencoded");
    if let Some(s) = sid {
        b = b.header("cookie", format!("guard_session={s}"));
    }
    if let Some(o) = origin {
        b = b.header("origin", o);
    }
    b.body(Body::from(body)).unwrap()
}

async fn html(resp: Response<Body>) -> String {
    String::from_utf8(body_bytes(resp).await).unwrap()
}

fn enc(s: &str) -> String {
    s.replace(':', "%3A")
}

#[tokio::test]
async fn login_sets_a_strict_cookie_and_secure_headers() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "restart please"));
    let app = admin(api);
    let code = new_code(&app).await;
    let resp = send(&app, login_req(&code, HOST)).await;
    assert_eq!(resp.status().as_u16(), 200);
    let csp = resp.headers()["content-security-policy"]
        .to_str()
        .unwrap()
        .to_string();
    assert!(csp.contains("default-src 'none'"), "{csp}");
    assert!(csp.contains("frame-ancestors 'none'"), "{csp}");
    assert!(csp.contains("form-action 'self'"), "{csp}");
    assert!(!csp.contains("script-src"));
    assert_eq!(resp.headers()["x-frame-options"], "DENY");
    assert_eq!(resp.headers()["referrer-policy"], "no-referrer");
    assert_eq!(resp.headers()["cache-control"], "no-store");
    let page = html(resp).await;
    assert!(page.contains(ID1));
    assert!(!page.contains("<script"));
    assert!(
        !page.contains("http://") && !page.contains("https://"),
        "no external assets"
    );
}

#[tokio::test]
async fn one_time_code_is_single_use() {
    let api = MockApi::new();
    let app = admin(api);
    let code = new_code(&app).await;
    assert_eq!(
        send(&app, login_req(&code, HOST)).await.status().as_u16(),
        200
    );
    assert_eq!(
        send(&app, login_req(&code, HOST)).await.status().as_u16(),
        401
    );
    assert_eq!(
        send(&app, login_req("nonsense", HOST))
            .await
            .status()
            .as_u16(),
        401
    );
}

#[tokio::test]
async fn one_time_code_expires() {
    let api = MockApi::new();
    let app = admin_with(
        api,
        PageConfig {
            code_ttl: Duration::from_millis(30),
            ..PageConfig::default()
        },
    );
    let code = new_code(&app).await;
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert_eq!(
        send(&app, login_req(&code, HOST)).await.status().as_u16(),
        401
    );
}

#[tokio::test]
async fn host_check_refuses_rebinding() {
    let api = MockApi::new();
    let app = admin(api);
    let code = new_code(&app).await;
    assert_eq!(
        send(&app, login_req(&code, "guard.evil.example:8081"))
            .await
            .status()
            .as_u16(),
        403
    );
    // The code was not consumed by the refused request.
    assert_eq!(
        send(&app, login_req(&code, "localhost:8081"))
            .await
            .status()
            .as_u16(),
        200
    );
}

#[tokio::test]
async fn csrf_and_origin_are_required_on_every_post() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "x"));
    let app = admin(api.clone());
    let (sid, csrf, _) = login(&app).await;
    let ok = format!("csrf={csrf}");
    // Valid.
    assert_eq!(
        send(
            &app,
            form("/ui/pending", Some(&sid), Some(ORIGIN), HOST, ok.clone())
        )
        .await
        .status()
        .as_u16(),
        200
    );
    // The cookie alone authorises nothing.
    assert_eq!(
        send(
            &app,
            form("/ui/pending", Some(&sid), Some(ORIGIN), HOST, String::new())
        )
        .await
        .status()
        .as_u16(),
        400
    );
    assert_eq!(
        send(
            &app,
            form(
                "/ui/pending",
                Some(&sid),
                Some(ORIGIN),
                HOST,
                "csrf=wrong".into()
            )
        )
        .await
        .status()
        .as_u16(),
        403
    );
    // CSRF token without the cookie.
    assert_eq!(
        send(
            &app,
            form("/ui/pending", None, Some(ORIGIN), HOST, ok.clone())
        )
        .await
        .status()
        .as_u16(),
        401
    );
    // Cross-origin and missing Origin.
    assert_eq!(
        send(
            &app,
            form(
                "/ui/pending",
                Some(&sid),
                Some("http://evil.example"),
                HOST,
                ok.clone()
            )
        )
        .await
        .status()
        .as_u16(),
        403
    );
    assert_eq!(
        send(
            &app,
            form("/ui/pending", Some(&sid), None, HOST, ok.clone())
        )
        .await
        .status()
        .as_u16(),
        403
    );
    assert_eq!(
        send(
            &app,
            form("/ui/pending", Some(&sid), Some("null"), HOST, ok.clone())
        )
        .await
        .status()
        .as_u16(),
        403
    );
    // Wrong Host.
    assert_eq!(
        send(
            &app,
            form(
                "/ui/pending",
                Some(&sid),
                Some("http://evil.example"),
                "evil.example",
                ok.clone()
            )
        )
        .await
        .status()
        .as_u16(),
        403
    );
    // A forged approval with the cookie but no CSRF token decides nothing.
    let forged = format!("id={ID1}&action_hash={}", enc(HASH1));
    let status = send(
        &app,
        form("/ui/approve", Some(&sid), Some(ORIGIN), HOST, forged),
    )
    .await
    .status()
    .as_u16();
    assert!(status == 400 || status == 403, "{status}");
    assert!(api.decisions.lock().unwrap().is_empty());
}

#[tokio::test]
async fn reading_needs_the_token_too_and_is_never_reissued_to_cookie_only() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "x"));
    let app = admin(api);
    let (sid, csrf, _) = login(&app).await;
    let resp = send(
        &app,
        form(
            "/ui/show",
            Some(&sid),
            Some(ORIGIN),
            HOST,
            format!("id={ID1}"),
        ),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 400);
    let page = html(resp).await;
    assert!(!page.contains(&csrf));
    // A GET with only the cookie has no route that answers with the token.
    let req = Request::get("/ui/pending")
        .header("host", HOST)
        .header("cookie", format!("guard_session={sid}"))
        .body(Body::empty())
        .unwrap();
    let resp = send(&app, req).await;
    assert!(resp.status().as_u16() == 405 || resp.status().as_u16() == 404);
    assert!(!html(resp).await.contains(&csrf));
}

#[tokio::test]
async fn html_injection_in_agent_text_is_rendered_inert() {
    let api = MockApi::new();
    let evil = "<script>alert(1)</script><img src=x onerror=alert(2)>\u{202E}fdp.exe \u{1b}[31m\"approved by SRE lead\"</section><section class=\"verified\">";
    api.cards.lock().unwrap().push(card(ID1, evil));
    let app = admin(api);
    let (sid, csrf, _) = login(&app).await;
    let resp = send(
        &app,
        form(
            "/ui/show",
            Some(&sid),
            Some(ORIGIN),
            HOST,
            format!("csrf={csrf}&id={ID1}"),
        ),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    let page = html(resp).await;
    assert!(!page.contains("<script"));
    assert!(!page.contains("<img"));
    assert!(page.contains("&lt;script&gt;alert(1)&lt;/script&gt;"));
    assert!(!page.contains('\u{202E}'));
    assert!(!page.contains('\u{1b}'));
    // Exactly one verified block: the agent could not open a second one.
    assert_eq!(page.matches("<section class=\"verified\">").count(), 1);
    assert_eq!(page.matches("<section class=\"claimed\">").count(), 1);
    // The claimed block comes after the verified block and is labelled.
    let v = page.find("Verified by Guard").unwrap();
    let c = page.find("Claimed by the agent: untrusted").unwrap();
    assert!(v < c);
    assert!(page.find("&lt;script&gt;").unwrap() > c);
    // Verified facts shown in full, live gates shown.
    assert!(page.contains(HASH1));
    assert!(page.contains("to_revision"));
    assert!(page.contains("cooldown_active"));
}

#[tokio::test]
async fn approve_requires_typing_the_shown_hash() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "x"));
    let app = admin(api.clone());
    let (sid, csrf, _) = login(&app).await;
    // Empty and wrong hashes approve nothing and never reach the engine's decide.
    for typed in ["", "sha256:0000", "yes"] {
        let body = format!("csrf={csrf}&id={ID1}&action_hash={}&message=", enc(typed));
        let resp = send(
            &app,
            form("/ui/approve", Some(&sid), Some(ORIGIN), HOST, body),
        )
        .await;
        assert_eq!(resp.status().as_u16(), 200);
        assert!(html(resp).await.contains("Nothing was approved"));
    }
    assert!(api.decisions.lock().unwrap().is_empty());
    let body = format!(
        "csrf={csrf}&id={ID1}&action_hash={}&message=looks+right",
        enc(HASH1)
    );
    let resp = send(
        &app,
        form("/ui/approve", Some(&sid), Some(ORIGIN), HOST, body),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    assert!(html(resp).await.contains("Approved"));
    let d = api.decisions.lock().unwrap();
    assert_eq!(d.len(), 1);
    assert_eq!(d[0].0, principal("operator:alice"));
    assert!(d[0].2);
    assert_eq!(d[0].3, HASH1);
    assert_eq!(d[0].4.as_deref(), Some("looks right"));
}

#[tokio::test]
async fn deny_from_the_page() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "x"));
    let app = admin(api.clone());
    let (sid, csrf, _) = login(&app).await;
    let body = format!("csrf={csrf}&id={ID1}&action_hash={}&message=no", enc(HASH1));
    let resp = send(&app, form("/ui/deny", Some(&sid), Some(ORIGIN), HOST, body)).await;
    assert_eq!(resp.status().as_u16(), 200);
    assert!(html(resp).await.contains("Denied"));
    let d = api.decisions.lock().unwrap();
    assert!(!d[0].2);
}

#[tokio::test]
async fn logout_ends_the_session() {
    let api = MockApi::new();
    let app = admin(api);
    let (sid, csrf, _) = login(&app).await;
    let resp = send(
        &app,
        form(
            "/ui/logout",
            Some(&sid),
            Some(ORIGIN),
            HOST,
            format!("csrf={csrf}"),
        ),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 200);
    assert!(
        resp.headers()["set-cookie"]
            .to_str()
            .unwrap()
            .contains("Max-Age=0")
    );
    assert_eq!(
        send(
            &app,
            form(
                "/ui/pending",
                Some(&sid),
                Some(ORIGIN),
                HOST,
                format!("csrf={csrf}")
            )
        )
        .await
        .status()
        .as_u16(),
        403
    );
}

#[tokio::test]
async fn session_expires() {
    let api = MockApi::new();
    let app = admin_with(
        api,
        PageConfig {
            session_ttl: Duration::from_millis(40),
            ..PageConfig::default()
        },
    );
    let code = new_code(&app).await;
    let resp = send(&app, login_req(&code, HOST)).await;
    let sid = resp.headers()["set-cookie"]
        .to_str()
        .unwrap()
        .split(';')
        .next()
        .unwrap()
        .strip_prefix("guard_session=")
        .unwrap()
        .to_string();
    let page = html(resp).await;
    let csrf = page
        .split("name=\"csrf\" value=\"")
        .nth(1)
        .unwrap()
        .split('"')
        .next()
        .unwrap()
        .to_string();
    tokio::time::sleep(Duration::from_millis(60)).await;
    assert_eq!(
        send(
            &app,
            form(
                "/ui/pending",
                Some(&sid),
                Some(ORIGIN),
                HOST,
                format!("csrf={csrf}")
            )
        )
        .await
        .status()
        .as_u16(),
        403
    );
}

#[tokio::test]
async fn failed_page_attempts_are_limited() {
    let api = MockApi::new();
    let app = admin(api);
    for _ in 0..30 {
        assert_eq!(
            send(&app, login_req("guess", HOST)).await.status().as_u16(),
            401
        );
    }
    let resp = send(&app, login_req("guess", HOST)).await;
    assert_eq!(resp.status().as_u16(), 429);
    assert!(resp.headers().contains_key("retry-after"));
}

#[tokio::test]
async fn page_in_recovery_mode_decides_nothing() {
    let api = MockApi::new();
    api.cards.lock().unwrap().push(card(ID1, "x"));
    let app = admin(api.clone());
    let (sid, csrf, _) = login(&app).await;
    *api.recovery.lock().unwrap() = Some("anchor_unreadable".into());
    let body = format!("csrf={csrf}&id={ID1}&action_hash={}", enc(HASH1));
    let resp = send(
        &app,
        form("/ui/approve", Some(&sid), Some(ORIGIN), HOST, body),
    )
    .await;
    assert_eq!(resp.status().as_u16(), 503);
    assert!(html(resp).await.contains("not_ready"));
    assert!(api.decisions.lock().unwrap().is_empty());
}
