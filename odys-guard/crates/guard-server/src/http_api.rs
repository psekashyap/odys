//! The agent listener: `/v1/*`, `/mcp`, `/healthz`, `/readyz`, `/metrics` (API.md sections 3 to 10, 15).
//!
//! Order of checks on `/v1/*`: readiness (503 in recovery mode), authentication with the failed
//! authentication limit first (401/403/429), class (requester principals only), request rate (429), then
//! per route: media type (415), body size (413), strict JSON (400), validation (400/403), the engine.
//! Every HTTP error has the `Error` body of API.md section 16; a message never echoes the request.
//!
//! The MCP endpoint is mounted by the MCP module; it can reuse [`require_requester`] as a middleware so
//! that `/mcp` has exactly the same authentication, readiness and rate limits as `/v1/*`.

use crate::api::{ApiError, GuardApi};
use crate::auth::{Authenticator, Listener};
use axum::Extension;
use axum::Router;
use axum::body::Body;
use axum::extract::{ConnectInfo, Path, Request, State};
use axum::http::Uri;
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::middleware::{self, Next};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use futures::StreamExt;
use guard_core::kernel::ListFilter;
use guard_core::principal::Principal;
use guard_core::reason::Status;
use guard_core::request::{self, RequestError, limits};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, Mutex};
use std::time::Duration;

/// The longest `wait` of `GET /v1/actions/{id}` (API.md section 5).
pub const MAX_WAIT_SECONDS: u64 = 60;
/// Listing page size: default and maximum (API.md section 5).
pub const DEFAULT_LIST_LIMIT: usize = 50;
pub const MAX_LIST_LIMIT: usize = 200;

/// Counters of HTTP refusals per listener and code (API.md section 9: refused requests are counted).
#[derive(Default)]
pub struct HttpMetrics {
    errors: Mutex<BTreeMap<(&'static str, String), u64>>,
}

impl HttpMetrics {
    pub fn count_error(&self, listener: Listener, code: &str) {
        let mut m = self.errors.lock().unwrap_or_else(|e| e.into_inner());
        *m.entry((listener.as_str(), code.to_string())).or_insert(0) += 1;
    }

    pub fn error_count(&self, listener: Listener, code: &str) -> u64 {
        let m = self.errors.lock().unwrap_or_else(|e| e.into_inner());
        m.get(&(listener.as_str(), code.to_string()))
            .copied()
            .unwrap_or(0)
    }

    /// Prometheus text exposition of the counters.
    pub fn render(&self) -> String {
        let m = self.errors.lock().unwrap_or_else(|e| e.into_inner());
        let mut out = String::from(
            "# HELP guard_http_errors_total HTTP requests refused before processing, by listener and code.\n\
             # TYPE guard_http_errors_total counter\n",
        );
        for ((listener, code), n) in m.iter() {
            out.push_str(&format!(
                "guard_http_errors_total{{listener=\"{listener}\",code=\"{code}\"}} {n}\n"
            ));
        }
        out
    }
}

/// State of the agent listener.
#[derive(Clone)]
pub struct AgentState {
    pub api: Arc<dyn GuardApi>,
    pub auth: Arc<Authenticator>,
    pub metrics: Arc<HttpMetrics>,
}

impl AgentState {
    pub fn new(api: Arc<dyn GuardApi>, auth: Arc<Authenticator>) -> Self {
        AgentState {
            api,
            auth,
            metrics: Arc::new(HttpMetrics::default()),
        }
    }
}

/// A fresh request id, `req_` and a ULID.
pub fn request_id() -> String {
    format!("req_{}", ulid::Ulid::generate())
}

/// The message shown for an error: Guard's own words, never parser output or internal detail that
/// could echo the request.
pub fn public_message(err: &ApiError) -> String {
    match err {
        ApiError::InvalidJson(_) => {
            "the body is not valid JSON (or has duplicate keys, non-finite numbers or wrong types)"
                .into()
        }
        ApiError::Internal(_) => "internal error".into(),
        ApiError::NotReady(why) => format!("guard cannot make safe decisions now: {why}"),
        other => other.to_string(),
    }
}

/// The HTTP response for an API error: status, `Error` body, `Retry-After` on 429.
pub fn error_response(err: &ApiError) -> Response {
    let status =
        StatusCode::from_u16(err.http_status()).unwrap_or(StatusCode::INTERNAL_SERVER_ERROR);
    let mut body = json!({
        "code": err.code(),
        "message": public_message(err),
        "request_id": request_id(),
    });
    if let ApiError::InvalidRequest(details) = err {
        body["details"] = serde_json::to_value(details).unwrap_or(Value::Array(vec![]));
    }
    if let ApiError::Internal(detail) = err {
        tracing::error!(detail = %detail, "internal error");
    }
    let mut resp = (status, axum::Json(json!({ "error": body }))).into_response();
    if let ApiError::RateLimited {
        retry_after_seconds,
    } = err
        && let Ok(v) = HeaderValue::from_str(&retry_after_seconds.to_string())
    {
        resp.headers_mut().insert(header::RETRY_AFTER, v);
    }
    resp
}

/// Count and answer an error.
pub fn refuse(metrics: &HttpMetrics, listener: Listener, err: &ApiError) -> Response {
    metrics.count_error(listener, &err.code());
    error_response(err)
}

/// The peer address set by `into_make_service_with_connect_info::<SocketAddr>()`.
pub fn peer_ip(req: &Request) -> Option<IpAddr> {
    req.extensions()
        .get::<ConnectInfo<SocketAddr>>()
        .map(|c| c.0.ip())
}

/// Whether the `Content-Type` is `application/json` (parameters such as `charset=utf-8` allowed).
pub fn is_json(headers: &HeaderMap) -> bool {
    headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.split(';').next())
        .is_some_and(|m| m.trim().eq_ignore_ascii_case("application/json"))
}

/// How long a request body may take to arrive once its head has been read. The head timeout of
/// [`ConnLimits`] ends with the head; without this bound a caller that sends a head and then stalls
/// in the body would hold its connection for as long as it liked.
pub const BODY_READ_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(10);

/// Read a body of at most `limit` bytes; `PayloadTooLarge` beyond, whatever the framing, and
/// `RequestTimeout` when it has not arrived within [`BODY_READ_TIMEOUT`].
pub async fn read_body(headers: &HeaderMap, body: Body, limit: usize) -> Result<Vec<u8>, ApiError> {
    if headers
        .get(header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.parse::<u64>().ok())
        .is_some_and(|len| len > limit as u64)
    {
        return Err(ApiError::PayloadTooLarge);
    }
    let read = async {
        let mut out = Vec::new();
        let mut stream = body.into_data_stream();
        while let Some(chunk) = stream.next().await {
            let chunk =
                chunk.map_err(|_| ApiError::InvalidJson("body could not be read".into()))?;
            if out.len() + chunk.len() > limit {
                return Err(ApiError::PayloadTooLarge);
            }
            out.extend_from_slice(&chunk);
        }
        Ok(out)
    };
    tokio::time::timeout(BODY_READ_TIMEOUT, read)
        .await
        .unwrap_or(Err(ApiError::RequestTimeout))
}

/// Headers on every response of both listeners.
pub async fn security_headers(resp: Response) -> Response {
    let mut resp = resp;
    let h = resp.headers_mut();
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    resp
}

/// Parse a query string into pairs, refusing repeated and unknown keys (a parameter Guard does not
/// understand is never silently ignored).
pub fn query_pairs(
    uri: &axum::http::Uri,
    allowed: &[&str],
) -> Result<BTreeMap<String, String>, ApiError> {
    let pairs: Vec<(String, String)> = match uri.query() {
        None | Some("") => Vec::new(),
        Some(_) => {
            axum::extract::Query::<Vec<(String, String)>>::try_from_uri(uri)
                .map_err(|_| {
                    ApiError::InvalidRequest(vec![request::FieldProblem::new(
                        "query",
                        "malformed query string",
                    )])
                })?
                .0
        }
    };
    let mut out = BTreeMap::new();
    let mut problems = Vec::new();
    for (k, v) in pairs {
        if !allowed.contains(&k.as_str()) {
            problems.push(request::FieldProblem::new(
                format!("query/{}", sanitize_key(&k)),
                "unknown query parameter",
            ));
        } else if out.insert(k.clone(), v).is_some() {
            problems.push(request::FieldProblem::new(
                format!("query/{k}"),
                "repeated query parameter",
            ));
        }
    }
    if problems.is_empty() {
        Ok(out)
    } else {
        Err(ApiError::InvalidRequest(problems))
    }
}

/// A query key echoed in an error: short and plain, so nothing the caller sent is reflected as is.
fn sanitize_key(k: &str) -> String {
    k.chars()
        .filter(|c| c.is_ascii_alphanumeric() || *c == '_')
        .take(32)
        .collect()
}

/// `act_` followed by a ULID in Crockford base32 (API.md section 16).
pub fn is_action_id(s: &str) -> bool {
    s.strip_prefix("act_").is_some_and(|u| {
        u.len() == 26
            && u.bytes().all(|b| {
                b.is_ascii_digit()
                    || (b.is_ascii_uppercase() && !matches!(b, b'I' | b'L' | b'O' | b'U'))
            })
    })
}

/// Middleware for `/v1/*` (and `/mcp`): readiness, authentication, class, rate. Puts the
/// [`Principal`] into the request extensions.
pub async fn require_requester(
    State(st): State<AgentState>,
    mut req: Request,
    next: Next,
) -> Response {
    if let Err(why) = st.api.ready() {
        return refuse(&st.metrics, Listener::Agent, &ApiError::NotReady(why));
    }
    let peer = peer_ip(&req);
    let principal = match st
        .auth
        .authenticate(Listener::Agent, req.headers(), peer)
        .await
    {
        Ok(p) => p,
        Err(e) => return refuse(&st.metrics, Listener::Agent, &e),
    };
    if let Err(e) = st.auth.check_rate(&principal) {
        return refuse(&st.metrics, Listener::Agent, &e);
    }
    req.extensions_mut().insert(principal);
    next.run(req).await
}

fn principal_of(req: &Request) -> Result<Principal, ApiError> {
    // Set by the middleware; its absence is a wiring bug and fails closed.
    req.extensions()
        .get::<Principal>()
        .cloned()
        .ok_or(ApiError::Unauthenticated)
}

/// The agent listener's router. `/mcp` is merged in by the server wiring.
pub fn router(state: AgentState) -> Router {
    let v1 = Router::new()
        .route("/v1/actions", post(submit).get(list))
        .route("/v1/actions/{id}", get(get_action))
        .route("/v1/policy", get(policy))
        .route("/v1/version", get(version))
        .route_layer(middleware::from_fn_with_state(
            state.clone(),
            require_requester,
        ));
    Router::new()
        .merge(v1)
        .route("/healthz", get(healthz))
        .route("/readyz", get(readyz))
        .route("/metrics", get(metrics))
        .fallback(not_found)
        .layer(middleware::map_response(security_headers))
        .with_state(state)
}

async fn not_found() -> Response {
    error_response(&ApiError::NotFound)
}

/// Validate the `Idempotency-Key` header: at most one, at most 256 bytes of visible ASCII.
fn idempotency_key(headers: &HeaderMap) -> Result<Option<String>, ApiError> {
    let bad = |problem: &str| {
        ApiError::InvalidRequest(vec![request::FieldProblem::new(
            "header/Idempotency-Key",
            problem,
        )])
    };
    let mut values = headers.get_all("idempotency-key").iter();
    let Some(v) = values.next() else {
        return Ok(None);
    };
    if values.next().is_some() {
        return Err(bad("sent more than once"));
    }
    let bytes = v.as_bytes();
    if bytes.is_empty() || bytes.len() > limits::REF_BYTES {
        return Err(bad("must be 1 to 256 bytes"));
    }
    if !bytes.iter().all(|b| b.is_ascii_graphic()) {
        return Err(bad("must be visible ASCII"));
    }
    Ok(Some(String::from_utf8_lossy(bytes).into_owned()))
}

fn request_error(e: RequestError) -> ApiError {
    match e {
        RequestError::InvalidJson(m) => ApiError::InvalidJson(m),
        RequestError::Invalid(problems) => ApiError::InvalidRequest(problems),
        RequestError::RequesterMismatch => ApiError::RequesterMismatch,
    }
}

async fn submit(State(st): State<AgentState>, req: Request) -> Response {
    let principal = match principal_of(&req) {
        Ok(p) => p,
        Err(e) => return refuse(&st.metrics, Listener::Agent, &e),
    };
    let (parts, body) = req.into_parts();
    // 415 and 413 are counted and not recorded (API.md section 9).
    if !is_json(&parts.headers) {
        return refuse(
            &st.metrics,
            Listener::Agent,
            &ApiError::UnsupportedMediaType,
        );
    }
    let bytes = match read_body(&parts.headers, body, limits::BODY_BYTES).await {
        Ok(b) => b,
        Err(e) => return refuse(&st.metrics, Listener::Agent, &e),
    };
    let validated = idempotency_key(&parts.headers).and_then(|key| {
        let value = request::parse_strict_json(&bytes).map_err(request_error)?;
        let v = request::validate(&value, &principal).map_err(request_error)?;
        Ok((v, key))
    });
    let (validated, key) = match validated {
        Ok(x) => x,
        Err(e) => {
            // 400 and 403 with a known principal: recorded with a digest of the body.
            st.api.record_rejection(&principal, &e.code(), &bytes).await;
            return refuse(&st.metrics, Listener::Agent, &e);
        }
    };
    match st.api.submit(validated, key).await {
        Ok(submitted) => {
            let code = if submitted.resource.status == Status::PendingApproval {
                StatusCode::ACCEPTED
            } else {
                StatusCode::OK
            };
            let mut resp = (code, axum::Json(&submitted.resource)).into_response();
            if submitted.replay {
                resp.headers_mut()
                    .insert("idempotent-replay", HeaderValue::from_static("true"));
            }
            resp
        }
        Err(e) => refuse(&st.metrics, Listener::Agent, &e),
    }
}

fn parse_wait(q: &BTreeMap<String, String>) -> Result<Option<Duration>, ApiError> {
    let Some(w) = q.get("wait") else {
        return Ok(None);
    };
    let bad = || {
        ApiError::InvalidRequest(vec![request::FieldProblem::new(
            "query/wait",
            "an integer number of seconds from 0 to 60",
        )])
    };
    if w.is_empty() || w.len() > 2 || !w.bytes().all(|b| b.is_ascii_digit()) {
        return Err(bad());
    }
    let secs: u64 = w.parse().map_err(|_| bad())?;
    if secs > MAX_WAIT_SECONDS {
        return Err(bad());
    }
    Ok(Some(Duration::from_secs(secs)))
}

async fn get_action(
    State(st): State<AgentState>,
    Extension(principal): Extension<Principal>,
    Path(id): Path<String>,
    uri: Uri,
) -> Response {
    let result = async {
        let q = query_pairs(&uri, &["wait"])?;
        let wait = parse_wait(&q)?;
        if !is_action_id(&id) {
            return Err(ApiError::NotFound);
        }
        st.api.get(&principal, &id, wait).await
    }
    .await;
    match result {
        Ok(resource) => axum::Json(resource).into_response(),
        Err(e) => refuse(&st.metrics, Listener::Agent, &e),
    }
}

fn parse_list_filter(q: &BTreeMap<String, String>) -> Result<ListFilter, ApiError> {
    let mut problems = Vec::new();
    let mut filter = ListFilter {
        limit: DEFAULT_LIST_LIMIT,
        ..ListFilter::default()
    };
    if let Some(s) = q.get("status") {
        match serde_json::from_value::<Status>(Value::String(s.clone())) {
            Ok(st) => filter.status = Some(st),
            Err(_) => problems.push(request::FieldProblem::new(
                "query/status",
                "one of executed, pending_approval, denied, blocked, failed",
            )),
        }
    }
    if let Some(a) = q.get("action") {
        let ok = a.len() <= 64
            && a.bytes().next().is_some_and(|b| b.is_ascii_lowercase())
            && a.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_' || b == b'.');
        if ok {
            filter.action = Some(a.clone());
        } else {
            problems.push(request::FieldProblem::new(
                "query/action",
                "not an action name",
            ));
        }
    }
    if let Some(ns) = q.get("namespace") {
        if request::is_dns_label(ns) {
            filter.namespace = Some(ns.clone());
        } else {
            problems.push(request::FieldProblem::new(
                "query/namespace",
                "not a namespace name",
            ));
        }
    }
    if let Some(l) = q.get("limit") {
        match l.parse::<usize>() {
            Ok(n) if (1..=MAX_LIST_LIMIT).contains(&n) && l.bytes().all(|b| b.is_ascii_digit()) => {
                filter.limit = n;
            }
            _ => problems.push(request::FieldProblem::new(
                "query/limit",
                "an integer from 1 to 200",
            )),
        }
    }
    if let Some(after) = q.get("after") {
        if is_action_id(after) {
            filter.after = Some(after.clone());
        } else {
            problems.push(request::FieldProblem::new(
                "query/after",
                "not an action id",
            ));
        }
    }
    if problems.is_empty() {
        Ok(filter)
    } else {
        Err(ApiError::InvalidRequest(problems))
    }
}

async fn list(
    State(st): State<AgentState>,
    Extension(principal): Extension<Principal>,
    uri: Uri,
) -> Response {
    let result = async {
        let q = query_pairs(&uri, &["status", "action", "namespace", "limit", "after"])?;
        let filter = parse_list_filter(&q)?;
        st.api.list(&principal, filter).await
    }
    .await;
    match result {
        Ok(list) => axum::Json(list).into_response(),
        Err(e) => refuse(&st.metrics, Listener::Agent, &e),
    }
}

async fn policy(
    State(st): State<AgentState>,
    Extension(principal): Extension<Principal>,
) -> Response {
    match st.api.policy_view(&principal).await {
        Ok(v) => axum::Json(v).into_response(),
        Err(e) => refuse(&st.metrics, Listener::Agent, &e),
    }
}

async fn version(
    State(st): State<AgentState>,
    Extension(principal): Extension<Principal>,
) -> Response {
    match st.api.version(&principal).await {
        Ok(v) => axum::Json(v).into_response(),
        Err(e) => refuse(&st.metrics, Listener::Agent, &e),
    }
}

async fn healthz() -> Response {
    (
        [(header::CONTENT_TYPE, "text/plain; charset=utf-8")],
        "ok\n",
    )
        .into_response()
}

async fn readyz(State(st): State<AgentState>) -> Response {
    match st.api.ready() {
        Ok(()) => (
            [(header::CONTENT_TYPE, "text/plain; charset=utf-8")],
            "ready\n",
        )
            .into_response(),
        Err(why) => error_response(&ApiError::NotReady(why)),
    }
}

async fn metrics(State(st): State<AgentState>) -> Response {
    let mut text = st.api.metrics();
    if !text.is_empty() && !text.ends_with('\n') {
        text.push('\n');
    }
    text.push_str(&st.metrics.render());
    (
        [(
            header::CONTENT_TYPE,
            "text/plain; version=0.0.4; charset=utf-8",
        )],
        text,
    )
        .into_response()
}

/// The bounds on one listener's connections. Everything here applies before authentication.
#[derive(Debug, Clone, Copy)]
pub struct ConnLimits {
    /// Connections served at one time. Further connections wait in the kernel's accept queue.
    pub max_connections: usize,
    /// Connections served at one time from one source address. One over it is closed at once.
    pub max_per_source: usize,
    /// How long a connection may take to send a whole request head, counted from the moment the
    /// server starts waiting for one (so an idle connection is closed after this long too).
    pub head_timeout: std::time::Duration,
    /// The largest request head (request line and headers) in bytes.
    pub max_head_bytes: usize,
    /// Whether a connection may carry more than one request. Without it the server closes each
    /// connection once it has answered.
    pub keep_alive: bool,
}

impl ConnLimits {
    /// The agent listener.
    pub const AGENT: Self = Self {
        max_connections: 256,
        max_per_source: 64,
        head_timeout: std::time::Duration::from_secs(10),
        max_head_bytes: 64 * 1024,
        keep_alive: true,
    };
    /// The loopback admin listener: its own bound, which the agent listener cannot use up. Every
    /// connection comes from a loopback address, so there is no separate share per source.
    ///
    /// Operators reach it through `kubectl port-forward`, which may keep its side of a connection
    /// open after the client has gone and which ends the whole forward when the pod resets one
    /// connection. So this listener closes each connection once it has answered, and never drops
    /// one: over the bound a connection waits in the accept queue.
    pub const ADMIN: Self = Self {
        max_connections: 32,
        max_per_source: 32,
        head_timeout: std::time::Duration::from_secs(10),
        max_head_bytes: 64 * 1024,
        keep_alive: false,
    };
}

/// Serve a router on a listener, within `limits`, with the peer address available to the
/// failed-authentication limit.
///
/// Every bound here applies before authentication (SECURITY.md section 8): a peer cannot hold more
/// than its share of connections, a connection that does not send a whole request head in
/// `head_timeout` is closed (an idle one too), and a head over `max_head_bytes` is refused. Each
/// listener has its own bound, so the agent listener cannot use up the descriptors the admin
/// listener needs for `guard stop`. A response may take as long as it needs: the timeout covers
/// only the wait for a request head.
pub async fn serve(
    listener: tokio::net::TcpListener,
    router: Router,
    limits: ConnLimits,
) -> std::io::Result<()> {
    use hyper_util::rt::{TokioIo, TokioTimer};
    use tower::Service;

    let slots = Arc::new(tokio::sync::Semaphore::new(limits.max_connections));
    let sources = Arc::new(Sources::default());
    let mut http = hyper::server::conn::http1::Builder::new();
    http.timer(TokioTimer::new())
        .header_read_timeout(limits.head_timeout)
        .max_buf_size(limits.max_head_bytes)
        .keep_alive(limits.keep_alive);
    loop {
        // The slot is taken before the accept: over the bound, connections wait in the kernel's
        // queue and cost this process nothing.
        let Ok(slot) = slots.clone().acquire_owned().await else {
            return Ok(());
        };
        let (stream, peer) = match listener.accept().await {
            Ok(x) => x,
            Err(e) => {
                // A connection that failed before it was accepted is the peer's matter. Anything
                // else (out of descriptors, for one) is waited out; the listener stays.
                if !matches!(
                    e.kind(),
                    std::io::ErrorKind::ConnectionRefused
                        | std::io::ErrorKind::ConnectionAborted
                        | std::io::ErrorKind::ConnectionReset
                ) {
                    tracing::warn!(error = %e, "accept failed");
                    tokio::time::sleep(std::time::Duration::from_secs(1)).await;
                }
                continue;
            }
        };
        let Some(share) = sources.take(peer.ip(), limits.max_per_source) else {
            continue;
        };
        let router = router.clone();
        let service = hyper::service::service_fn(move |mut req: Request<hyper::body::Incoming>| {
            req.extensions_mut().insert(ConnectInfo(peer));
            router.clone().call(req.map(Body::new))
        });
        let conn = http.serve_connection(TokioIo::new(stream), service);
        tokio::spawn(async move {
            // An error here is the peer's: a timeout, a head over the limit, a reset.
            let _ = conn.await;
            // The source's share goes back before the listener's slot: the connection that takes
            // the freed slot must find room in the share, or it would be dropped (and, behind a
            // port-forward, take the forward with it).
            drop(share);
            drop(slot);
        });
    }
}

/// How many connections each source address has open on one listener.
#[derive(Default)]
struct Sources(std::sync::Mutex<std::collections::HashMap<std::net::IpAddr, usize>>);

/// One connection's place in its source address's share; given back when dropped.
struct SourceShare {
    sources: Arc<Sources>,
    ip: std::net::IpAddr,
}

impl Sources {
    fn take(self: &Arc<Self>, ip: std::net::IpAddr, max: usize) -> Option<SourceShare> {
        let mut open = self.0.lock().unwrap_or_else(|e| e.into_inner());
        let n = open.entry(ip).or_insert(0);
        if *n >= max {
            return None;
        }
        *n += 1;
        Some(SourceShare {
            sources: self.clone(),
            ip,
        })
    }
}

impl Drop for SourceShare {
    fn drop(&mut self) {
        let mut open = self.sources.0.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(n) = open.get_mut(&self.ip) {
            *n -= 1;
            if *n == 0 {
                open.remove(&self.ip);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn action_ids() {
        assert!(is_action_id("act_01JEKM3V7Q2H8ZP0T4W6XN9RDC"));
        assert!(!is_action_id("act_01JEKM3V7Q2H8ZP0T4W6XN9RD"));
        assert!(!is_action_id("act_01JEKM3V7Q2H8ZP0T4W6XN9RDI"));
        assert!(!is_action_id("act_01jekm3v7q2h8zp0t4w6xn9rdc"));
        assert!(!is_action_id("../etc/passwd"));
    }

    #[test]
    fn query_parsing_refuses_unknown_and_repeated() {
        let u = |s: &str| s.parse::<axum::http::Uri>().unwrap();
        assert!(query_pairs(&u("/a?wait=3"), &["wait"]).is_ok());
        assert!(query_pairs(&u("/a?wait=3&wait=4"), &["wait"]).is_err());
        assert!(query_pairs(&u("/a?x=1"), &["wait"]).is_err());
        assert!(query_pairs(&u("/a"), &["wait"]).unwrap().is_empty());
    }

    #[test]
    fn invalid_json_message_does_not_echo() {
        let e = ApiError::InvalidJson("expected value at 'ogd_agent_secret'".into());
        assert!(!public_message(&e).contains("ogd_agent_secret"));
        let e = ApiError::Internal("db password hunter2".into());
        assert!(!public_message(&e).contains("hunter2"));
    }
}
