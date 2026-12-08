//! The admin listener (loopback): approvals, STOP, freezes, status, audit commands, the approval page.
//! Operator credentials only. The admin endpoints are an internal interface between the `guard` binary
//! and the server (API.md section 11).
//!
//! Routes (all JSON, `Authorization: Bearer ogd_op_…`):
//!
//! | method and path | body | answer |
//! |---|---|---|
//! | `GET /admin/v1/pending` | | `{"items": [ApprovalCard]}` |
//! | `GET /admin/v1/actions/{id}` | | `ApprovalCard` |
//! | `POST /admin/v1/actions/{id}/approve` | `{"action_hash", "message"?}` | action resource |
//! | `POST /admin/v1/actions/{id}/deny` | `{"action_hash"?, "message"?}` | action resource |
//! | `POST /admin/v1/stop` | `{"message"?}` | `GuardStatus` |
//! | `POST /admin/v1/resume` | `{}` or empty | `GuardStatus` |
//! | `POST /admin/v1/freeze` | `{"for": "2h", "message"?}` | `GuardStatus` |
//! | `POST /admin/v1/unfreeze` | `{}` or empty | `GuardStatus` |
//! | `GET /admin/v1/status` | | `GuardStatus` |
//! | `GET /admin/v1/audit/head` | | `{"head": {seq, hash} or null}` |
//! | `GET /admin/v1/audit/records/{seq}` | | the record |
//! | `POST /admin/v1/audit/verify` | `{}` or empty | `{"verified": true, "head": …}` |
//! | `POST /admin/v1/audit/accept-loss` | `{}` or empty | `GuardStatus` |
//! | `POST /admin/v1/ui/code` | `{}` or empty | `{"code", "path", "url", "expires_in_seconds"}` |
//!
//! An agent credential is refused here before anything else (403 `wrong_credential_class`). There is no
//! per-principal request rate limit on this listener, so `guard stop` always gets through; the failed
//! authentication limit applies, counted separately from the agent listener. In recovery mode only
//! `status`, `audit/verify` and `audit/accept-loss` are served; everything else answers 503 `not_ready`.
//! The approval page (`/ui/*`, [`crate::page`]) is mounted only when the listener is bound to loopback.

use crate::api::{ApiError, GuardApi};
use crate::auth::{Authenticator, Listener};
use crate::http_api::{
    HttpMetrics, error_response, is_action_id, is_json, peer_ip, read_body, refuse,
    security_headers,
};
use crate::page::{PageConfig, PageState};
use axum::Router;
use axum::body::Body;
use axum::extract::{Path, Request, State};
use axum::http::HeaderMap;
use axum::middleware::{self, Next};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Extension, Json};
use guard_core::principal::Principal;
use guard_core::request::parse_strict_json;
use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::json;
use std::net::SocketAddr;
use std::sync::Arc;

/// The largest admin request body.
pub const ADMIN_BODY_BYTES: usize = 16 * 1024;
/// The longest operator message.
pub const MESSAGE_BYTES: usize = 2048;

/// State of the admin listener.
#[derive(Clone)]
pub struct AdminState {
    pub api: Arc<dyn GuardApi>,
    pub auth: Arc<Authenticator>,
    pub metrics: Arc<HttpMetrics>,
    /// The approval page; `None` unless the listener is bound to loopback.
    pub page: Option<Arc<PageState>>,
    /// The address the listener is bound to (the page's one-time URL names it).
    pub bind: SocketAddr,
}

impl AdminState {
    /// The page is enabled only when `bind` is a loopback address.
    pub fn new(api: Arc<dyn GuardApi>, auth: Arc<Authenticator>, bind: SocketAddr) -> Self {
        AdminState::with_page_config(api, auth, bind, PageConfig::default())
    }

    pub fn with_page_config(
        api: Arc<dyn GuardApi>,
        auth: Arc<Authenticator>,
        bind: SocketAddr,
        page: PageConfig,
    ) -> Self {
        AdminState {
            api,
            auth,
            metrics: Arc::new(HttpMetrics::default()),
            page: bind
                .ip()
                .is_loopback()
                .then(|| Arc::new(PageState::new(page))),
            bind,
        }
    }
}

fn fail(st: &AdminState, err: &ApiError) -> Response {
    refuse(&st.metrics, Listener::Admin, err)
}

/// Middleware: authenticate an operator principal, put it into the request extensions.
pub async fn require_operator(
    State(st): State<AdminState>,
    mut req: Request,
    next: Next,
) -> Response {
    let peer = peer_ip(&req);
    match st
        .auth
        .authenticate(Listener::Admin, req.headers(), peer)
        .await
    {
        Ok(p) => {
            req.extensions_mut().insert(p);
            next.run(req).await
        }
        Err(e) => fail(&st, &e),
    }
}

/// In recovery mode only status, audit verify and accept-loss are served (API.md section 11).
pub async fn refuse_in_recovery(api: &dyn GuardApi) -> Result<(), ApiError> {
    match api.status().await.recovery_mode {
        Some(finding) => Err(ApiError::NotReady(format!(
            "recovery mode ({finding}): only guard status, guard audit verify and guard audit accept-loss are served"
        ))),
        None => Ok(()),
    }
}

/// The admin listener's router, with the approval page when bound to loopback.
pub fn router(state: AdminState) -> Router {
    let api = Router::new()
        .route("/admin/v1/pending", get(pending))
        .route("/admin/v1/actions/{id}", get(show))
        .route("/admin/v1/actions/{id}/approve", post(approve))
        .route("/admin/v1/actions/{id}/deny", post(deny))
        .route("/admin/v1/stop", post(stop))
        .route("/admin/v1/resume", post(resume))
        .route("/admin/v1/freeze", post(freeze))
        .route("/admin/v1/unfreeze", post(unfreeze))
        .route("/admin/v1/status", get(status))
        .route("/admin/v1/audit/head", get(audit_head))
        .route("/admin/v1/audit/records/{seq}", get(audit_show))
        .route("/admin/v1/audit/verify", post(audit_verify))
        .route("/admin/v1/audit/accept-loss", post(accept_loss))
        .route("/admin/v1/ui/code", post(ui_code))
        .route_layer(middleware::from_fn_with_state(
            state.clone(),
            require_operator,
        ));
    let mut r = Router::new().merge(api);
    if state.page.is_some() {
        r = r.merge(crate::page::routes());
    }
    r.fallback(not_found)
        .layer(middleware::map_response(security_headers))
        .with_state(state)
}

async fn not_found() -> Response {
    error_response(&ApiError::NotFound)
}

/// Parse an admin body: empty means `{}`; otherwise JSON, strict, into a closed struct.
async fn parse_body<T: DeserializeOwned>(headers: &HeaderMap, body: Body) -> Result<T, ApiError> {
    let bytes = read_body(headers, body, ADMIN_BODY_BYTES).await?;
    let value = if bytes.iter().all(u8::is_ascii_whitespace) {
        json!({})
    } else {
        if !is_json(headers) {
            return Err(ApiError::UnsupportedMediaType);
        }
        parse_strict_json(&bytes).map_err(|e| match e {
            guard_core::request::RequestError::Invalid(problems) => {
                ApiError::InvalidRequest(problems)
            }
            other => ApiError::InvalidJson(other.to_string()),
        })?
    };
    serde_json::from_value(value).map_err(|_| {
        ApiError::InvalidRequest(vec![guard_core::request::FieldProblem::new(
            "",
            "unknown, missing or malformed field",
        )])
    })
}

fn check_message(m: &Option<String>) -> Result<(), ApiError> {
    match m {
        Some(m) if m.len() > MESSAGE_BYTES => Err(ApiError::InvalidRequest(vec![
            guard_core::request::FieldProblem::new("/message", "at most 2048 bytes"),
        ])),
        _ => Ok(()),
    }
}

/// `sha256:` and 64 lowercase hex digits.
pub fn is_action_hash(s: &str) -> bool {
    s.strip_prefix("sha256:").is_some_and(|h| {
        h.len() == 64
            && h.bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    })
}

fn bad_hash() -> ApiError {
    ApiError::InvalidRequest(vec![guard_core::request::FieldProblem::new(
        "/action_hash",
        "sha256: and 64 lowercase hex digits: the hash that was shown",
    )])
}

fn answer<T: serde::Serialize>(st: &AdminState, r: Result<T, ApiError>) -> Response {
    match r {
        Ok(v) => Json(v).into_response(),
        Err(e) => fail(st, &e),
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Empty {}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ApproveBody {
    action_hash: String,
    #[serde(default)]
    message: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct DenyBody {
    #[serde(default)]
    action_hash: Option<String>,
    #[serde(default)]
    message: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct MessageBody {
    #[serde(default)]
    message: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct FreezeBody {
    #[serde(rename = "for")]
    duration: String,
    #[serde(default)]
    message: Option<String>,
}

async fn pending(State(st): State<AdminState>) -> Response {
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let items = st.api.pending().await?;
        Ok(json!({ "items": items }))
    }
    .await;
    answer(&st, r)
}

async fn show(State(st): State<AdminState>, Path(id): Path<String>) -> Response {
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        if !is_action_id(&id) {
            return Err(ApiError::NotFound);
        }
        st.api.show(&id).await
    }
    .await;
    answer(&st, r)
}

async fn approve(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    Path(id): Path<String>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let b: ApproveBody = parse_body(&parts.headers, body).await?;
        check_message(&b.message)?;
        if !is_action_hash(&b.action_hash) {
            return Err(bad_hash());
        }
        if !is_action_id(&id) {
            return Err(ApiError::NotFound);
        }
        st.api
            .decide(&op, &id, true, &b.action_hash, b.message)
            .await
    }
    .await;
    answer(&st, r)
}

async fn deny(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    Path(id): Path<String>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let b: DenyBody = parse_body(&parts.headers, body).await?;
        check_message(&b.message)?;
        let hash = b.action_hash.unwrap_or_default();
        if !hash.is_empty() && !is_action_hash(&hash) {
            return Err(bad_hash());
        }
        if !is_action_id(&id) {
            return Err(ApiError::NotFound);
        }
        st.api.decide(&op, &id, false, &hash, b.message).await
    }
    .await;
    answer(&st, r)
}

async fn stop(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let b: MessageBody = parse_body(&parts.headers, body).await?;
        check_message(&b.message)?;
        st.api.stop(&op, b.message).await
    }
    .await;
    answer(&st, r)
}

async fn resume(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let _: Empty = parse_body(&parts.headers, body).await?;
        st.api.resume(&op).await
    }
    .await;
    answer(&st, r)
}

async fn freeze(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let b: FreezeBody = parse_body(&parts.headers, body).await?;
        check_message(&b.message)?;
        let d = guard_audit::Dur::parse(&b.duration)
            .ok()
            .filter(|d| d.0 > 0)
            .ok_or_else(|| {
                ApiError::InvalidRequest(vec![guard_core::request::FieldProblem::new(
                    "/for",
                    "a positive duration such as 30m or 2h",
                )])
            })?;
        st.api.freeze(&op, d, b.message).await
    }
    .await;
    answer(&st, r)
}

async fn unfreeze(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let _: Empty = parse_body(&parts.headers, body).await?;
        st.api.unfreeze(&op).await
    }
    .await;
    answer(&st, r)
}

async fn status(State(st): State<AdminState>) -> Response {
    Json(st.api.status().await).into_response()
}

async fn audit_head(State(st): State<AdminState>) -> Response {
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        Ok(json!({ "head": st.api.audit_head().await }))
    }
    .await;
    answer(&st, r)
}

async fn audit_show(State(st): State<AdminState>, Path(seq): Path<String>) -> Response {
    let r = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        if seq.is_empty() || seq.len() > 20 || !seq.bytes().all(|b| b.is_ascii_digit()) {
            return Err(ApiError::NotFound);
        }
        let seq: u64 = seq.parse().map_err(|_| ApiError::NotFound)?;
        st.api.audit_show(seq).await
    }
    .await;
    answer(&st, r)
}

async fn audit_verify(State(st): State<AdminState>, req: Request) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        let _: Empty = parse_body(&parts.headers, body).await?;
        let head = st.api.audit_verify().await?;
        Ok(json!({ "verified": true, "head": head }))
    }
    .await;
    answer(&st, r)
}

async fn accept_loss(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        let _: Empty = parse_body(&parts.headers, body).await?;
        st.api.accept_loss(&op).await
    }
    .await;
    answer(&st, r)
}

async fn ui_code(
    State(st): State<AdminState>,
    Extension(op): Extension<Principal>,
    req: Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let r = async {
        let _: Empty = parse_body(&parts.headers, body).await?;
        let page = st.page.as_ref().ok_or(ApiError::NotFound)?;
        let code = page.issue_code(&op)?;
        let path = format!("/ui/login?code={code}");
        Ok(json!({
            "code": code,
            "path": path,
            "url": format!("http://{}{}", st.bind, path),
            "expires_in_seconds": page.code_ttl().as_secs(),
        }))
    }
    .await;
    answer(&st, r)
}
