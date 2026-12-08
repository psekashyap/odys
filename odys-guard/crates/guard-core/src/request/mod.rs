//! Action requests: strict parsing, validation, typed params and evidence, and the action hash
//! (API.md sections 2, 3, 4, 6, 7 and 16).
//!
//! Validation has two outcomes on purpose. A malformed request (shape, names, sizes, a missing `reason`
//! on a known mutating action) is an HTTP 400 with every problem listed: [`RequestError`]. A request that
//! is well-formed but whose `params` or `evidence` are wrong, or whose action or kind Guard does not
//! support, is a *decision* (`denied` with a reason code), so it is returned inside
//! [`ValidatedRequest`] for the kernel to record and refuse.

mod evidence;
mod hash;
mod params;
mod strict;
mod validate;

use crate::action::{ActionName, Target, TargetKind};
use crate::principal::Principal;
use guard_audit::UnixMillis;
use serde::{Deserialize, Serialize};
use serde_json::Value;

/// Size limits of API.md section 2 (fixed in v0.1).
pub mod limits {
    pub const BODY_BYTES: usize = 64 * 1024;
    pub const REASON_BYTES: usize = 2048;
    pub const EVIDENCE_BYTES: usize = 16 * 1024;
    pub const MAX_SIGNALS: usize = 32;
    pub const STRING_BYTES: usize = 2048;
    pub const REF_BYTES: usize = 256;
    pub const MAX_LINKS: usize = 8;
    pub const UNKNOWN_PARAMS_BYTES: usize = 1024;
    /// Nesting of arrays and objects. Not in API.md: a parser safety bound far above any valid request.
    pub const MAX_DEPTH: usize = 32;
}

/// One problem with a request: a JSON Pointer and text for humans (API.md section 16, `Error`).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct FieldProblem {
    pub field: String,
    pub problem: String,
}

impl FieldProblem {
    pub fn new(field: impl Into<String>, problem: impl Into<String>) -> Self {
        FieldProblem {
            field: field.into(),
            problem: problem.into(),
        }
    }
}

/// Why a request is not processed as an action (an HTTP error, API.md section 9).
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum RequestError {
    /// 400 `invalid_json`: not JSON, duplicate keys, non-finite numbers, wrong top-level type.
    #[error("invalid JSON: {0}")]
    InvalidJson(String),
    /// 400 `invalid_request`, with every problem.
    #[error("invalid request")]
    Invalid(Vec<FieldProblem>),
    /// 403 `requester_mismatch`.
    #[error("requester.id does not match the authenticated principal")]
    RequesterMismatch,
}

/// Parse a body as JSON, refusing duplicate object keys at any depth, non-finite numbers and anything
/// that is not an object at the top level.
///
/// Also refused: a body over [`limits::BODY_BYTES`] (the server answers 413 before calling this; here it
/// is `InvalidJson` as a backstop), bytes that are not UTF-8 (a byte order mark included), nesting deeper
/// than [`limits::MAX_DEPTH`], and, as `Invalid` with every field named, any string or key over
/// [`limits::STRING_BYTES`]. Numbers with a fraction are kept as such: whether one is acceptable depends on
/// where it is (`invalid_params`, or an `opaque` signal value), which [`validate`] decides.
pub fn parse_strict_json(body: &[u8]) -> Result<Value, RequestError> {
    strict::parse(body)
}

/// Typed, validated params of each known action, defaults filled in (API.md section 6).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "action", rename_all = "snake_case")]
pub enum Params {
    Restart,
    Scale {
        replicas: i64,
    },
    Rollback {
        to_revision: Option<i64>,
    },
    DeletePod {
        grace_period_seconds: Option<i64>,
    },
    Cordon,
    Uncordon,
    TerminateDbConnections {
        database: Option<String>,
        user: Option<String>,
        state: DbSessionState,
        min_duration_seconds: i64,
        max_connections: i64,
    },
    Status,
    ListPending,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum DbSessionState {
    #[default]
    IdleInTransaction,
    Idle,
    Any,
}

impl Params {
    /// The params object as echoed in the resource and hashed: defaults filled in, no `action` tag,
    /// absent optionals omitted.
    pub fn to_json(&self) -> Value {
        params::to_json(self)
    }
}

/// Known signal types (API.md section 7).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SignalType {
    PodsCrashlooping,
    PodsNotReady,
    PodOomKilled,
    DeploymentUnavailable,
    RolloutStalled,
    NodeNotReady,
    NodePressure,
    DbConnectionsSaturated,
    Opaque,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum SignalValue {
    Int(i64),
    /// A decimal sent as a string (or a JSON fraction on an `opaque` signal, stored as a string).
    Text(String),
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Signal {
    #[serde(rename = "type")]
    pub ty: SignalType,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    pub source: String,
    pub observed_at: UnixMillis,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<SignalValue>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unit: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub query: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Evidence {
    pub observed_at: UnixMillis,
    pub signals: Vec<Signal>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub summary: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub links: Vec<String>,
}

/// The evidence as the kernel sees it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "state")]
pub enum EvidenceCheck {
    /// No `evidence` field, or an empty `signals` list.
    Missing,
    /// Present and well-formed.
    Valid { evidence: Evidence },
    /// Present and violating the evidence subschema; the problems, for the reason detail.
    Invalid { problems: Vec<FieldProblem> },
}

/// The action as the kernel sees it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "kind")]
pub enum ActionSel {
    Known {
        name: ActionName,
    },
    /// Well-formed but not one of the nine: always `denied` with `unknown_action`.
    Unknown {
        name: String,
    },
}

impl ActionSel {
    /// The action name as sent.
    pub fn as_str(&self) -> &str {
        match self {
            ActionSel::Known { name } => name.as_str(),
            ActionSel::Unknown { name } => name,
        }
    }
}

/// The target as the kernel sees it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "sel")]
pub enum TargetSel {
    None,
    Known {
        target: Target,
    },
    /// A well-formed kind Guard does not act on (`Namespace`, `Secret`, ...): `kind_not_supported`.
    UnsupportedKind {
        namespace: Option<String>,
        kind: String,
        name: String,
    },
}

impl TargetSel {
    /// The `target` member of the action hash input: `{kind, name, namespace?}`, or `None` without a target.
    pub fn hash_json(&self) -> Option<Value> {
        let (namespace, kind, name) = match self {
            TargetSel::None => return None,
            TargetSel::Known { target } => (&target.namespace, target.kind.as_str(), &target.name),
            TargetSel::UnsupportedKind {
                namespace,
                kind,
                name,
            } => (namespace, kind.as_str(), name),
        };
        let mut m = serde_json::Map::new();
        m.insert("kind".into(), Value::from(kind));
        m.insert("name".into(), Value::from(name.as_str()));
        if let Some(ns) = namespace {
            m.insert("namespace".into(), Value::from(ns.as_str()));
        }
        Some(Value::Object(m))
    }
}

/// Self-reported requester labels; recorded after redaction, never authorised on.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct RequesterLabels {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub session: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub on_behalf_of: Option<String>,
}

/// A request that passed admission (not an HTTP error). Free-text fields are NOT yet redacted: the
/// idempotency digest is taken over the request as sent; the shell redacts before recording.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ValidatedRequest {
    pub principal: Principal,
    pub action: ActionSel,
    pub target: TargetSel,
    /// `Ok` with typed params (known action), or the reason the params are refused (`invalid_params`).
    pub params: Result<Params, Vec<FieldProblem>>,
    /// The params as sent (for an unknown action or invalid params: recorded after redaction).
    pub raw_params: Value,
    pub labels: RequesterLabels,
    pub reason: Option<String>,
    pub evidence: EvidenceCheck,
    pub decision_ref: Option<String>,
    pub dry_run: bool,
}

/// Validate a parsed body for `principal`. Checks, in order: top-level shape and unknown fields, sizes,
/// names (no normalisation), `requester.id == principal`, `reason` on a known mutating action; then
/// classifies action, kind, params and evidence for the kernel.
///
/// A wrong JSON type outside `params` and `evidence` is `InvalidJson` (API.md section 9, "wrong types").
/// `requester.id` must be well-formed and equal `principal`; the principal in the result is always the
/// authenticated one. Free text (`reason`, `decision_ref`, labels, evidence text) is carried, unredacted
/// and uninterpreted (SECURITY.md section 5.2).
pub fn validate(body: &Value, principal: &Principal) -> Result<ValidatedRequest, RequestError> {
    validate::validate(body, principal)
}

/// `^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`
pub fn is_dns_label(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 63
        && b.iter()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || *c == b'-')
        && b[0] != b'-'
        && b[b.len() - 1] != b'-'
}

/// `^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`, at most 253 bytes.
pub fn is_dns_subdomain(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 253
        && b.iter()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || *c == b'-' || *c == b'.')
        && b[0].is_ascii_alphanumeric()
        && b[b.len() - 1].is_ascii_alphanumeric()
}

/// The action hash of API.md section 4:
/// `sha256:` + hex(SHA-256(canonical_json({v:1, cluster, action, target:{kind,name,namespace}, params, requester}))).
/// `params` is [`Params::to_json`] for a known action and the redacted params for an unknown one.
pub fn action_hash(
    cluster_uid: &str,
    action: &str,
    target: Option<&Value>,
    params: &Value,
    requester: &Principal,
) -> String {
    hash::digest(&hash::input(cluster_uid, action, target, params, requester))
}

/// The object whose canonical JSON [`action_hash`] hashes. `target` is reduced to `kind`, `name` and
/// `namespace` (null without a target); numbers with a fraction, possible only in the params of an
/// unknown action, are hashed as their decimal text.
pub fn action_hash_input(
    cluster_uid: &str,
    action: &str,
    target: Option<&Value>,
    params: &Value,
    requester: &Principal,
) -> Value {
    hash::input(cluster_uid, action, target, params, requester)
}

/// The idempotency digest (DESIGN.md section 5, step 1): of (principal, `Idempotency-Key`) when the header
/// is present, otherwise of (principal, `decision_ref`, action hash, options) when `decision_ref` is
/// present, otherwise `None` (evaluated afresh). Taken before redaction.
pub fn idempotency_digest(
    principal: &Principal,
    header: Option<&str>,
    decision_ref: Option<&str>,
    action_hash: &str,
    dry_run: bool,
) -> Option<String> {
    hash::idempotency(principal, header, decision_ref, action_hash, dry_run)
}

/// Helper used by tests and the CLI: whether a kind string is one Guard acts on.
pub fn known_kind(s: &str) -> Option<TargetKind> {
    TargetKind::parse(s)
}
