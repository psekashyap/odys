//! The action resource of API.md section 4, as returned by POST and GET and carried by MCP results.

use crate::health::HealthSnapshot;
use crate::reason::{Decision, Mode, Phase, Reason, Status};
use guard_audit::AnchorHead;
use serde::{Deserialize, Serialize};
use serde_json::Value;

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct ActionResource {
    pub id: String,
    pub status: Status,
    pub phase: Phase,
    pub decision: Decision,
    pub mode: Mode,
    pub action: String,
    pub target: Option<Value>,
    pub params: Value,
    pub requester: RequesterRef,
    #[serde(default)]
    pub decision_ref: Option<String>,
    pub action_hash: String,
    pub reasons: Vec<Reason>,
    #[serde(default)]
    pub approval: Option<ApprovalView>,
    #[serde(default)]
    pub outcome: Option<OutcomeView>,
    #[serde(default)]
    pub result: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub compensates: Option<String>,
    pub audit_ref: AnchorHead,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub retry_after_seconds: Option<i64>,
    pub created_at: String,
    pub updated_at: String,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct RequesterRef {
    pub id: String,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ApprovalState {
    Pending,
    Approved,
    Denied,
    Expired,
    Voided,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct ApprovalView {
    pub state: ApprovalState,
    pub requested_at: String,
    pub expires_at: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub decided_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub decided_by: Option<String>,
    pub how_to_approve: String,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum VerdictView {
    Pending,
    Improved,
    NoChange,
    Worsened,
    Unknown,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CompensationState {
    None,
    NotAvailable,
    Executed,
    Blocked,
    Failed,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct CompensationView {
    pub state: CompensationState,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub action_id: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct OutcomeView {
    pub verdict: VerdictView,
    pub window_ends_at: String,
    pub before: Option<HealthSnapshot>,
    pub after: Option<HealthSnapshot>,
    pub compensation: CompensationView,
}

/// `{ "items": [...], "next": ... }` of `GET /v1/actions` and `list_pending`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct ActionList {
    pub items: Vec<ActionResource>,
    pub next: Option<String>,
}

/// The `result` of the `status` action (API.md section 16, `StatusResult`).
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StatusResult {
    pub health: HealthSnapshot,
    pub healthy: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub paused: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub hpa: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gitops: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pdb: Option<PdbView>,
    pub guard: GuardView,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PdbView {
    pub matching: i64,
    pub disruptions_allowed: i64,
    pub reliable: bool,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct GuardView {
    pub stop: bool,
    pub freeze: bool,
    pub busy: bool,
    pub cooldown_until: Option<String>,
}
