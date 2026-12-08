//! Typed `data` payloads of each record type.
//!
//! These are the facts replay and the (later) conformance checker need: the target key, each debit with
//! its bucket, the cooldown started, the expiry, the mode and the pins (DESIGN.md section 7). Nested
//! structures that belong to `guard-core` (the request, the mutation, health snapshots, the policy) are
//! carried as canonical JSON values so this crate stays independent of the kernel.

use crate::record::AnchorHead;
use crate::time::{Dur, UnixMillis};
use serde::{Deserialize, Serialize};
use serde_json::Value;

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Genesis {
    pub chain_id: String,
    pub cluster_uid: String,
    pub guard_version: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Startup {
    pub guard_version: String,
    /// `none` or `configmap`.
    pub anchor: String,
    /// The sequence number the anchor named at start-up, if any.
    pub anchored_seq: Option<u64>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Recovered {
    /// Path a torn final line was moved to, if one was found.
    pub torn_tail_moved_to: Option<String>,
    /// Actions start-up closed or resumed, by id.
    pub closed: Vec<String>,
    pub resumed: Vec<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Unconfirmed {
    /// The record of an anchored type that the anchor did not confirm.
    pub seq: u64,
    pub record_type: String,
    /// `anchor_write_failed`, `after_anchor_at_startup`, `after_anchor_at_reset`, or
    /// `anchor_missing_at_reset` (a `freeze_cleared` kept when the anchor named no kept record).
    pub why: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StateReset {
    pub by: String,
    /// `anchor_missing`, `chain_broken`, `clock_ahead`, `replay_failed` or `state_reset_unconfirmed`.
    pub finding: String,
    pub missing_anchor: Option<AnchorHead>,
    pub first_bad_seq: Option<u64>,
    /// The sequence number the anchor named when recovery began.
    pub anchor_at_recovery: Option<u64>,
    pub moved_aside: Vec<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PolicyLoaded {
    /// The effective policy, every default filled in, as canonical JSON.
    pub policy: Value,
    pub sha256: String,
    /// `file:<path>` or `builtin`.
    pub source: String,
    /// The server's `--mode` floor, if stricter than the policy.
    pub mode_floor: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PolicyRejected {
    pub source: String,
    pub problems: Vec<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TargetWire {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
    pub kind: String,
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub uid: Option<String>,
}

/// `request_received`: the full request after redaction, and the derived keys replay needs.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RequestReceived {
    pub principal: String,
    pub action: String,
    pub target: Option<TargetWire>,
    /// Params with defaults filled in (known action) or the redacted, truncated params (unknown action).
    pub params: Value,
    /// The self-reported requester labels, redacted.
    pub requester_labels: Value,
    pub reason: Option<String>,
    pub evidence: Option<Value>,
    pub decision_ref: Option<String>,
    pub dry_run: bool,
    pub action_hash: String,
    /// Digest of the idempotency key (never the header itself).
    pub idem_digest: Option<String>,
    /// The bucket / cooldown / busy key: `ns/Kind/name`, or `Node/name`. For `delete_pod` it is the
    /// owning workload; it is filled at the submit decision when the snapshot is known.
    pub mode: String,
    /// For a known action whose params failed validation: the problems (`[{field, problem}]`), so that
    /// replay and the submit evaluation refuse it with `invalid_params`. `params` then holds the params
    /// as sent, redacted.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub params_problems: Option<Value>,
    /// For a compensating action (principal `guard:compensation`): the id of the action it undoes.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub compensates: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RequestRejected {
    pub principal: String,
    /// The HTTP error code (`requester_mismatch`, `invalid_request`, ...) or the refused operator call.
    pub code: String,
    pub body_sha256: String,
    pub detail: Option<Value>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ReasonWire {
    pub code: String,
    pub message: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rule: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<Value>,
}

/// `decision`: an evaluation finished.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Decision {
    /// `submit`, `commit` or `recovery`.
    pub stage: String,
    /// `allow`, `require_approval`, `deny` or `block`: what policy decided (enforce semantics).
    pub decision: String,
    /// When this record closes the action: `denied` or `blocked`. `None` when the action continues
    /// (to approval or to commit).
    pub closes_as: Option<String>,
    pub mode: String,
    pub reasons: Vec<ReasonWire>,
    pub target_key: Option<String>,
    pub snapshot_sha256: Option<String>,
    pub retry_after_seconds: Option<i64>,
    /// Dry-run answer of the API server (status, reason, causes), when mode is dry_run.
    pub dry_run_detail: Option<Value>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApprovalRequested {
    pub action_hash: String,
    pub requester: String,
    pub target_key: String,
    pub pins: Value,
    pub requested_at: UnixMillis,
    pub expires_at: UnixMillis,
    /// The `require_approval` reasons (which rules raised it).
    pub why: Vec<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApprovalDecided {
    pub approved: bool,
    pub by: String,
    pub shown_hash: String,
    pub message: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApprovalExpired {
    pub expires_at: UnixMillis,
}

/// One token taken from one bucket.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Debit {
    /// `global`, `action:<name>`, `target:<key>` or `requester:<principal>`.
    pub bucket: String,
    pub capacity: i64,
    pub refill_every: Dur,
    /// Level after the refill at `ts` and before the debit.
    pub level_before: i64,
}

/// The cooldowns an execution start begins.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CooldownStart {
    pub target_key: String,
    pub namespace: Option<String>,
    /// The per-target cooldown of this action under the policy in force.
    pub target_cooldown: Dur,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ApprovalUse {
    /// Sequence number of the `approval_decided` record consumed.
    pub decided_seq: u64,
    pub by: String,
}

/// `execution_started`: the write-ahead (pre) record.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ExecutionStarted {
    pub action: String,
    pub action_hash: String,
    pub target_key: String,
    pub namespace: Option<String>,
    /// The exact mutation Guard is about to send (`guard_core::mutation::Mutation`).
    pub mutation: Value,
    /// UID, generation and the per-action facts checked at commit.
    pub pins: Value,
    /// Empty for a compensation.
    pub debits: Vec<Debit>,
    /// `None` for a compensation.
    pub cooldown: Option<CooldownStart>,
    pub approval: Option<ApprovalUse>,
    pub compensates: Option<String>,
    /// Pods affected, for the per-namespace blast-radius window (0 for a compensation).
    pub pods_affected: i64,
    /// Health snapshot at commit: the outcome baseline.
    pub before: Value,
    pub outcome_window: Dur,
    pub compensate: bool,
}

/// `execution_result`: the post record.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ExecutionResult {
    /// `executed` or `failed`.
    pub status: String,
    /// For `failed`: `execution_error`, `execution_forbidden`, `execution_timeout`, `execution_indeterminate`.
    pub code: Option<String>,
    /// `{status, reason, causes}` from the API server, or `{reason: anchor_unavailable}` and the like.
    pub detail: Option<Value>,
    /// What recovery observed on the target, for an interrupted execution.
    pub observed: Option<Value>,
    pub attempts: u32,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Outcome {
    /// `improved`, `no_change`, `worsened`, `unknown`.
    pub verdict: String,
    pub before: Value,
    pub after: Option<Value>,
    pub window_ends_at: UnixMillis,
    pub samples: u32,
    /// Why `unknown`, when it is.
    pub why: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StopSet {
    pub by: String,
    pub message: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StopCleared {
    pub by: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FreezeSet {
    pub by: String,
    pub until: UnixMillis,
    pub message: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FreezeCleared {
    pub by: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Read {
    pub principal: String,
    pub action: String,
    pub target: Option<TargetWire>,
    /// `executed` or `denied`.
    pub status: String,
    /// Why a read was denied (empty when it was executed).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub reasons: Vec<ReasonWire>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AnchorPublished {
    pub head: AnchorHead,
    pub published_to: Vec<String>,
}
