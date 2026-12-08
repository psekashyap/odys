//! The kernel's state, all of it reconstructible from the audit log (DESIGN.md section 4).

use super::BucketState;
use crate::action::TargetKey;
use crate::policy::Policy;
use crate::reason::{Decision, Mode, Phase, Reason, Status};
use guard_audit::{AnchorHead, UnixMillis};
use serde::Serialize;
use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

#[derive(Clone, Debug, Default, Serialize)]
pub struct State {
    pub chain_id: String,
    pub cluster_uid: String,
    /// The policy in force (from the latest `policy_loaded`).
    pub policy: Option<Arc<Policy>>,
    pub policy_sha256: String,
    pub mode_floor: Mode,
    pub stop: Option<StopLatch>,
    pub runtime_freeze: Option<RuntimeFreeze>,
    /// Keyed by bucket id: `global`, `action:<name>`, `target:<key>`, `requester:<principal>`.
    pub buckets: BTreeMap<String, BucketState>,
    /// Starts inside the longest window any rule looks at (cooldowns, blast radius).
    pub starts: Vec<StartFact>,
    /// Every action, open or closed.
    pub actions: BTreeMap<String, ActionEntry>,
    /// Idempotency digest -> (action id, action hash).
    pub idempotency: BTreeMap<String, (String, String)>,
    /// The highest timestamp applied: the kernel's clock never runs backwards.
    pub high_ts: UnixMillis,
    pub head: Option<AnchorHead>,
    /// Sequence numbers of grants that never counted (`unconfirmed`).
    pub void_seqs: BTreeSet<u64>,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct StopLatch {
    pub by: String,
    pub since: UnixMillis,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct RuntimeFreeze {
    pub by: String,
    pub until: UnixMillis,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct StartFact {
    pub at: UnixMillis,
    pub action_id: String,
    pub action: String,
    pub target_key: TargetKey,
    pub namespace: Option<String>,
    pub target_cooldown: guard_audit::Dur,
    pub pods_affected: i64,
    pub compensation: bool,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct ActionEntry {
    pub id: String,
    pub principal: String,
    pub action: String,
    pub target: Option<serde_json::Value>,
    pub params: serde_json::Value,
    pub decision_ref: Option<String>,
    pub action_hash: String,
    pub mode: Mode,
    pub dry_run: bool,
    pub received_at: UnixMillis,
    pub updated_at: UnixMillis,
    /// The decision at submit (unchanged by a later commit refusal).
    pub decision: Option<Decision>,
    pub status: Option<Status>,
    pub phase: Phase,
    pub reasons: Vec<Reason>,
    pub retry_after_seconds: Option<i64>,
    pub target_key: Option<TargetKey>,
    pub approval: Option<ApprovalEntry>,
    pub execution: Option<ExecutionEntry>,
    pub outcome: Option<OutcomeEntry>,
    pub compensation_id: Option<String>,
    pub compensates: Option<String>,
    /// The `request_received` record, kept for re-evaluation at commit (redacted form).
    pub request: serde_json::Value,
    /// Latest audit record about this action.
    pub audit_ref: Option<AnchorHead>,
    /// For read actions: the data, held in memory only.
    pub result: Option<serde_json::Value>,
}

impl ActionEntry {
    /// Open: awaiting approval, executing, being verified or being compensated (keeps the target busy).
    pub fn is_open(&self) -> bool {
        !matches!(self.phase, Phase::Closed)
    }
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct ApprovalEntry {
    pub requested_at: UnixMillis,
    pub expires_at: UnixMillis,
    pub pins: serde_json::Value,
    pub why: Vec<String>,
    pub state: crate::resource::ApprovalState,
    pub decided_at: Option<UnixMillis>,
    pub decided_by: Option<String>,
    pub decided_seq: Option<u64>,
    pub consumed: bool,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct ExecutionEntry {
    pub started_seq: u64,
    pub started_at: UnixMillis,
    pub mutation: serde_json::Value,
    pub before: serde_json::Value,
    pub window_ends_at: UnixMillis,
    pub compensate: bool,
    pub result: Option<guard_audit::payload::ExecutionResult>,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct OutcomeEntry {
    pub verdict: String,
    pub after: Option<serde_json::Value>,
    pub at: UnixMillis,
}
