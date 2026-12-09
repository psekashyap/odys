//! HTTP clients of the Guard server: the agent API (`guard kubectl`, `guard mcp`) and the admin API
//! (the operator commands). A client holds one Guard token, read from a file, and never a kubeconfig.
//!
//! The admin endpoints are an internal interface between this binary and the server (API.md section
//! 11); their paths are in [`admin_paths`].

use async_trait::async_trait;
use guard_audit::{AnchorHead, Record};
use guard_core::principal::Principal;
use guard_core::request::FieldProblem;
use guard_core::resource::ActionResource;
use guard_server::api::{ApiError, ApprovalCard, GuardStatus, VersionInfo};
use guard_server::mcp::McpBackend;
use serde::de::DeserializeOwned;
use serde_json::{Map, Value, json};
use std::path::Path;
use std::time::Duration;

/// Default agent listener (API.md section 2, local shape).
pub const DEFAULT_AGENT_URL: &str = "http://127.0.0.1:8080";
/// Default admin listener.
pub const DEFAULT_ADMIN_URL: &str = "http://127.0.0.1:8081";

/// Time allowed for one request, on top of any server-side wait.
const REQUEST_TIMEOUT: Duration = Duration::from_secs(20);

/// The admin listener's endpoints, as the route table of `guard_server::admin` defines them.
pub mod admin_paths {
    /// `GET`: `{"items": [ApprovalCard]}`.
    pub const PENDING: &str = "/admin/v1/pending";
    /// `GET {ACTIONS}/{id}`: the approval card; `POST {ACTIONS}/{id}/approve` with
    /// `{"action_hash", "message"?}` and `POST {ACTIONS}/{id}/deny` with `{"action_hash"?, "message"?}`.
    pub const ACTIONS: &str = "/admin/v1/actions";
    pub const STOP: &str = "/admin/v1/stop";
    pub const RESUME: &str = "/admin/v1/resume";
    pub const FREEZE: &str = "/admin/v1/freeze";
    pub const UNFREEZE: &str = "/admin/v1/unfreeze";
    pub const STATUS: &str = "/admin/v1/status";
    /// `GET`: `{"head": {seq, hash} or null}`.
    pub const AUDIT_HEAD: &str = "/admin/v1/audit/head";
    /// `GET {AUDIT_RECORDS}/{seq}`.
    pub const AUDIT_RECORDS: &str = "/admin/v1/audit/records";
    /// `POST`: `{"verified": true, "head": …}`.
    pub const AUDIT_VERIFY: &str = "/admin/v1/audit/verify";
    pub const AUDIT_ACCEPT_LOSS: &str = "/admin/v1/audit/accept-loss";
    /// `POST`: a one-time code for the local approval page; answers
    /// `{"code", "path", "url", "expires_in_seconds"}`.
    pub const UI_CODE: &str = "/admin/v1/ui/code";
}

/// Why a call to the server did not give an answer.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ClientError {
    #[error("{0}")]
    Config(String),
    #[error("cannot reach the Guard server at {url}: {message}")]
    Transport { url: String, message: String },
    #[error("HTTP {status} {code}: {message}")]
    Http {
        status: u16,
        code: String,
        message: String,
        details: Vec<FieldProblem>,
        retry_after: Option<u64>,
    },
    #[error("unexpected answer from the Guard server: {0}")]
    Decode(String),
}

impl ClientError {
    /// The error as the engine boundary names it, for the MCP bridge.
    pub fn to_api_error(&self) -> ApiError {
        match self {
            ClientError::Http {
                code,
                message,
                details,
                retry_after,
                ..
            } => match code.as_str() {
                "invalid_json" => ApiError::InvalidJson(message.clone()),
                "invalid_request" => ApiError::InvalidRequest(details.clone()),
                "unauthenticated" => ApiError::Unauthenticated,
                "requester_mismatch" => ApiError::RequesterMismatch,
                "wrong_credential_class" => ApiError::WrongCredentialClass,
                "not_found" => ApiError::NotFound,
                "idempotency_conflict" => ApiError::IdempotencyConflict,
                "payload_too_large" => ApiError::PayloadTooLarge,
                "request_timeout" => ApiError::RequestTimeout,
                "unsupported_media_type" => ApiError::UnsupportedMediaType,
                "rate_limited" => ApiError::RateLimited {
                    retry_after_seconds: retry_after.unwrap_or(60),
                },
                "not_ready" => ApiError::NotReady(message.clone()),
                "internal" => ApiError::Internal(message.clone()),
                other => ApiError::Refused {
                    code: other.to_string(),
                    message: message.clone(),
                },
            },
            ClientError::Transport { .. } => ApiError::Refused {
                code: "guard_unreachable".into(),
                message: self.to_string(),
            },
            ClientError::Config(m) | ClientError::Decode(m) => ApiError::Internal(m.clone()),
        }
    }
}

/// Read a token file: the token is the file's content without surrounding whitespace.
pub fn read_token_file(path: &Path) -> Result<String, ClientError> {
    let meta = std::fs::metadata(path).map_err(|e| {
        ClientError::Config(format!("cannot read token file {}: {e}", path.display()))
    })?;
    if !meta.is_file() {
        return Err(ClientError::Config(format!(
            "token file {} is not a regular file",
            path.display()
        )));
    }
    if meta.len() > 16 * 1024 {
        return Err(ClientError::Config(format!(
            "token file {} is too large to hold a token",
            path.display()
        )));
    }
    let text = std::fs::read_to_string(path).map_err(|e| {
        ClientError::Config(format!("cannot read token file {}: {e}", path.display()))
    })?;
    let token = text.trim();
    if token.is_empty() || token.chars().any(|c| c.is_whitespace() || c.is_control()) {
        return Err(ClientError::Config(format!(
            "token file {} does not hold exactly one token",
            path.display()
        )));
    }
    Ok(token.to_string())
}

/// `act_` and a ULID: the only form an id takes in a URL path.
pub fn is_action_id(s: &str) -> bool {
    s.len() == 30
        && s.starts_with("act_")
        && s[4..].bytes().all(|b| {
            b.is_ascii_digit()
                || (b.is_ascii_uppercase() && !matches!(b, b'I' | b'L' | b'O' | b'U'))
        })
}

fn checked_id(id: &str) -> Result<&str, ClientError> {
    if is_action_id(id) {
        Ok(id)
    } else {
        Err(ClientError::Config(format!(
            "not an action id: {:?} (expected act_ and 26 characters)",
            id
        )))
    }
}

/// A client of one Guard listener.
#[derive(Clone)]
pub struct GuardClient {
    base: String,
    token: String,
    http: reqwest::Client,
}

impl GuardClient {
    /// `base_url` is `http://host:port` or `https://host:port`, without a path.
    pub fn new(base_url: &str, token: String) -> Result<Self, ClientError> {
        let base = base_url.trim_end_matches('/');
        let rest = base
            .strip_prefix("http://")
            .or_else(|| base.strip_prefix("https://"))
            .ok_or_else(|| {
                ClientError::Config(format!(
                    "server URL must start with http:// or https://: {base_url}"
                ))
            })?;
        if rest.is_empty()
            || rest.contains(['/', '?', '#', '@'])
            || rest.contains(char::is_whitespace)
        {
            return Err(ClientError::Config(format!(
                "server URL must be scheme://host[:port] only: {base_url}"
            )));
        }
        // rustls with the ring provider only (DESIGN.md section 13); a second install is harmless.
        guard_server::notifier::install_crypto_provider();
        let http = reqwest::Client::builder()
            .redirect(reqwest::redirect::Policy::none())
            .user_agent(concat!("odys-guard-cli/", env!("CARGO_PKG_VERSION")))
            .build()
            .map_err(|e| ClientError::Config(format!("cannot build the HTTP client: {e}")))?;
        Ok(GuardClient {
            base: base.to_string(),
            token,
            http,
        })
    }

    pub fn from_token_file(base_url: &str, token_file: &Path) -> Result<Self, ClientError> {
        Self::new(base_url, read_token_file(token_file)?)
    }

    pub fn base_url(&self) -> &str {
        &self.base
    }

    async fn call<T: DeserializeOwned>(
        &self,
        method: reqwest::Method,
        path: &str,
        body: Option<&Value>,
        extra_timeout: Duration,
        headers: &[(&str, &str)],
    ) -> Result<T, ClientError> {
        let url = format!("{}{}", self.base, path);
        let mut req = self
            .http
            .request(method, &url)
            .bearer_auth(&self.token)
            .header("accept", "application/json")
            .timeout(REQUEST_TIMEOUT + extra_timeout);
        for (k, v) in headers {
            req = req.header(*k, *v);
        }
        if let Some(b) = body {
            req = req.json(b);
        }
        let resp = req.send().await.map_err(|e| ClientError::Transport {
            url: self.base.clone(),
            message: if e.is_connect() {
                format!("could not connect, nothing was sent ({e})")
            } else {
                e.to_string()
            },
        })?;
        let status = resp.status().as_u16();
        let retry_after = resp
            .headers()
            .get("retry-after")
            .and_then(|v| v.to_str().ok())
            .and_then(|v| v.parse().ok());
        let bytes = resp.bytes().await.map_err(|e| ClientError::Transport {
            url: self.base.clone(),
            message: e.to_string(),
        })?;
        if (200..300).contains(&status) {
            return serde_json::from_slice(&bytes).map_err(|e| ClientError::Decode(e.to_string()));
        }
        let err: Value = serde_json::from_slice(&bytes).unwrap_or(Value::Null);
        let e = &err["error"];
        Err(ClientError::Http {
            status,
            code: e["code"]
                .as_str()
                .map(str::to_string)
                .unwrap_or_else(|| format!("http_{status}")),
            message: e["message"].as_str().unwrap_or_default().to_string(),
            details: serde_json::from_value(e["details"].clone()).unwrap_or_default(),
            retry_after,
        })
    }

    async fn get<T: DeserializeOwned>(&self, path: &str) -> Result<T, ClientError> {
        self.call(reqwest::Method::GET, path, None, Duration::ZERO, &[])
            .await
    }

    async fn post<T: DeserializeOwned>(&self, path: &str, body: Value) -> Result<T, ClientError> {
        self.call(
            reqwest::Method::POST,
            path,
            Some(&body),
            Duration::ZERO,
            &[],
        )
        .await
    }

    // --- agent API ---

    pub async fn version(&self) -> Result<VersionInfo, ClientError> {
        self.get("/v1/version").await
    }

    pub async fn submit(
        &self,
        body: &Value,
        idempotency_key: Option<&str>,
    ) -> Result<ActionResource, ClientError> {
        let headers: Vec<(&str, &str)> = idempotency_key
            .map(|k| vec![("idempotency-key", k)])
            .unwrap_or_default();
        self.call(
            reqwest::Method::POST,
            "/v1/actions",
            Some(body),
            Duration::ZERO,
            &headers,
        )
        .await
    }

    pub async fn get_action(
        &self,
        id: &str,
        wait_seconds: Option<u64>,
    ) -> Result<ActionResource, ClientError> {
        let id = checked_id(id)?;
        let wait = wait_seconds.unwrap_or(0).min(60);
        let path = if wait > 0 {
            format!("/v1/actions/{id}?wait={wait}")
        } else {
            format!("/v1/actions/{id}")
        };
        self.call(
            reqwest::Method::GET,
            &path,
            None,
            Duration::from_secs(wait),
            &[],
        )
        .await
    }

    // --- admin API ---

    pub async fn pending(&self) -> Result<Vec<ApprovalCard>, ClientError> {
        #[derive(serde::Deserialize)]
        struct Items {
            items: Vec<ApprovalCard>,
        }
        let v: Items = self.get(admin_paths::PENDING).await?;
        Ok(v.items)
    }

    pub async fn show(&self, id: &str) -> Result<ApprovalCard, ClientError> {
        let id = checked_id(id)?;
        self.get(&format!("{}/{id}", admin_paths::ACTIONS)).await
    }

    pub async fn decide(
        &self,
        id: &str,
        approve: bool,
        hash: &str,
        message: Option<&str>,
    ) -> Result<ActionResource, ClientError> {
        let id = checked_id(id)?;
        let verb = if approve { "approve" } else { "deny" };
        self.post(
            &format!("{}/{id}/{verb}", admin_paths::ACTIONS),
            with_message(json!({ "action_hash": hash }), message),
        )
        .await
    }

    pub async fn stop(&self, message: Option<&str>) -> Result<GuardStatus, ClientError> {
        self.post(admin_paths::STOP, with_message(json!({}), message))
            .await
    }

    pub async fn resume(&self) -> Result<GuardStatus, ClientError> {
        self.post(admin_paths::RESUME, json!({})).await
    }

    pub async fn freeze(
        &self,
        duration: guard_audit::Dur,
        message: Option<&str>,
    ) -> Result<GuardStatus, ClientError> {
        self.post(
            admin_paths::FREEZE,
            with_message(json!({ "for": duration }), message),
        )
        .await
    }

    pub async fn unfreeze(&self) -> Result<GuardStatus, ClientError> {
        self.post(admin_paths::UNFREEZE, json!({})).await
    }

    pub async fn status(&self) -> Result<GuardStatus, ClientError> {
        self.get(admin_paths::STATUS).await
    }

    pub async fn audit_head(&self) -> Result<Option<AnchorHead>, ClientError> {
        let v: Head = self.get(admin_paths::AUDIT_HEAD).await?;
        Ok(v.head)
    }

    pub async fn audit_show(&self, seq: u64) -> Result<Record, ClientError> {
        self.get(&format!("{}/{seq}", admin_paths::AUDIT_RECORDS))
            .await
    }

    pub async fn audit_verify(&self) -> Result<Option<AnchorHead>, ClientError> {
        #[derive(serde::Deserialize)]
        struct Verified {
            verified: bool,
            #[serde(default)]
            head: Option<AnchorHead>,
        }
        let v: Verified = self.post(admin_paths::AUDIT_VERIFY, json!({})).await?;
        if !v.verified {
            return Err(ClientError::Decode(
                "the server did not report the log as verified".into(),
            ));
        }
        Ok(v.head)
    }

    pub async fn accept_loss(&self) -> Result<GuardStatus, ClientError> {
        self.post(admin_paths::AUDIT_ACCEPT_LOSS, json!({})).await
    }

    /// A one-time URL for the local approval page.
    pub async fn ui_url(&self) -> Result<String, ClientError> {
        let v: Value = self.post(admin_paths::UI_CODE, json!({})).await?;
        v["url"]
            .as_str()
            .filter(|u| u.starts_with("http://") || u.starts_with("https://"))
            .map(str::to_string)
            .ok_or_else(|| ClientError::Decode("no url in the answer".into()))
    }
}

#[derive(serde::Deserialize)]
struct Head {
    #[serde(default)]
    head: Option<AnchorHead>,
}

/// Add `message` to an admin body only when there is one.
fn with_message(mut body: Value, message: Option<&str>) -> Value {
    if let (Some(m), Some(obj)) = (message, body.as_object_mut()) {
        obj.insert("message".into(), json!(m));
    }
    body
}

/// The backend of `guard mcp`: a thin client of the agent HTTP API. The requester is the principal the
/// server reports for this client's token (`GET /v1/version`), read once.
pub struct HttpBackend {
    client: GuardClient,
    principal: tokio::sync::OnceCell<String>,
}

impl HttpBackend {
    pub fn new(client: GuardClient) -> Self {
        HttpBackend {
            client,
            principal: tokio::sync::OnceCell::new(),
        }
    }

    async fn principal(&self) -> Result<&str, ApiError> {
        self.principal
            .get_or_try_init(|| async {
                let v = self.client.version().await.map_err(|e| e.to_api_error())?;
                match Principal::parse(&v.principal) {
                    Ok(p) if p.is_requester() => Ok(v.principal),
                    _ => Err(ApiError::WrongCredentialClass),
                }
            })
            .await
            .map(String::as_str)
    }
}

#[async_trait]
impl McpBackend for HttpBackend {
    async fn submit(
        &self,
        _caller: Option<&Principal>,
        mut body: Map<String, Value>,
    ) -> Result<ActionResource, ApiError> {
        let principal = self.principal().await?;
        body.insert("requester".into(), json!({ "id": principal }));
        self.client
            .submit(&Value::Object(body), None)
            .await
            .map_err(|e| e.to_api_error())
    }

    async fn get(
        &self,
        _caller: Option<&Principal>,
        id: &str,
        wait: Option<Duration>,
    ) -> Result<ActionResource, ApiError> {
        self.client
            .get_action(id, wait.map(|w| w.as_secs()))
            .await
            .map_err(|e| e.to_api_error())
    }
}
