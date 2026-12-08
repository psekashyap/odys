//! The kernel's state, all of it reconstructible from the audit log (DESIGN.md section 4).

use super::BucketState;
use crate::action::TargetKey;
use crate::policy::Policy;
use crate::reason::{Decision, Mode, Phase, Reason, Status};
use crate::request::ValidatedRequest;
use guard_audit::{AnchorHead, Dur, RecordType, UnixMillis};
use serde::Serialize;
use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

#[derive(Clone, Debug, Default, Serialize, PartialEq)]
pub struct State {
    pub chain_id: String,
    pub cluster_uid: String,
    /// The policy in force (from the latest `policy_loaded`). Its canonical form is `policy_sha256`.
    #[serde(skip)]
    pub policy: Option<Arc<Policy>>,
    pub policy_sha256: String,
    pub mode_floor: Mode,
    pub stop: Option<StopLatch>,
    pub runtime_freeze: Option<RuntimeFreeze>,
    /// Keyed by bucket id: `global`, `action:<name>`, `target:<key>`, `requester:<principal>`.
    pub buckets: BTreeMap<String, BucketState>,
    /// Every execution start, in log order (cooldowns and the blast-radius window look back over them).
    pub starts: Vec<StartFact>,
    /// Every action, open or closed.
    pub actions: BTreeMap<String, ActionEntry>,
    /// Idempotency digest -> (action id, action hash).
    pub idempotency: BTreeMap<String, (String, String)>,
    /// The highest timestamp applied: the kernel's clock never runs backwards.
    pub high_ts: UnixMillis,
    pub head: Option<AnchorHead>,
    /// Sequence numbers of records of an anchored type that never counted (`unconfirmed`, or after the
    /// anchored sequence number at replay). A void grant grants nothing; a void restriction holds.
    pub void_seqs: BTreeSet<u64>,
    /// Every record of an anchored type seen, by sequence number (for the `unconfirmed` record).
    pub anchored: BTreeMap<u64, RecordType>,
    /// Grants found void at replay that no `unconfirmed` record names yet: start-up writes one each.
    pub pending_unconfirmed: BTreeSet<u64>,
    /// The latch a `stop_cleared` removed, with that record's seq (restored if the clear is voided).
    pub stop_cleared_from: Option<(u64, StopLatch)>,
    /// The freeze a `freeze_cleared` ended, with that record's seq (restored if the clear is voided).
    pub freeze_cleared_from: Option<(u64, RuntimeFreeze)>,
}

impl State {
    pub fn is_void(&self, seq: u64) -> bool {
        self.void_seqs.contains(&seq)
    }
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

/// Where an action is in the kernel's state machine (DESIGN.md section 4.1). Finer than the API's
/// `phase`, which is derived from it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Step {
    /// `request_received` written; possibly a non-closing `decision` too (require_approval before its
    /// `approval_requested`, or a dry run in flight). Not committable; not open for `target_busy`.
    Received,
    /// A non-closing `decision: allow` at submit in enforce mode: the commit follows under the lock.
    Allowed,
    /// `approval_requested` written, undecided.
    AwaitingApproval,
    /// `approval_decided: approved` (confirmed), not yet started: the commit follows.
    Approved,
    /// `execution_started` written, no `execution_result` yet.
    Executing,
    /// The result is `executed`, `execution_timeout` or `execution_indeterminate`: watching for the
    /// outcome until the window ends.
    Verifying,
    /// The outcome is `worsened` and a compensation is called for: open until the compensation ends,
    /// or until `compensation_deadline` passes without one.
    Compensating,
    Closed,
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
    pub step: Step,
    pub reasons: Vec<Reason>,
    pub retry_after_seconds: Option<i64>,
    pub target_key: Option<TargetKey>,
    pub approval: Option<ApprovalEntry>,
    pub execution: Option<ExecutionEntry>,
    pub outcome: Option<OutcomeEntry>,
    pub compensation_id: Option<String>,
    pub compensates: Option<String>,
    /// Until when a `worsened` action waits for its compensation (one more outcome window).
    pub compensation_deadline: Option<UnixMillis>,
    /// The `request_received` record's data (redacted form).
    pub request: serde_json::Value,
    /// The request as the kernel re-evaluates it at commit (rebuilt from `request`).
    pub req: Option<ValidatedRequest>,
    /// Latest audit record about this action.
    pub audit_ref: Option<AnchorHead>,
    /// For read actions: the data, held in memory only (never set by the kernel; the shell fills it).
    pub result: Option<serde_json::Value>,
    /// A read action (`status`, `list_pending`).
    pub read: bool,
}

impl ActionEntry {
    /// Not closed (awaiting approval, executing, being verified or being compensated, or on its way).
    pub fn is_open(&self) -> bool {
        !matches!(self.step, Step::Closed)
    }

    /// Awaiting an operator's decision (`pending_approval`; expiry is applied by `tick`).
    pub fn is_pending(&self) -> bool {
        self.step == Step::AwaitingApproval
            && self
                .approval
                .as_ref()
                .is_some_and(|a| a.state == crate::resource::ApprovalState::Pending)
    }

    /// Whether the action holds its target for the one-open-action rule at `now` (POLICY.md section
    /// 10): awaiting approval, approved, executing, being verified, or being compensated. A received
    /// action, or one allowed and on its way to commit, does not hold it yet; the commit re-check
    /// settles any race.
    pub fn holds_target(&self, now: UnixMillis) -> bool {
        match self.step {
            Step::AwaitingApproval | Step::Approved | Step::Executing | Step::Verifying => true,
            Step::Compensating => {
                self.compensation_id.is_some()
                    || self.compensation_deadline.is_some_and(|d| now < d)
            }
            Step::Received | Step::Allowed | Step::Closed => false,
        }
    }
}

pub fn phase_of(step: Step) -> Phase {
    match step {
        Step::Received | Step::Allowed | Step::Executing => Phase::Executing,
        Step::AwaitingApproval | Step::Approved => Phase::AwaitingApproval,
        Step::Verifying => Phase::Verifying,
        Step::Compensating => Phase::Compensating,
        Step::Closed => Phase::Closed,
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
    pub pins: serde_json::Value,
    pub before: serde_json::Value,
    pub outcome_window: Dur,
    /// The end of the outcome window: set when the result is recorded (start + window before that).
    pub window_ends_at: UnixMillis,
    pub compensate: bool,
    /// False when the start record was never confirmed by the anchor: nothing was sent.
    pub confirmed: bool,
    pub result: Option<guard_audit::payload::ExecutionResult>,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct OutcomeEntry {
    pub verdict: String,
    pub after: Option<serde_json::Value>,
    pub at: UnixMillis,
}
