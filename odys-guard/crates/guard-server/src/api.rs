//! The boundary between the interfaces (HTTP, MCP, admin, page) and the engine.

use async_trait::async_trait;
use guard_audit::AnchorHead;
use guard_core::kernel::ListFilter;
use guard_core::principal::Principal;
use guard_core::request::{FieldProblem, ValidatedRequest};
use guard_core::resource::{ActionList, ActionResource};
use serde::{Deserialize, Serialize};
use std::time::Duration;

/// HTTP errors of API.md section 9 (the code is the `error.code`).
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ApiError {
    #[error("invalid JSON: {0}")]
    InvalidJson(String),
    #[error("invalid request")]
    InvalidRequest(Vec<FieldProblem>),
    #[error("missing, malformed or unknown token")]
    Unauthenticated,
    #[error("requester.id does not match the authenticated principal")]
    RequesterMismatch,
    #[error("wrong credential class for this listener")]
    WrongCredentialClass,
    #[error("not found")]
    NotFound,
    #[error("the idempotency key was used for a different action")]
    IdempotencyConflict,
    #[error("payload too large")]
    PayloadTooLarge,
    #[error("the request body was not sent in time")]
    RequestTimeout,
    #[error("unsupported media type")]
    UnsupportedMediaType,
    #[error("rate limited")]
    RateLimited { retry_after_seconds: u64 },
    #[error("guard cannot make safe decisions now: {0}")]
    NotReady(String),
    /// Admin-side refusals (decide on a non-pending action, wrong hash, self-approval, anchor failure...).
    #[error("{message}")]
    Refused { code: String, message: String },
    #[error("internal error: {0}")]
    Internal(String),
}

impl ApiError {
    pub fn http_status(&self) -> u16 {
        match self {
            ApiError::InvalidJson(_) | ApiError::InvalidRequest(_) => 400,
            ApiError::Unauthenticated => 401,
            ApiError::RequesterMismatch | ApiError::WrongCredentialClass => 403,
            ApiError::NotFound => 404,
            ApiError::IdempotencyConflict => 409,
            ApiError::RequestTimeout => 408,
            ApiError::PayloadTooLarge => 413,
            ApiError::UnsupportedMediaType => 415,
            ApiError::RateLimited { .. } => 429,
            ApiError::NotReady(_) => 503,
            ApiError::Refused { .. } => 409,
            ApiError::Internal(_) => 500,
        }
    }
    pub fn code(&self) -> String {
        match self {
            ApiError::InvalidJson(_) => "invalid_json".into(),
            ApiError::InvalidRequest(_) => "invalid_request".into(),
            ApiError::Unauthenticated => "unauthenticated".into(),
            ApiError::RequesterMismatch => "requester_mismatch".into(),
            ApiError::WrongCredentialClass => "wrong_credential_class".into(),
            ApiError::NotFound => "not_found".into(),
            ApiError::IdempotencyConflict => "idempotency_conflict".into(),
            ApiError::PayloadTooLarge => "payload_too_large".into(),
            ApiError::RequestTimeout => "request_timeout".into(),
            ApiError::UnsupportedMediaType => "unsupported_media_type".into(),
            ApiError::RateLimited { .. } => "rate_limited".into(),
            ApiError::NotReady(_) => "not_ready".into(),
            ApiError::Refused { code, .. } => code.clone(),
            ApiError::Internal(_) => "internal".into(),
        }
    }
}

/// The answer to a submit: the resource, and whether it is an idempotent replay.
#[derive(Debug, Clone, PartialEq)]
pub struct Submitted {
    pub resource: ActionResource,
    pub replay: bool,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct VersionInfo {
    pub version: String,
    pub api: String,
    pub policy_sha256: String,
    pub chain_id: String,
    pub principal: String,
}

/// What an approver is shown (DESIGN.md section 6): Guard's verified block, rendered from its own
/// record, and the agent's claims, redacted, escaped and labelled.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ApprovalCard {
    pub resource: ActionResource,
    /// "Verified by Guard": action, target, live state, exact change, pins, compensation, budgets and
    /// cooldowns it will consume. Full, never truncated, never from agent text.
    pub verified: serde_json::Value,
    /// "Claimed by the agent": reason, decision_ref, evidence, labels. Already redacted and stripped of
    /// control characters, ANSI escapes and bidirectional overrides; capped in length.
    pub claimed: serde_json::Value,
    /// Gates that would refuse right now ("would be blocked now by cooldown_active").
    pub live_gates: Vec<guard_core::reason::Reason>,
}

/// `guard status`: Guard's own state.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct GuardStatus {
    pub ready: bool,
    /// The recovery-mode finding (`chain_broken`, `anchor_unreadable`, `anchor_missing`,
    /// `state_reset_unconfirmed`, `clock_ahead`, `replay_failed`; DESIGN.md section 7), `None` outside
    /// recovery mode.
    pub recovery_mode: Option<String>,
    /// What the finding was, in words.
    #[serde(default)]
    pub recovery_detail: Option<String>,
    /// Why Guard is not ready outside recovery mode (the genesis record not yet anchored, a log that
    /// cannot be written).
    #[serde(default)]
    pub not_ready: Option<String>,
    /// The head the in-cluster anchor was last seen to hold (`None` with `audit.anchor: none`).
    #[serde(default)]
    pub anchored: Option<AnchorHead>,
    pub stop: bool,
    pub stop_configmap: Option<String>,
    pub freeze_until: Option<String>,
    pub mode: String,
    pub admission_validation_actions: Vec<String>,
    /// `admission_validation_actions` and `admission_observing_only` are about the first three
    /// policies; `guard-stop` is reported apart because its binding always denies.
    pub admission_observing_only: bool,
    #[serde(default)]
    pub admission_stop: bool,
    pub head: Option<AnchorHead>,
    pub anchor: String,
    pub pending: usize,
    pub policy_sha256: String,
}

/// Everything the agent and admin interfaces need from the engine.
#[async_trait]
pub trait GuardApi: Send + Sync {
    // agent side
    async fn submit(
        &self,
        req: ValidatedRequest,
        idempotency_key: Option<String>,
    ) -> Result<Submitted, ApiError>;
    /// Record a 400/401/403 refusal when a principal is known (a digest of the body, never the body).
    async fn record_rejection(&self, principal: &Principal, code: &str, body: &[u8]);
    async fn get(
        &self,
        principal: &Principal,
        id: &str,
        wait: Option<Duration>,
    ) -> Result<ActionResource, ApiError>;
    async fn list(&self, principal: &Principal, filter: ListFilter)
    -> Result<ActionList, ApiError>;
    async fn policy_view(&self, principal: &Principal) -> Result<serde_json::Value, ApiError>;
    async fn version(&self, principal: &Principal) -> Result<VersionInfo, ApiError>;

    // admin side (operator principals only; the listener checks the class)
    async fn pending(&self) -> Result<Vec<ApprovalCard>, ApiError>;
    async fn show(&self, id: &str) -> Result<ApprovalCard, ApiError>;
    async fn decide(
        &self,
        operator: &Principal,
        id: &str,
        approve: bool,
        shown_hash: &str,
        message: Option<String>,
    ) -> Result<ActionResource, ApiError>;
    async fn stop(
        &self,
        operator: &Principal,
        message: Option<String>,
    ) -> Result<GuardStatus, ApiError>;
    async fn resume(&self, operator: &Principal) -> Result<GuardStatus, ApiError>;
    async fn freeze(
        &self,
        operator: &Principal,
        duration: guard_audit::Dur,
        message: Option<String>,
    ) -> Result<GuardStatus, ApiError>;
    async fn unfreeze(&self, operator: &Principal) -> Result<GuardStatus, ApiError>;
    async fn status(&self) -> GuardStatus;
    async fn audit_head(&self) -> Option<AnchorHead>;
    async fn audit_show(&self, seq: u64) -> Result<guard_audit::Record, ApiError>;
    async fn audit_verify(&self) -> Result<Option<AnchorHead>, ApiError>;
    async fn accept_loss(&self, operator: &Principal) -> Result<GuardStatus, ApiError>;

    // probes
    fn ready(&self) -> Result<(), String>;
    fn metrics(&self) -> String;
}
