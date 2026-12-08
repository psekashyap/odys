//! Outbound notifications (API.md section 14): identifiers and typed fields only, never agent text;
//! HMAC-signed webhooks; best effort, never on the decision path.
//!
//! [`Notifier::notify`] puts the event on a bounded queue and returns at once; when the queue is full
//! the event is dropped and counted. One worker task delivers events in order, retrying network
//! errors, 5xx and 429 answers with exponential backoff up to a bounded number of attempts; any other
//! answer is a failure that is logged and not retried. Redirects are not followed. The webhook URL is
//! never logged (a Slack incoming-webhook URL is itself a secret), nor is the signing secret.

use crate::config::NotifierConfig;
use guard_audit::{AnchorHead, UnixMillis};
use guard_core::action::ActionName;
use guard_core::principal::Principal;
use guard_core::reason::Status;
use guard_core::resource::ActionResource;
use hmac::{Hmac, KeyInit, Mac};
use serde::Serialize;
use serde_json::{Map, Value, json};
use sha2::Sha256;
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;
use tokio::sync::mpsc;

/// The `event` values of API.md section 14.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum EventKind {
    ApprovalRequested,
    ApprovalDecided,
    ApprovalExpired,
    ActionExecuted,
    ActionFailed,
    OutcomeWorsened,
    CompensationExecuted,
    StopSet,
    StopCleared,
    FreezeSet,
    FreezeCleared,
    RecoveryModeEntered,
    StateReset,
    AnchorPublished,
    Alert,
}

/// The `kind` of an `alert` event.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum AlertKind {
    AnchorWriteFailing,
    PolicyRejected,
    ExecutionIndeterminate,
    CompensationBlocked,
    DiskLow,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Default)]
pub struct GuardInfo {
    pub cluster: String,
    pub version: String,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct ReasonRef {
    pub code: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rule: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct RequesterId {
    pub id: String,
}

/// The `action` object of a notification: identifiers and typed fields only.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct ActionSummary {
    pub id: String,
    pub action: String,
    pub target: Option<Value>,
    pub params: Value,
    pub requester: RequesterId,
    pub status: Status,
    pub reasons: Vec<ReasonRef>,
    pub action_hash: String,
}

impl ActionSummary {
    /// Built from Guard's resource. Never `reason`, `decision_ref`, evidence or requester labels; the
    /// target keeps only its typed keys; the params of an action Guard does not know (which are agent
    /// text) are left out.
    pub fn from_resource(r: &ActionResource) -> Self {
        let target = r.target.as_ref().and_then(Value::as_object).map(|t| {
            let mut out = Map::new();
            for k in ["namespace", "kind", "name", "uid"] {
                if let Some(v @ Value::String(_)) = t.get(k) {
                    out.insert(k.to_string(), v.clone());
                }
            }
            Value::Object(out)
        });
        // Validated params only: integers, booleans and identifier-shaped strings (API.md section 6);
        // anything else, and every param of an action Guard does not know, is left out.
        let mut params = Map::new();
        if ActionName::parse(&r.action).is_some()
            && let Some(p) = r.params.as_object()
        {
            for (k, v) in p {
                let keep = match v {
                    Value::Number(n) => n.is_i64() || n.is_u64(),
                    Value::Bool(_) => true,
                    Value::String(s) => is_identifier(s),
                    _ => false,
                };
                if keep && is_identifier(k) {
                    params.insert(k.clone(), v.clone());
                }
            }
        }
        let params = Value::Object(params);
        ActionSummary {
            id: r.id.clone(),
            action: r.action.clone(),
            target,
            params,
            requester: RequesterId {
                id: r.requester.id.clone(),
            },
            status: r.status,
            reasons: r
                .reasons
                .iter()
                .map(|x| ReasonRef {
                    code: x.code.as_str(),
                    rule: x.rule.clone(),
                })
                .collect(),
            action_hash: r.action_hash.clone(),
        }
    }
}

/// `^[A-Za-z_][A-Za-z0-9_$.-]{0,62}$`, the identifier pattern of API.md section 6.
fn is_identifier(s: &str) -> bool {
    s.len() <= 63
        && s.bytes()
            .next()
            .is_some_and(|b| b.is_ascii_alphabetic() || b == b'_')
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'$' | b'.' | b'-'))
}

/// `NotificationEvent` of API.md section 16.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct NotificationEvent {
    pub event: EventKind,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub kind: Option<AlertKind>,
    pub at: String,
    /// Filled in by the notifier.
    pub guard: GuardInfo,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub action: Option<ActionSummary>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub by: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub anchor: Option<AnchorHead>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub how_to_view: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub how_to_approve: Option<String>,
}

impl NotificationEvent {
    /// An event about Guard itself (STOP, a freeze, recovery mode, an accepted loss, an anchor).
    pub fn about_guard(event: EventKind, at: UnixMillis) -> Self {
        NotificationEvent {
            event,
            kind: None,
            at: at.to_rfc3339_secs(),
            guard: GuardInfo::default(),
            action: None,
            by: None,
            anchor: None,
            how_to_view: None,
            how_to_approve: None,
        }
    }

    /// An event about an action.
    pub fn about_action(event: EventKind, at: UnixMillis, r: &ActionResource) -> Self {
        let mut e = NotificationEvent::about_guard(event, at);
        let summary = ActionSummary::from_resource(r);
        e.how_to_view = Some(format!("guard show {}", summary.id));
        if event == EventKind::ApprovalRequested {
            e.how_to_approve = Some(format!("guard approve {}", summary.id));
        }
        e.action = Some(summary);
        e
    }

    /// An `alert`.
    pub fn alert(kind: AlertKind, at: UnixMillis) -> Self {
        let mut e = NotificationEvent::about_guard(EventKind::Alert, at);
        e.kind = Some(kind);
        e
    }

    /// The operator who caused the event; only an operator principal is recorded.
    pub fn by(mut self, operator: &Principal) -> Self {
        if operator.is_operator() {
            self.by = Some(operator.to_string());
        }
        self
    }

    /// The published head of an `anchor_published` event.
    pub fn anchor(mut self, head: AnchorHead) -> Self {
        self.anchor = Some(head);
        self
    }
}

/// Where events go. The engine holds an `Arc<dyn Notify>`; `notify` never blocks.
pub trait Notify: Send + Sync {
    fn notify(&self, event: NotificationEvent);
}

/// No notifier configured.
pub struct NoopNotifier;

impl Notify for NoopNotifier {
    fn notify(&self, _: NotificationEvent) {}
}

#[derive(Clone, Debug)]
pub struct NotifierOptions {
    pub queue_capacity: usize,
    pub max_attempts: u32,
    pub initial_backoff: Duration,
    pub max_backoff: Duration,
    /// Per attempt.
    pub timeout: Duration,
}

impl Default for NotifierOptions {
    fn default() -> Self {
        NotifierOptions {
            queue_capacity: 256,
            max_attempts: 5,
            initial_backoff: Duration::from_secs(1),
            max_backoff: Duration::from_secs(60),
            timeout: Duration::from_secs(10),
        }
    }
}

/// Delivery counters.
#[derive(Debug, Default)]
pub struct NotifierStats {
    pub queued: AtomicU64,
    pub delivered: AtomicU64,
    pub failed: AtomicU64,
    pub dropped: AtomicU64,
    pub attempts: AtomicU64,
}

#[derive(Debug, thiserror::Error)]
pub enum NotifierError {
    #[error("notifier.url is not an http or https URL")]
    Url,
    #[error("notifier.kind must be webhook or slack, not {0:?}")]
    Kind(String),
    #[error("cannot read the notifier signing secret {0}: {1}")]
    Secret(PathBuf, String),
    #[error("the notifier signing secret file {0} is empty")]
    EmptySecret(PathBuf),
    #[error("cannot build the HTTP client: {0}")]
    Client(String),
    #[error("the notifier must be started inside the server's runtime")]
    NoRuntime,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Kind {
    Webhook,
    Slack,
}

struct Target {
    url: reqwest::Url,
    kind: Kind,
    secret: Option<Vec<u8>>,
}

/// `sha256=<hex HMAC-SHA256 of body>`, the `X-Guard-Signature` value.
pub fn signature(secret: &[u8], body: &[u8]) -> String {
    match <Hmac<Sha256> as KeyInit>::new_from_slice(secret) {
        Ok(mut mac) => {
            mac.update(body);
            format!("sha256={}", hex::encode(mac.finalize().into_bytes()))
        }
        // HMAC accepts keys of any length; unreachable, and an unsigned body would be refused anyway.
        Err(_) => String::new(),
    }
}

/// Slack mrkdwn needs `&`, `<` and `>` escaped; identifiers also go in code spans so nothing becomes a
/// link or a mention.
fn slack_escape(s: &str) -> String {
    s.chars()
        .filter(|c| *c != '`' && !c.is_control())
        .collect::<String>()
        .replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
}

/// The text of a Slack message for an event.
pub fn slack_text(e: &NotificationEvent) -> String {
    let event = serde_json::to_value(e.event)
        .ok()
        .and_then(|v| v.as_str().map(str::to_string))
        .unwrap_or_default();
    let mut text = format!(
        "ODYS Guard `{}`: *{}*",
        slack_escape(&e.guard.cluster),
        slack_escape(&event)
    );
    if let Some(k) = e.kind {
        let kind = serde_json::to_value(k)
            .ok()
            .and_then(|v| v.as_str().map(str::to_string))
            .unwrap_or_default();
        text.push_str(&format!(" `{}`", slack_escape(&kind)));
    }
    if let Some(a) = &e.action {
        let target = a
            .target
            .as_ref()
            .and_then(Value::as_object)
            .map(|t| {
                let g = |k: &str| t.get(k).and_then(Value::as_str).unwrap_or("");
                if g("namespace").is_empty() {
                    format!("{}/{}", g("kind"), g("name"))
                } else {
                    format!("{}/{}/{}", g("namespace"), g("kind"), g("name"))
                }
            })
            .unwrap_or_default();
        text.push_str(&format!(
            " `{}` `{}` on `{}` by `{}`: `{}`",
            slack_escape(&a.id),
            slack_escape(&a.action),
            slack_escape(&target),
            slack_escape(&a.requester.id),
            slack_escape(a.status.as_str()),
        ));
    }
    if let Some(by) = &e.by {
        text.push_str(&format!(" by `{}`", slack_escape(by)));
    }
    if let Some(h) = &e.anchor {
        text.push_str(&format!(" head `{}:{}`", h.seq, slack_escape(&h.hash)));
    }
    if let Some(v) = &e.how_to_view {
        text.push_str(&format!(". View: `{}`", slack_escape(v)));
    }
    text
}

fn payload(kind: Kind, e: &NotificationEvent) -> Result<Vec<u8>, serde_json::Error> {
    match kind {
        Kind::Webhook => serde_json::to_vec(e),
        Kind::Slack => serde_json::to_vec(&json!({ "text": slack_text(e) })),
    }
}

/// reqwest is built with `rustls-no-provider`: install ring, the provider the workspace chose (kube
/// uses it too), once for the process. An error only means a provider is already installed. rustls
/// 0.23.48 deprecates the ring provider for lacking post-quantum key exchange; replacing the provider
/// is a workspace decision, not this module's.
pub fn install_crypto_provider() {
    #[allow(deprecated)]
    let provider = rustls::crypto::ring::default_provider();
    let _ = provider.install_default();
}

/// The running notifier: a handle on the queue.
#[derive(Clone)]
pub struct Notifier {
    tx: mpsc::Sender<NotificationEvent>,
    guard: GuardInfo,
    stats: Arc<NotifierStats>,
}

impl Notifier {
    /// Start with the default options. Must be called inside the server's tokio runtime.
    pub fn start(cfg: &NotifierConfig, version: &str) -> Result<Self, NotifierError> {
        Notifier::start_with(cfg, version, NotifierOptions::default())
    }

    pub fn start_with(
        cfg: &NotifierConfig,
        version: &str,
        opts: NotifierOptions,
    ) -> Result<Self, NotifierError> {
        let kind = match cfg.kind.as_str() {
            "webhook" => Kind::Webhook,
            "slack" => Kind::Slack,
            other => return Err(NotifierError::Kind(other.to_string())),
        };
        let url = reqwest::Url::parse(&cfg.url).map_err(|_| NotifierError::Url)?;
        if !matches!(url.scheme(), "http" | "https") || url.host_str().is_none() {
            return Err(NotifierError::Url);
        }
        let secret = match &cfg.signing_secret_file {
            Some(path) => {
                let raw = std::fs::read(path)
                    .map_err(|e| NotifierError::Secret(path.clone(), e.to_string()))?;
                let mut s = raw;
                while s.last().is_some_and(|b| *b == b'\n' || *b == b'\r') {
                    s.pop();
                }
                if s.is_empty() {
                    return Err(NotifierError::EmptySecret(path.clone()));
                }
                Some(s)
            }
            None => None,
        };
        let handle = tokio::runtime::Handle::try_current().map_err(|_| NotifierError::NoRuntime)?;
        install_crypto_provider();
        let client = reqwest::Client::builder()
            .redirect(reqwest::redirect::Policy::none())
            .timeout(opts.timeout)
            .build()
            .map_err(|e| NotifierError::Client(e.without_url().to_string()))?;
        let (tx, rx) = mpsc::channel(opts.queue_capacity.max(1));
        let stats = Arc::new(NotifierStats::default());
        let target = Target { url, kind, secret };
        handle.spawn(run(rx, client, target, opts, stats.clone()));
        Ok(Notifier {
            tx,
            guard: GuardInfo {
                cluster: cfg.cluster_name.clone().unwrap_or_default(),
                version: version.to_string(),
            },
            stats,
        })
    }

    pub fn stats(&self) -> &NotifierStats {
        &self.stats
    }

    /// Prometheus text for the delivery counters.
    pub fn metrics(&self) -> String {
        let s = &self.stats;
        format!(
            "# TYPE guard_notifications_total counter\n\
             guard_notifications_total{{result=\"delivered\"}} {}\n\
             guard_notifications_total{{result=\"failed\"}} {}\n\
             guard_notifications_total{{result=\"dropped\"}} {}\n",
            s.delivered.load(Ordering::Relaxed),
            s.failed.load(Ordering::Relaxed),
            s.dropped.load(Ordering::Relaxed),
        )
    }
}

impl Notify for Notifier {
    fn notify(&self, mut event: NotificationEvent) {
        event.guard = self.guard.clone();
        match self.tx.try_send(event) {
            Ok(()) => {
                self.stats.queued.fetch_add(1, Ordering::Relaxed);
            }
            Err(e) => {
                self.stats.dropped.fetch_add(1, Ordering::Relaxed);
                let reason = match e {
                    mpsc::error::TrySendError::Full(_) => "queue full",
                    mpsc::error::TrySendError::Closed(_) => "notifier stopped",
                };
                tracing::warn!(reason, "notification dropped");
            }
        }
    }
}

async fn run(
    mut rx: mpsc::Receiver<NotificationEvent>,
    client: reqwest::Client,
    target: Target,
    opts: NotifierOptions,
    stats: Arc<NotifierStats>,
) {
    while let Some(event) = rx.recv().await {
        let body = match payload(target.kind, &event) {
            Ok(b) => b,
            Err(e) => {
                stats.failed.fetch_add(1, Ordering::Relaxed);
                tracing::warn!(error = %e, "notification not serialisable");
                continue;
            }
        };
        if deliver(&client, &target, &body, &opts, &stats).await {
            stats.delivered.fetch_add(1, Ordering::Relaxed);
        } else {
            stats.failed.fetch_add(1, Ordering::Relaxed);
            tracing::warn!(event = ?event.event, "notification not delivered");
        }
    }
}

/// One event, with retries. `true` when a 2xx answer was received.
async fn deliver(
    client: &reqwest::Client,
    target: &Target,
    body: &[u8],
    opts: &NotifierOptions,
    stats: &NotifierStats,
) -> bool {
    let mut backoff = opts.initial_backoff;
    let attempts = opts.max_attempts.max(1);
    for attempt in 1..=attempts {
        stats.attempts.fetch_add(1, Ordering::Relaxed);
        let mut req = client
            .post(target.url.clone())
            .header(reqwest::header::CONTENT_TYPE, "application/json")
            .body(body.to_vec());
        if target.kind == Kind::Webhook
            && let Some(secret) = &target.secret
        {
            req = req.header("x-guard-signature", signature(secret, body));
        }
        let retry = match req.send().await {
            Ok(resp) if resp.status().is_success() => return true,
            Ok(resp) => {
                let status = resp.status();
                tracing::warn!(
                    attempt,
                    status = status.as_u16(),
                    "notification answered with an error"
                );
                status.is_server_error() || status == reqwest::StatusCode::TOO_MANY_REQUESTS
            }
            Err(e) => {
                tracing::warn!(attempt, error = %e.without_url(), "notification delivery failed");
                true
            }
        };
        if !retry {
            return false;
        }
        if attempt < attempts {
            tokio::time::sleep(backoff).await;
            backoff = backoff.saturating_mul(2).min(opts.max_backoff);
        }
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;
    use guard_core::reason::{Decision, Mode, Phase, Reason, ReasonCode};
    use guard_core::resource::RequesterRef;

    fn resource(action: &str) -> ActionResource {
        ActionResource {
            id: "act_01JEKQ1B5T9M3C7A2D8F6G4H0J".into(),
            status: Status::PendingApproval,
            phase: Phase::AwaitingApproval,
            decision: Decision::RequireApproval,
            mode: Mode::Enforce,
            action: action.into(),
            target: Some(
                json!({"namespace": "shop", "kind": "Deployment", "name": "checkout",
                                "uid": "u-1", "note": "<!channel> click http://evil"}),
            ),
            params: json!({"to_revision": 6, "args": ["<!here>"], "user": "<!here>", "state": "idle"}),
            requester: RequesterRef {
                id: "agent:claude-code".into(),
            },
            decision_ref: Some("<!channel> see http://evil.example".into()),
            action_hash: format!("sha256:{}", "4".repeat(64)),
            reasons: vec![
                Reason::new(ReasonCode::ApprovalRequired, "agent said <!channel>")
                    .rule("actions.rollback.tier"),
            ],
            approval: None,
            outcome: None,
            result: None,
            compensates: None,
            audit_ref: AnchorHead {
                seq: 1,
                hash: "h".into(),
            },
            retry_after_seconds: None,
            created_at: "x".into(),
            updated_at: "x".into(),
        }
    }

    #[test]
    fn summary_has_no_free_text() {
        let e = NotificationEvent::about_action(
            EventKind::ApprovalRequested,
            UnixMillis(1_765_189_260_000),
            &resource("rollback"),
        );
        let s = serde_json::to_string(&e).unwrap();
        assert!(
            !s.contains("channel") && !s.contains("evil") && !s.contains("here"),
            "{s}"
        );
        assert!(!s.contains("message"));
        let v: Value = serde_json::from_str(&s).unwrap();
        assert_eq!(v["event"], "approval_requested");
        assert_eq!(v["at"], "2025-12-08T10:21:00Z");
        assert_eq!(v["action"]["reasons"][0]["code"], "approval_required");
        assert_eq!(v["action"]["reasons"][0]["rule"], "actions.rollback.tier");
        assert_eq!(v["action"]["target"]["uid"], "u-1");
        assert_eq!(
            v["action"]["params"],
            json!({"to_revision": 6, "state": "idle"})
        );
        assert!(v["action"]["target"].get("note").is_none());
        assert_eq!(
            v["how_to_approve"],
            "guard approve act_01JEKQ1B5T9M3C7A2D8F6G4H0J"
        );
        assert!(v.get("kind").is_none() && v.get("by").is_none());
    }

    #[test]
    fn unknown_action_params_are_left_out() {
        let e = NotificationEvent::about_action(
            EventKind::ActionFailed,
            UnixMillis(0),
            &resource("kubectl.exec"),
        );
        assert_eq!(e.action.unwrap().params, json!({}));
        assert!(e.how_to_approve.is_none());
    }

    #[test]
    fn by_only_records_operators() {
        let e = NotificationEvent::about_guard(EventKind::StopSet, UnixMillis(0))
            .by(&Principal::parse("operator:alice").unwrap());
        assert_eq!(e.by.as_deref(), Some("operator:alice"));
        let e = NotificationEvent::about_guard(EventKind::StopSet, UnixMillis(0))
            .by(&Principal::parse("agent:x").unwrap());
        assert!(e.by.is_none());
        let a = NotificationEvent::alert(AlertKind::DiskLow, UnixMillis(0));
        let v = serde_json::to_value(&a).unwrap();
        assert_eq!(v["event"], "alert");
        assert_eq!(v["kind"], "disk_low");
    }

    #[test]
    fn slack_text_is_inert() {
        let mut e = NotificationEvent::about_action(
            EventKind::ApprovalRequested,
            UnixMillis(0),
            &resource("rollback"),
        );
        e.guard.cluster = "kind-<!here>".into();
        let t = slack_text(&e);
        assert!(!t.contains('<') && !t.contains('>'), "{t}");
        assert!(t.contains("`act_01JEKQ1B5T9M3C7A2D8F6G4H0J`"));
        assert!(t.contains("guard show act_01JEKQ1B5T9M3C7A2D8F6G4H0J"));
    }

    #[test]
    fn hmac_signature_known_vector() {
        // RFC 4231 test case 2.
        assert_eq!(
            signature(b"Jefe", b"what do ya want for nothing?"),
            "sha256=5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843"
        );
    }
}
