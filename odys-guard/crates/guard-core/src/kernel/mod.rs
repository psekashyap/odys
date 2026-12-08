//! The kernel state machine (DESIGN.md sections 4, 5, 6, 10 and 11; section 4.1 documents it as built).
//!
//! Event sourcing with one rule: **[`Kernel::apply`] is the only state transition.** Every step function
//! (`receive`, `evaluate`, `decide`, `commit`, ...) is a pure function of the current state and its
//! inputs that returns the records to write; the shell appends and fsyncs them (and anchors the anchored
//! ones) and only then calls `apply` with the written record. Replay at start-up is `apply` over the
//! whole log, so the state Guard recovers is by construction the state it had.
//!
//! Time is an input: every step takes `now`, and the kernel uses `max(now, highest timestamp applied)`.

mod buckets;
mod freeze;
mod state;

pub use buckets::{BucketState, refill};
pub use freeze::freeze_covers;
pub use state::*;

use crate::action::ActionName;
use crate::health::HealthSnapshot;
use crate::mutation::{DryRunAnswer, ExecResult, Mutation};
use crate::policy::Policy;
use crate::principal::Principal;
use crate::request::ValidatedRequest;
use crate::resource::{ActionList, ActionResource};
use crate::snapshot::{SnapshotResult, StopRead};
use crate::verdict::{Sample, Verdict};
use guard_audit::{Record, RecordBody, UnixMillis};

/// Errors applying a record (a log that the kernel cannot make sense of is damage: recovery mode).
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ApplyError {
    #[error("seq {seq}: {problem}")]
    Bad { seq: u64, problem: String },
}

/// Context every evaluation needs besides the state.
#[derive(Clone, Debug)]
pub struct EvalCtx<'a> {
    pub now: UnixMillis,
    /// Guard's own namespace (always `namespace_protected`).
    pub guard_namespace: &'a str,
    /// The `--mode` floor of `guard serve` (can only make the policy's mode stricter).
    pub mode_floor: crate::reason::Mode,
}

/// The first step of a submit (DESIGN.md section 5, steps 1 and 2).
#[derive(Clone, Debug, PartialEq)]
pub enum Received {
    /// The idempotency key was seen before with the same action hash: return that action, evaluate nothing.
    Replay { action_id: String },
    /// The key was seen with a different action hash: HTTP 409 `idempotency_conflict`.
    Conflict,
    /// An identical action from this principal is still `pending_approval`: return it.
    DuplicatePending { action_id: String },
    /// Record `request_received` (already redacted) and continue with [`Kernel::evaluate`].
    Record(Box<RecordBody>),
}

/// The result of evaluating stages 2 to 5 at submit.
#[derive(Clone, Debug, PartialEq)]
pub enum Evaluated {
    /// Final: write these records (a closing `decision`, or a `decision` then `approval_requested`).
    Records(Vec<RecordBody>),
    /// Tier auto in enforce mode: write this `decision` (not closing), then call [`Kernel::commit`].
    Commit(Box<RecordBody>),
    /// Dry-run mode: send `mutation` with `dryRun=All`, then call [`Kernel::finish_dry_run`].
    DryRun { mutation: Box<Mutation> },
}

/// The result of a commit attempt under the action lock (DESIGN.md section 5, step 6).
#[derive(Clone, Debug, PartialEq)]
pub enum Committed {
    /// Write this `execution_started` (anchored), then send `mutation`.
    Start {
        record: Box<RecordBody>,
        mutation: Box<Mutation>,
    },
    /// A gate no longer holds: this closing `decision` (`blocked` or `denied`) ends the action.
    Close(Box<RecordBody>),
}

/// Why an operator's decision is refused (recorded as `request_rejected` with the operator principal).
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum DecideRefusal {
    #[error("no such action")]
    NotFound,
    #[error("the action is not pending approval")]
    NotPending,
    #[error("the approval has expired")]
    Expired,
    #[error("the hash shown does not match the stored action hash")]
    HashMismatch,
    #[error("only an operator principal may decide")]
    NotOperator,
    #[error("the requester may not decide its own request")]
    SelfApproval,
}

/// What start-up recovery must do after replay (DESIGN.md section 11).
#[derive(Clone, Debug, PartialEq, Default)]
pub struct RecoveryPlan {
    /// Write now: `decision` records closing interrupted actions, `approval_expired`, `unconfirmed`,
    /// `outcome: unknown` for windows that passed.
    pub records: Vec<RecordBody>,
    /// Approved and confirmed, not started, not expired: attempt the commit once.
    pub commit_once: Vec<String>,
    /// Started and confirmed without a result: read the target, then [`Kernel::interrupted_result`].
    pub indeterminate: Vec<String>,
    /// Executed (or timed out / indeterminate) with the window still open: resume watching.
    pub resume_watch: Vec<String>,
    /// A `worsened` outcome without its compensation, inside the compensation window: re-judge from live
    /// state (two samples) before compensating.
    pub rejudge_worsened: Vec<String>,
}

/// Filters of `GET /v1/actions`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ListFilter {
    pub status: Option<crate::reason::Status>,
    pub action: Option<String>,
    pub namespace: Option<String>,
    pub limit: usize,
    pub after: Option<String>,
}

#[derive(Clone, Debug, Default)]
pub struct Kernel {
    state: State,
}

impl Kernel {
    pub fn new() -> Self {
        Kernel::default()
    }

    pub fn state(&self) -> &State {
        &self.state
    }

    /// The only state transition: fold one durably written record into the state.
    pub fn apply(&mut self, record: &Record) -> Result<(), ApplyError> {
        let _ = record;
        unimplemented!("lane kernel: apply")
    }

    /// Rebuild the state from a verified log. `anchored_seq` is what the in-cluster anchor names (`None`
    /// with `audit.anchor: none`: every record counts as confirmed). Records of an anchored type after it,
    /// and records named by an `unconfirmed` record, grant nothing; restrictions are honoured.
    pub fn replay(records: &[Record], anchored_seq: Option<u64>) -> Result<Kernel, ApplyError> {
        let _ = (records, anchored_seq);
        unimplemented!("lane kernel: replay")
    }

    // ---- records about Guard itself ----

    pub fn genesis(chain_id: &str, cluster_uid: &str, now: UnixMillis) -> RecordBody {
        let _ = (chain_id, cluster_uid, now);
        unimplemented!("lane kernel: genesis")
    }

    pub fn policy_loaded(
        &self,
        policy: &Policy,
        source: &str,
        mode_floor: crate::reason::Mode,
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (policy, source, mode_floor, now);
        unimplemented!("lane kernel: policy_loaded")
    }

    // ---- the request path ----

    /// Steps 1 and 2: idempotency lookup, dedupe of an identical pending action, then the
    /// `request_received` record (with free text redacted). `cluster_uid` enters the action hash.
    pub fn receive(
        &self,
        action_id: &str,
        req: &ValidatedRequest,
        idem_digest: Option<&str>,
        now: UnixMillis,
    ) -> Received {
        let _ = (action_id, req, idem_digest, now);
        unimplemented!("lane kernel: receive")
    }

    /// Steps 3 and 4 for a received action: stages 2 to 5 of POLICY.md section 20 with the snapshot and
    /// the STOP ConfigMap read. `snapshot` is `None` when the request was already refused at stage 2 and
    /// no read was needed.
    pub fn evaluate(
        &self,
        action_id: &str,
        snapshot: Option<&SnapshotResult>,
        stop: StopRead,
        ctx: &EvalCtx,
    ) -> Evaluated {
        let _ = (action_id, snapshot, stop, ctx);
        unimplemented!("lane kernel: evaluate")
    }

    /// The closing `decision` of a dry-run request, with the API server's answer.
    pub fn finish_dry_run(
        &self,
        action_id: &str,
        answer: &DryRunAnswer,
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (action_id, answer, now);
        unimplemented!("lane kernel: dry run")
    }

    /// Step 5: an operator approves or denies. On success returns the `approval_decided` record.
    pub fn decide(
        &self,
        action_id: &str,
        operator: &Principal,
        approve: bool,
        shown_hash: &str,
        message: Option<&str>,
        now: UnixMillis,
    ) -> Result<RecordBody, DecideRefusal> {
        let _ = (action_id, operator, approve, shown_hash, message, now);
        unimplemented!("lane kernel: decide")
    }

    /// Step 6, under the action lock: re-evaluate against the current policy, a fresh snapshot and STOP;
    /// check the approval (present, unexpired, unused, bound) and the pins; then debit the four buckets,
    /// start the cooldowns and produce `execution_started` with the mutation, or close the action.
    pub fn commit(
        &self,
        action_id: &str,
        snapshot: &SnapshotResult,
        stop: StopRead,
        ctx: &EvalCtx,
    ) -> Committed {
        let _ = (action_id, snapshot, stop, ctx);
        unimplemented!("lane kernel: commit")
    }

    /// Step 8: the `execution_result` record.
    pub fn applied(&self, action_id: &str, result: &ExecResult, now: UnixMillis) -> RecordBody {
        let _ = (action_id, result, now);
        unimplemented!("lane kernel: applied")
    }

    /// Recovery of a confirmed start without a result: `execution_result` with `execution_indeterminate`
    /// and what could be observed on the target.
    pub fn interrupted_result(
        &self,
        action_id: &str,
        observed: Option<serde_json::Value>,
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (action_id, observed, now);
        unimplemented!("lane kernel: interrupted result")
    }

    /// Step 9: the `outcome` record.
    pub fn observed(
        &self,
        action_id: &str,
        verdict: Verdict,
        why: Option<&str>,
        after: Option<&HealthSnapshot>,
        samples: &[Sample],
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (action_id, verdict, why, after, samples, now);
        unimplemented!("lane kernel: observed")
    }

    /// Whether a `worsened` outcome of `action_id` calls for a compensation (inverse exists, compensate
    /// auto, not itself a compensation, none yet).
    pub fn wants_compensation(&self, action_id: &str) -> bool {
        let _ = action_id;
        unimplemented!("lane kernel: wants compensation")
    }

    /// Step 10: the compensation of `original_id` as a new action `comp_id`, checked only as section 10
    /// lists. Returns `execution_started` (with `compensates`) or a closing `decision` (`blocked`).
    /// The shell first writes the `request_received` of the compensation from
    /// [`Kernel::compensation_received`].
    pub fn compensation_received(
        &self,
        original_id: &str,
        comp_id: &str,
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (original_id, comp_id, now);
        unimplemented!("lane kernel: compensation request")
    }

    pub fn commit_compensation(
        &self,
        comp_id: &str,
        snapshot: &SnapshotResult,
        stop: StopRead,
        ctx: &EvalCtx,
    ) -> Committed {
        let _ = (comp_id, snapshot, stop, ctx);
        unimplemented!("lane kernel: compensation commit")
    }

    /// Expiry of pending approvals at `now`: `approval_expired` records.
    pub fn tick(&self, now: UnixMillis) -> Vec<RecordBody> {
        let _ = now;
        unimplemented!("lane kernel: tick")
    }

    // ---- operator controls ----

    pub fn stop_set(&self, by: &Principal, message: Option<&str>, now: UnixMillis) -> RecordBody {
        let _ = (by, message, now);
        unimplemented!("lane kernel: stop")
    }
    pub fn stop_cleared(&self, by: &Principal, now: UnixMillis) -> RecordBody {
        let _ = (by, now);
        unimplemented!("lane kernel: resume")
    }
    /// A run-time freeze covers all namespaces and actions with `during: block`; a second one can only
    /// extend it.
    pub fn freeze_set(
        &self,
        by: &Principal,
        until: UnixMillis,
        message: Option<&str>,
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (by, until, message, now);
        unimplemented!("lane kernel: freeze")
    }
    pub fn freeze_cleared(&self, by: &Principal, now: UnixMillis) -> RecordBody {
        let _ = (by, now);
        unimplemented!("lane kernel: unfreeze")
    }
    pub fn unconfirmed(&self, seq: u64, why: &str, now: UnixMillis) -> RecordBody {
        let _ = (seq, why, now);
        unimplemented!("lane kernel: unconfirmed")
    }

    /// A read action (`status`, `list_pending`): the compact `read` record.
    pub fn read(
        &self,
        action_id: &str,
        req: &ValidatedRequest,
        allowed: bool,
        now: UnixMillis,
    ) -> RecordBody {
        let _ = (action_id, req, allowed, now);
        unimplemented!("lane kernel: read")
    }

    // ---- start-up ----

    /// What start-up must do after replay (DESIGN.md section 11).
    pub fn recover(&self, now: UnixMillis) -> RecoveryPlan {
        let _ = now;
        unimplemented!("lane kernel: recover")
    }

    // ---- views ----

    pub fn resource(&self, action_id: &str) -> Option<ActionResource> {
        let _ = action_id;
        unimplemented!("lane kernel: resource view")
    }

    /// The caller's own actions, newest first.
    pub fn list(&self, principal: &Principal, filter: &ListFilter) -> ActionList {
        let _ = (principal, filter);
        unimplemented!("lane kernel: list")
    }

    /// Guard's own view of a target for the `status` action (cooldown end, STOP, freeze, busy).
    pub fn guard_view(
        &self,
        target_key: &crate::action::TargetKey,
        now: UnixMillis,
    ) -> crate::resource::GuardView {
        let _ = (target_key, now);
        unimplemented!("lane kernel: guard view")
    }

    /// Whether an action is a read.
    pub fn is_read(action: &crate::request::ActionSel) -> bool {
        matches!(action, crate::request::ActionSel::Known { name } if ActionName::is_read(*name))
    }
}
