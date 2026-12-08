//! The local approval page: a one-time URL token exchanged for a short-lived session cookie, CSRF
//! protection, a Host check, Guard's verified block apart from the agent's claims, and confirmation by
//! typing (SECURITY.md section 7).
//!
//! Flow. `guard ui` asks the admin API (`POST /admin/v1/ui/code`, operator token) for a one-time code
//! valid for 60 seconds and prints `http://127.0.0.1:<port>/ui/login?code=…`. Opening it consumes the
//! code, sets the session cookie (`HttpOnly`, `SameSite=Strict`, 15 minutes, `Path=/ui`) and returns
//! the page with the per-session CSRF token in its forms. That token is never re-issued to a request
//! that presents only the cookie: every later request is a `POST` form that carries both, and a reload
//! of the login URL fails (the code is spent), so a reload needs a new `guard ui`.
//!
//! Every request is checked for a `Host` of `127.0.0.1`, `localhost` or `[::1]` (DNS rebinding), and
//! every `POST` for an `Origin` equal to that host. The page has no script at all, loads nothing from
//! another origin, refuses framing, and is served with a Content-Security-Policy that allows only its
//! own inline style (by nonce) and form posts to itself. Agent-written text is HTML-escaped, stripped
//! of control and bidirectional formatting characters, capped in length and shown in a block labelled
//! as untrusted. Approval requires typing the action hash shown on the page.

use crate::admin::{AdminState, MESSAGE_BYTES, refuse_in_recovery};
use crate::api::{ApiError, ApprovalCard};
use crate::auth::{Listener, ct_eq, random_secret};
use crate::http_api::{is_action_id, peer_ip};
use axum::Router;
use axum::extract::{Form, FromRequest, Request, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use guard_core::principal::Principal;
use guard_core::resource::ActionResource;
use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::collections::HashMap;
use std::fmt::Write as _;
use std::net::IpAddr;
use std::sync::Mutex;
use std::time::{Duration, Instant};

/// The session cookie's name.
pub const COOKIE: &str = "guard_session";
/// Longest agent-written string shown on the page, in characters.
pub const UNTRUSTED_CHARS: usize = 2048;
const FORM_BYTES: usize = 16 * 1024;
const MAX_DEPTH: usize = 8;

/// Lifetimes and bounds of codes and sessions.
#[derive(Clone, Debug)]
pub struct PageConfig {
    pub code_ttl: Duration,
    pub session_ttl: Duration,
    /// Outstanding codes and live sessions kept at most (each); past it the oldest is dropped.
    pub max_entries: usize,
}

impl Default for PageConfig {
    fn default() -> Self {
        PageConfig {
            code_ttl: Duration::from_secs(60),
            session_ttl: Duration::from_secs(15 * 60),
            max_entries: 32,
        }
    }
}

struct Code {
    operator: Principal,
    expires: Instant,
}

struct Session {
    operator: Principal,
    csrf: String,
    expires: Instant,
}

/// One-time codes and sessions, kept by the SHA-256 of their secret.
pub struct PageState {
    cfg: PageConfig,
    codes: Mutex<HashMap<[u8; 32], Code>>,
    sessions: Mutex<HashMap<[u8; 32], Session>>,
}

fn key(secret: &str) -> [u8; 32] {
    Sha256::digest(secret.as_bytes()).into()
}

fn prune<T>(map: &mut HashMap<[u8; 32], T>, expires: impl Fn(&T) -> Instant, max: usize) {
    let now = Instant::now();
    map.retain(|_, v| expires(v) > now);
    while map.len() >= max.max(1) {
        let oldest = map.iter().min_by_key(|(_, v)| expires(v)).map(|(k, _)| *k);
        match oldest {
            Some(k) => {
                map.remove(&k);
            }
            None => break,
        }
    }
}

impl PageState {
    pub fn new(cfg: PageConfig) -> Self {
        PageState {
            cfg,
            codes: Mutex::new(HashMap::new()),
            sessions: Mutex::new(HashMap::new()),
        }
    }

    pub fn code_ttl(&self) -> Duration {
        self.cfg.code_ttl
    }

    /// A new one-time code for an operator.
    pub fn issue_code(&self, operator: &Principal) -> Result<String, ApiError> {
        if !operator.is_operator() {
            return Err(ApiError::WrongCredentialClass);
        }
        let code = random_secret();
        let mut codes = self.codes.lock().unwrap_or_else(|e| e.into_inner());
        prune(&mut codes, |c: &Code| c.expires, self.cfg.max_entries);
        codes.insert(
            key(&code),
            Code {
                operator: operator.clone(),
                expires: Instant::now() + self.cfg.code_ttl,
            },
        );
        Ok(code)
    }

    /// Consume a code: it works once, before it expires.
    fn redeem(&self, code: &str) -> Option<Principal> {
        let mut codes = self.codes.lock().unwrap_or_else(|e| e.into_inner());
        let entry = codes.remove(&key(code))?;
        (entry.expires > Instant::now()).then_some(entry.operator)
    }

    /// Open a session; returns the session id (cookie) and the CSRF token.
    fn open(&self, operator: Principal) -> (String, String) {
        let sid = random_secret();
        let csrf = random_secret();
        let mut sessions = self.sessions.lock().unwrap_or_else(|e| e.into_inner());
        prune(&mut sessions, |s: &Session| s.expires, self.cfg.max_entries);
        sessions.insert(
            key(&sid),
            Session {
                operator,
                csrf: csrf.clone(),
                expires: Instant::now() + self.cfg.session_ttl,
            },
        );
        (sid, csrf)
    }

    /// The operator of a live session whose CSRF token matches; the cookie alone authorises nothing.
    fn check(&self, sid: &str, csrf: &str) -> Option<Principal> {
        let mut sessions = self.sessions.lock().unwrap_or_else(|e| e.into_inner());
        let k = key(sid);
        let s = sessions.get(&k)?;
        if s.expires <= Instant::now() {
            sessions.remove(&k);
            return None;
        }
        ct_eq(s.csrf.as_bytes(), csrf.as_bytes()).then(|| s.operator.clone())
    }

    fn close(&self, sid: &str) {
        let mut sessions = self.sessions.lock().unwrap_or_else(|e| e.into_inner());
        sessions.remove(&key(sid));
    }
}

/// The page routes, merged into the admin router when it is bound to loopback.
pub fn routes() -> Router<AdminState> {
    Router::new()
        .route("/ui/login", get(login))
        .route("/ui/pending", post(pending))
        .route("/ui/show", post(show))
        .route("/ui/approve", post(approve))
        .route("/ui/deny", post(deny))
        .route("/ui/logout", post(logout))
}

// ---------------------------------------------------------------- checks

/// The `Host` header when it names a loopback host (`127.0.0.1`, `localhost`, `[::1]`, optional port).
pub fn loopback_host(headers: &HeaderMap) -> Option<String> {
    let mut values = headers.get_all(header::HOST).iter();
    let v = values.next()?.to_str().ok()?;
    if values.next().is_some() {
        return None;
    }
    let (host, port) = if let Some(rest) = v.strip_prefix("[::1]") {
        ("[::1]", rest)
    } else {
        match v.find(':') {
            Some(i) => (&v[..i], &v[i..]),
            None => (v, ""),
        }
    };
    let port_ok = port.is_empty()
        || port.strip_prefix(':').is_some_and(|p| {
            !p.is_empty() && p.len() <= 5 && p.bytes().all(|b| b.is_ascii_digit())
        });
    let host_ok = matches!(host, "127.0.0.1" | "localhost" | "[::1]");
    (host_ok && port_ok).then(|| v.to_string())
}

/// `Origin` must be present and equal to `http://<Host>`.
fn origin_matches(headers: &HeaderMap, host: &str) -> bool {
    let mut values = headers.get_all(header::ORIGIN).iter();
    let Some(v) = values.next() else {
        return false;
    };
    values.next().is_none() && v.to_str().ok() == Some(&format!("http://{host}"))
}

/// The session cookie, when it is sent exactly once.
fn session_cookie(headers: &HeaderMap) -> Option<String> {
    let mut found: Option<String> = None;
    for v in headers.get_all(header::COOKIE) {
        let Ok(s) = v.to_str() else { continue };
        for part in s.split(';') {
            if let Some((name, value)) = part.trim().split_once('=')
                && name == COOKIE
            {
                if found.is_some() {
                    return None;
                }
                found = Some(value.to_string());
            }
        }
    }
    found.filter(|v| !v.is_empty() && v.bytes().all(|b| b.is_ascii_alphanumeric()))
}

struct PageError {
    status: StatusCode,
    message: &'static str,
    retry_after: Option<u64>,
}

impl PageError {
    fn new(status: StatusCode, message: &'static str) -> Self {
        PageError {
            status,
            message,
            retry_after: None,
        }
    }
}

fn csp_headers(resp: &mut Response, nonce: &str) {
    let h = resp.headers_mut();
    if let Ok(v) = HeaderValue::from_str(&format!(
        "default-src 'none'; style-src 'nonce-{nonce}'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
    )) {
        h.insert(header::CONTENT_SECURITY_POLICY, v);
    }
    h.insert(header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY"));
    h.insert(
        header::REFERRER_POLICY,
        HeaderValue::from_static("no-referrer"),
    );
    h.insert(
        "cross-origin-opener-policy",
        HeaderValue::from_static("same-origin"),
    );
    h.insert(
        "cross-origin-resource-policy",
        HeaderValue::from_static("same-origin"),
    );
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/html; charset=utf-8"),
    );
}

fn html_response(status: StatusCode, title: &str, body: &str) -> Response {
    let nonce = hex::encode(&Sha256::digest(random_secret().as_bytes())[..16]);
    let doc = format!(
        "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\">\
         <meta name=\"referrer\" content=\"no-referrer\">\
         <title>{}</title><style nonce=\"{nonce}\">{CSS}</style></head>\
         <body><header><strong>ODYS Guard</strong> · local approval page</header><main>{body}</main></body></html>",
        escape(title)
    );
    let mut resp = (status, doc).into_response();
    csp_headers(&mut resp, &nonce);
    resp
}

impl IntoResponse for PageError {
    fn into_response(self) -> Response {
        let mut resp = html_response(
            self.status,
            "Refused",
            &format!(
                "<h1>Refused</h1><p class=\"error\">{}</p>",
                escape(self.message)
            ),
        );
        if let Some(r) = self.retry_after
            && let Ok(v) = HeaderValue::from_str(&r.to_string())
        {
            resp.headers_mut().insert(header::RETRY_AFTER, v);
        }
        resp
    }
}

/// Count a failed page attempt from `peer`; once the address is over its limit, answer 429. A valid
/// code, session or form always gets through: the limit only slows down failures.
fn refuse_counted(
    st: &AdminState,
    peer: Option<IpAddr>,
    status: StatusCode,
    message: &'static str,
) -> PageError {
    let over = st.auth.check_failures(Listener::Admin, peer);
    st.auth.record_failure(Listener::Admin, peer);
    match over {
        Err(ApiError::RateLimited {
            retry_after_seconds,
        }) => PageError {
            status: StatusCode::TOO_MANY_REQUESTS,
            message: "Too many failed attempts from this address. Wait and run guard ui again.",
            retry_after: Some(retry_after_seconds),
        },
        _ => PageError::new(status, message),
    }
}

/// A form every page `POST` carries.
trait HasCsrf {
    fn csrf(&self) -> &str;
}

/// Check a page `POST`: failed-attempt limit, Host, Origin, cookie, session, CSRF token; parse the form.
async fn authorise<T: DeserializeOwned + HasCsrf>(
    st: &AdminState,
    req: Request,
) -> Result<(Principal, String, String, T), PageError> {
    let page = st
        .page
        .as_ref()
        .ok_or_else(|| PageError::new(StatusCode::NOT_FOUND, "Not found."))?;
    let peer = peer_ip(&req);
    let refuse = |status, message| refuse_counted(st, peer, status, message);
    let host = loopback_host(req.headers()).ok_or_else(|| {
        refuse(
            StatusCode::FORBIDDEN,
            "The page answers only on 127.0.0.1, localhost or [::1].",
        )
    })?;
    if !origin_matches(req.headers(), &host) {
        return Err(refuse(
            StatusCode::FORBIDDEN,
            "The request did not come from this page.",
        ));
    }
    let sid = session_cookie(req.headers()).ok_or_else(|| {
        refuse(
            StatusCode::UNAUTHORIZED,
            "No session. Run guard ui for a new link.",
        )
    })?;
    let form = read_form::<T>(req).await?;
    let operator = page.check(&sid, form.csrf()).ok_or_else(|| {
        refuse(
            StatusCode::FORBIDDEN,
            "The session or its form token is not valid. Run guard ui for a new link.",
        )
    })?;
    let csrf = form.csrf().to_string();
    Ok((operator, sid, csrf, form))
}

async fn read_form<T: DeserializeOwned>(req: Request) -> Result<T, PageError> {
    let too_big = req
        .headers()
        .get(header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.parse::<usize>().ok())
        .is_some_and(|n| n > FORM_BYTES);
    if too_big {
        return Err(PageError::new(
            StatusCode::PAYLOAD_TOO_LARGE,
            "The form is too large.",
        ));
    }
    let (parts, body) = req.into_parts();
    let limited = axum::body::Body::new(http_body_limited(body));
    let req = Request::from_parts(parts, limited);
    Form::<T>::from_request(req, &())
        .await
        .map(|Form(f)| f)
        .map_err(|_| PageError::new(StatusCode::BAD_REQUEST, "The form is not valid."))
}

/// A body that fails after `FORM_BYTES`.
fn http_body_limited(body: axum::body::Body) -> axum::body::Body {
    use futures::StreamExt;
    let mut seen = 0usize;
    let stream = body.into_data_stream().map(move |chunk| {
        let chunk = chunk?;
        seen = seen.saturating_add(chunk.len());
        if seen > FORM_BYTES {
            return Err(axum::Error::new("form too large"));
        }
        Ok(chunk)
    });
    axum::body::Body::from_stream(stream)
}

// ---------------------------------------------------------------- handlers

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct LoginQuery {
    code: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct CsrfForm {
    csrf: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct IdForm {
    csrf: String,
    id: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct DecideForm {
    csrf: String,
    id: String,
    #[serde(default)]
    action_hash: String,
    #[serde(default)]
    message: String,
}

impl HasCsrf for CsrfForm {
    fn csrf(&self) -> &str {
        &self.csrf
    }
}
impl HasCsrf for IdForm {
    fn csrf(&self) -> &str {
        &self.csrf
    }
}
impl HasCsrf for DecideForm {
    fn csrf(&self) -> &str {
        &self.csrf
    }
}

async fn login(State(st): State<AdminState>, req: Request) -> Response {
    match login_inner(&st, req).await {
        Ok(r) => r,
        Err(e) => e.into_response(),
    }
}

async fn login_inner(st: &AdminState, req: Request) -> Result<Response, PageError> {
    let page = st
        .page
        .as_ref()
        .ok_or_else(|| PageError::new(StatusCode::NOT_FOUND, "Not found."))?;
    let peer = peer_ip(&req);
    let refuse = |status, message| refuse_counted(st, peer, status, message);
    if loopback_host(req.headers()).is_none() {
        return Err(refuse(
            StatusCode::FORBIDDEN,
            "The page answers only on 127.0.0.1, localhost or [::1].",
        ));
    }
    let q = axum::extract::Query::<LoginQuery>::try_from_uri(req.uri())
        .map_err(|_| refuse(StatusCode::BAD_REQUEST, "The link is not valid."))?;
    let operator = page.redeem(&q.0.code).ok_or_else(|| {
        refuse(
            StatusCode::UNAUTHORIZED,
            "This link was already used or has expired. Run guard ui for a new one.",
        )
    })?;
    let (sid, csrf) = page.open(operator.clone());
    let mut resp = pending_page(st, &operator, &csrf, None).await;
    let cookie = format!(
        "{COOKIE}={sid}; Path=/ui; HttpOnly; SameSite=Strict; Max-Age={}",
        page.cfg.session_ttl.as_secs()
    );
    if let Ok(v) = HeaderValue::from_str(&cookie) {
        resp.headers_mut().insert(header::SET_COOKIE, v);
    }
    Ok(resp)
}

async fn pending(State(st): State<AdminState>, req: Request) -> Response {
    match authorise::<CsrfForm>(&st, req).await {
        Ok((op, _, csrf, _)) => pending_page(&st, &op, &csrf, None).await,
        Err(e) => e.into_response(),
    }
}

async fn show(State(st): State<AdminState>, req: Request) -> Response {
    match authorise::<IdForm>(&st, req).await {
        Ok((op, _, csrf, form)) => card_page(&st, &op, &csrf, &form.id, None).await,
        Err(e) => e.into_response(),
    }
}

async fn approve(State(st): State<AdminState>, req: Request) -> Response {
    let (op, _, csrf, form) = match authorise::<DecideForm>(&st, req).await {
        Ok(x) => x,
        Err(e) => return e.into_response(),
    };
    decide(&st, &op, &csrf, form, true).await
}

async fn deny(State(st): State<AdminState>, req: Request) -> Response {
    let (op, _, csrf, form) = match authorise::<DecideForm>(&st, req).await {
        Ok(x) => x,
        Err(e) => return e.into_response(),
    };
    decide(&st, &op, &csrf, form, false).await
}

async fn logout(State(st): State<AdminState>, req: Request) -> Response {
    match authorise::<CsrfForm>(&st, req).await {
        Ok((_, sid, _, _)) => {
            if let Some(page) = &st.page {
                page.close(&sid);
            }
            let mut resp = html_response(
                StatusCode::OK,
                "Signed out",
                "<h1>Signed out</h1><p>Run <code>guard ui</code> to open the page again.</p>",
            );
            if let Ok(v) = HeaderValue::from_str(&format!(
                "{COOKIE}=; Path=/ui; HttpOnly; SameSite=Strict; Max-Age=0"
            )) {
                resp.headers_mut().insert(header::SET_COOKIE, v);
            }
            resp
        }
        Err(e) => e.into_response(),
    }
}

async fn decide(
    st: &AdminState,
    op: &Principal,
    csrf: &str,
    form: DecideForm,
    approve: bool,
) -> Response {
    if !is_action_id(&form.id) {
        return PageError::new(StatusCode::NOT_FOUND, "No such request.").into_response();
    }
    if form.message.len() > MESSAGE_BYTES {
        return card_page(
            st,
            op,
            csrf,
            &form.id,
            Some("The message is longer than 2048 bytes. Nothing was decided."),
        )
        .await;
    }
    let message = Some(form.message.trim().to_string()).filter(|m| !m.is_empty());
    let typed = form.action_hash.trim().to_string();
    let result = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        let card = st.api.show(&form.id).await?;
        if approve && !ct_eq(typed.as_bytes(), card.resource.action_hash.as_bytes()) {
            return Ok(None);
        }
        st.api
            .decide(op, &form.id, approve, &typed, message)
            .await
            .map(Some)
    }
    .await;
    match result {
        Ok(Some(resource)) => decided_page(&resource, csrf, approve),
        Ok(None) => {
            card_page(
                st,
                op,
                csrf,
                &form.id,
                Some(
                    "The hash you typed is not the action hash shown on this page. Nothing was approved.",
                ),
            )
            .await
        }
        Err(e) => {
            let mut body = format!(
                "<h1>Not {}</h1><p class=\"error\">{}: {}</p>",
                if approve { "approved" } else { "denied" },
                escape(&e.code()),
                escape(&crate::http_api::public_message(&e)),
            );
            body.push_str(&back_form(csrf));
            let status = StatusCode::from_u16(e.http_status()).unwrap_or(StatusCode::CONFLICT);
            html_response(status, "Not decided", &body)
        }
    }
}

// ---------------------------------------------------------------- rendering

const CSS: &str = "\
body{font:15px/1.45 system-ui,sans-serif;margin:0;color:#1b1b1b;background:#f5f5f2}\
header{background:#1b1b1b;color:#fff;padding:.6em 1.2em}\
main{max-width:70em;margin:1em auto;padding:0 1.2em}\
h1{font-size:1.4em}h2{font-size:1.1em;margin:.2em 0 .6em}\
code,pre,.mono{font-family:ui-monospace,monospace;overflow-wrap:anywhere}\
section{border-radius:6px;padding:.8em 1em;margin:1em 0}\
.verified{background:#fff;border:2px solid #1d6b33}\
.verified h2{color:#1d6b33}\
.claimed{background:#fbf3e4;border:2px dashed #9a5b00}\
.claimed h2{color:#9a5b00}\
.untrusted{white-space:pre-wrap;unicode-bidi:isolate;font-family:ui-monospace,monospace;overflow-wrap:anywhere}\
dl{margin:0;display:grid;grid-template-columns:max-content 1fr;gap:.2em 1em}\
dt{font-weight:600}dd{margin:0}\
dl dl{border-left:2px solid #ddd;padding-left:.6em}\
.gates{color:#8a1c1c}.error{color:#8a1c1c;font-weight:600}.notice{background:#fde8e8;padding:.5em}\
table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid #ddd;padding:.3em;text-align:left}\
form.inline{display:inline}input[type=text]{width:100%;font-family:ui-monospace,monospace}\
.actions{display:grid;grid-template-columns:1fr 1fr;gap:1em}\
button{padding:.4em 1em}";

/// HTML-escape text for element content and attribute values.
pub fn escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#39;"),
            _ => out.push(c),
        }
    }
    out
}

fn is_invisible_or_bidi(c: char) -> bool {
    matches!(c,
        '\u{061C}' | '\u{200B}'..='\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2060}'..='\u{2069}'
        | '\u{FEFF}' | '\u{FFF9}'..='\u{FFFB}')
}

/// Agent text as shown: control characters (but newline and tab), ANSI escapes and bidirectional or
/// invisible formatting characters removed, capped at [`UNTRUSTED_CHARS`], then escaped.
pub fn untrusted_text(s: &str) -> String {
    let mut cleaned = String::new();
    let mut count = 0usize;
    let mut truncated = false;
    let mut chars = s.chars().peekable();
    while let Some(c) = chars.next() {
        if c == '\u{1b}' {
            // ANSI escape: drop ESC and a following CSI sequence.
            if chars.peek() == Some(&'[') {
                chars.next();
                for n in chars.by_ref() {
                    if ('@'..='~').contains(&n) {
                        break;
                    }
                }
            }
            continue;
        }
        if (c.is_control() && c != '\n' && c != '\t') || is_invisible_or_bidi(c) {
            continue;
        }
        if count == UNTRUSTED_CHARS {
            truncated = true;
            break;
        }
        cleaned.push(c);
        count += 1;
    }
    let mut out = escape(&cleaned);
    if truncated {
        out.push_str("<em> … [cut by Guard]</em>");
    }
    out
}

/// Render a JSON value as nested definition lists. Strings in an untrusted value go through
/// [`untrusted_text`]; in a verified value they are escaped and shown in full.
fn render_value(out: &mut String, v: &Value, untrusted: bool, depth: usize) {
    let text = |s: &str| {
        if untrusted {
            untrusted_text(s)
        } else {
            escape(s)
        }
    };
    if depth > MAX_DEPTH {
        let compact = v.to_string();
        let _ = write!(out, "<span class=\"mono\">{}</span>", text(&compact));
        return;
    }
    match v {
        Value::Object(map) if !map.is_empty() => {
            out.push_str("<dl>");
            for (k, val) in map {
                let _ = write!(out, "<dt>{}</dt><dd>", text(k));
                render_value(out, val, untrusted, depth + 1);
                out.push_str("</dd>");
            }
            out.push_str("</dl>");
        }
        Value::Array(items) if !items.is_empty() => {
            out.push_str("<ol>");
            for item in items {
                out.push_str("<li>");
                render_value(out, item, untrusted, depth + 1);
                out.push_str("</li>");
            }
            out.push_str("</ol>");
        }
        Value::String(s) => {
            let class = if untrusted { "untrusted" } else { "mono" };
            let _ = write!(out, "<span class=\"{class}\">{}</span>", text(s));
        }
        other => {
            let _ = write!(
                out,
                "<span class=\"mono\">{}</span>",
                escape(&other.to_string())
            );
        }
    }
}

fn hidden(name: &str, value: &str) -> String {
    format!(
        "<input type=\"hidden\" name=\"{}\" value=\"{}\">",
        escape(name),
        escape(value)
    )
}

fn back_form(csrf: &str) -> String {
    format!(
        "<form method=\"post\" action=\"/ui/pending\">{}<button>Back to pending requests</button></form>",
        hidden("csrf", csrf)
    )
}

fn target_text(r: &ActionResource) -> String {
    match &r.target {
        Some(Value::Object(t)) => {
            let get = |k: &str| t.get(k).and_then(Value::as_str).unwrap_or("");
            let ns = get("namespace");
            if ns.is_empty() {
                format!("{}/{}", get("kind"), get("name"))
            } else {
                format!("{ns}/{}/{}", get("kind"), get("name"))
            }
        }
        _ => String::new(),
    }
}

async fn pending_page(
    st: &AdminState,
    op: &Principal,
    csrf: &str,
    notice: Option<&str>,
) -> Response {
    let cards = match refuse_in_recovery(st.api.as_ref()).await {
        Ok(()) => st.api.pending().await,
        Err(e) => Err(e),
    };
    let mut body = String::new();
    let _ = write!(
        body,
        "<p>Signed in as <code>{}</code>. This page holds its form token in memory only: reloading it \
         needs a new <code>guard ui</code> link.</p>",
        escape(&op.to_string())
    );
    if let Some(n) = notice {
        let _ = write!(body, "<p class=\"notice\">{}</p>", escape(n));
    }
    body.push_str("<h1>Requests awaiting approval</h1>");
    match cards {
        Ok(cards) if cards.is_empty() => body.push_str("<p>Nothing is waiting.</p>"),
        Ok(cards) => {
            body.push_str(
                "<table><tr><th>id</th><th>action</th><th>target</th><th>requester</th>\
                 <th>expires</th><th></th></tr>",
            );
            for c in &cards {
                let r = &c.resource;
                let expires = r
                    .approval
                    .as_ref()
                    .map(|a| a.expires_at.as_str())
                    .unwrap_or("");
                let _ = write!(
                    body,
                    "<tr><td><code>{}</code></td><td>{}</td><td><code>{}</code></td><td><code>{}</code></td>\
                     <td>{}</td><td><form method=\"post\" action=\"/ui/show\">{}{}<button>Show</button></form></td></tr>",
                    escape(&r.id),
                    escape(&r.action),
                    escape(&target_text(r)),
                    escape(&r.requester.id),
                    escape(expires),
                    hidden("csrf", csrf),
                    hidden("id", &r.id),
                );
            }
            body.push_str("</table>");
        }
        Err(e) => {
            let _ = write!(
                body,
                "<p class=\"error\">{}</p>",
                escape(&crate::http_api::public_message(&e))
            );
        }
    }
    let _ = write!(
        body,
        "<p><form class=\"inline\" method=\"post\" action=\"/ui/pending\">{h}<button>Refresh</button></form> \
         <form class=\"inline\" method=\"post\" action=\"/ui/logout\">{h}<button>Sign out</button></form></p>",
        h = hidden("csrf", csrf)
    );
    html_response(StatusCode::OK, "Pending approvals", &body)
}

/// The full view of one request: Guard's verified block, the agent's claims apart, the live gates, and
/// the approve (typed hash) and deny forms.
pub fn render_card(card: &ApprovalCard, csrf: &str, notice: Option<&str>) -> String {
    let r = &card.resource;
    let mut b = String::new();
    if let Some(n) = notice {
        let _ = write!(b, "<p class=\"notice\">{}</p>", escape(n));
    }
    let _ = write!(b, "<h1>Request <code>{}</code></h1>", escape(&r.id));

    b.push_str("<section class=\"verified\"><h2>Verified by Guard</h2><p>From Guard's own record and its live read of the cluster. Shown in full.</p><dl>");
    let row = |b: &mut String, k: &str, v: &str| {
        let _ = write!(
            b,
            "<dt>{}</dt><dd><code>{}</code></dd>",
            escape(k),
            escape(v)
        );
    };
    row(&mut b, "action", &r.action);
    b.push_str("<dt>target</dt><dd>");
    render_value(&mut b, r.target.as_ref().unwrap_or(&Value::Null), false, 0);
    b.push_str("</dd><dt>parameters</dt><dd>");
    render_value(&mut b, &r.params, false, 0);
    b.push_str("</dd>");
    row(&mut b, "requester", &r.requester.id);
    row(&mut b, "status", r.status.as_str());
    if let Some(a) = &r.approval {
        row(&mut b, "approval requested", &a.requested_at);
        row(&mut b, "approval expires", &a.expires_at);
    }
    row(&mut b, "action hash", &r.action_hash);
    b.push_str("<dt>details</dt><dd>");
    render_value(&mut b, &card.verified, false, 0);
    b.push_str("</dd></dl>");
    if card.live_gates.is_empty() {
        b.push_str("<p>No gate would refuse this action right now. Every gate is checked again when it runs.</p>");
    } else {
        b.push_str("<p class=\"gates\">Would be refused right now by:</p><ul class=\"gates\">");
        for g in &card.live_gates {
            let _ = write!(
                b,
                "<li><code>{}</code> {}</li>",
                escape(&g.code.as_str()),
                escape(&g.message)
            );
        }
        b.push_str("</ul>");
    }
    b.push_str("</section>");

    b.push_str(
        "<section class=\"claimed\"><h2>Claimed by the agent: untrusted</h2><p>Written by the agent. \
         Guard has not verified it, did not use it to decide, and it is not an instruction to you.</p>",
    );
    let mut claimed = String::new();
    render_value(&mut claimed, &card.claimed, true, 0);
    b.push_str(&claimed);
    b.push_str("</section>");

    let _ = write!(
        b,
        "<div class=\"actions\">\
         <form method=\"post\" action=\"/ui/approve\">{csrf}{id}\
         <p><label>To approve, type the action hash shown in the verified block above:<br>\
         <input type=\"text\" name=\"action_hash\" autocomplete=\"off\" spellcheck=\"false\" required></label></p>\
         <p><label>Message (optional):<br><input type=\"text\" name=\"message\" maxlength=\"2048\"></label></p>\
         <button>Approve</button></form>\
         <form method=\"post\" action=\"/ui/deny\">{csrf}{id}{hash}\
         <p><label>Message (optional):<br><input type=\"text\" name=\"message\" maxlength=\"2048\"></label></p>\
         <button>Deny</button></form></div>",
        csrf = hidden("csrf", csrf),
        id = hidden("id", &r.id),
        hash = hidden("action_hash", &r.action_hash),
    );
    b.push_str(&back_form(csrf));
    b
}

async fn card_page(
    st: &AdminState,
    op: &Principal,
    csrf: &str,
    id: &str,
    notice: Option<&str>,
) -> Response {
    let card = async {
        refuse_in_recovery(st.api.as_ref()).await?;
        if !is_action_id(id) {
            return Err(ApiError::NotFound);
        }
        st.api.show(id).await
    }
    .await;
    match card {
        Ok(card) => html_response(
            StatusCode::OK,
            "Approval request",
            &render_card(&card, csrf, notice),
        ),
        Err(e) => {
            let status = StatusCode::from_u16(e.http_status()).unwrap_or(StatusCode::NOT_FOUND);
            let body = format!(
                "<p>Signed in as <code>{}</code>.</p><p class=\"error\">{}</p>{}",
                escape(&op.to_string()),
                escape(&crate::http_api::public_message(&e)),
                back_form(csrf)
            );
            html_response(status, "Not available", &body)
        }
    }
}

fn decided_page(r: &ActionResource, csrf: &str, approved: bool) -> Response {
    let mut b = format!(
        "<h1>{} <code>{}</code></h1><p>Status now: <code>{}</code></p><ul>",
        if approved { "Approved" } else { "Denied" },
        escape(&r.id),
        escape(r.status.as_str()),
    );
    for reason in &r.reasons {
        let _ = write!(
            b,
            "<li><code>{}</code> {}</li>",
            escape(&reason.code.as_str()),
            escape(&reason.message)
        );
    }
    b.push_str("</ul>");
    b.push_str(&back_form(csrf));
    html_response(StatusCode::OK, "Decided", &b)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hosts() {
        let h = |v: &str| {
            let mut m = HeaderMap::new();
            m.insert(header::HOST, v.parse().unwrap());
            loopback_host(&m)
        };
        assert_eq!(h("127.0.0.1:8081").as_deref(), Some("127.0.0.1:8081"));
        assert_eq!(h("localhost").as_deref(), Some("localhost"));
        assert_eq!(h("[::1]:8081").as_deref(), Some("[::1]:8081"));
        for bad in [
            "evil.example:8081",
            "127.0.0.1.evil.example",
            "localhost:80:80",
            "localhost:",
            "127.0.0.2:8081",
            "[::1]x",
            "localhost:123456",
        ] {
            assert_eq!(h(bad), None, "{bad}");
        }
        assert_eq!(loopback_host(&HeaderMap::new()), None);
    }

    #[test]
    fn untrusted_text_is_inert() {
        let s = untrusted_text("<script>alert(1)</script>\u{202E}gnp.exe\u{1b}[31mred\u{0007}");
        assert!(!s.contains('<') && !s.contains('\u{202E}') && !s.contains('\u{1b}'));
        assert!(s.contains("&lt;script&gt;"));
        assert!(s.contains("red"));
        let long = untrusted_text(&"a".repeat(5000));
        assert!(long.ends_with("[cut by Guard]</em>"));
        assert_eq!(long.split("<em>").next().unwrap().len(), UNTRUSTED_CHARS);
    }

    #[test]
    fn codes_are_single_use_and_expire() {
        let st = PageState::new(PageConfig {
            code_ttl: Duration::from_millis(30),
            ..PageConfig::default()
        });
        let op = Principal::parse("operator:alice").unwrap();
        let c = st.issue_code(&op).unwrap();
        assert_eq!(st.redeem(&c), Some(op.clone()));
        assert_eq!(st.redeem(&c), None);
        let c = st.issue_code(&op).unwrap();
        std::thread::sleep(Duration::from_millis(40));
        assert_eq!(st.redeem(&c), None);
        assert!(
            st.issue_code(&Principal::parse("agent:x").unwrap())
                .is_err()
        );
    }

    #[test]
    fn sessions_need_the_csrf_token() {
        let st = PageState::new(PageConfig::default());
        let op = Principal::parse("operator:alice").unwrap();
        let (sid, csrf) = st.open(op.clone());
        assert_eq!(st.check(&sid, &csrf), Some(op));
        assert_eq!(st.check(&sid, ""), None);
        assert_eq!(st.check(&sid, "x"), None);
        assert_eq!(st.check("other", &csrf), None);
        st.close(&sid);
        assert_eq!(st.check(&sid, &csrf), None);
    }

    #[test]
    fn entries_are_bounded() {
        let st = PageState::new(PageConfig {
            max_entries: 3,
            ..PageConfig::default()
        });
        let op = Principal::parse("operator:alice").unwrap();
        for _ in 0..10 {
            st.issue_code(&op).unwrap();
            st.open(op.clone());
        }
        assert!(st.codes.lock().unwrap().len() <= 3);
        assert!(st.sessions.lock().unwrap().len() <= 3);
    }
}
