//! The kernel state machine (DESIGN.md sections 4, 5, 6, 10 and 11; section 4.1 documents it as built).
//!
//! Event sourcing with one rule: **[`Kernel::apply`] is the only state transition.** Every step function
//! (`receive`, `evaluate`, `decide`, `commit`, ...) is a pure function of the current state and its
//! inputs that returns the records to write; the shell appends and fsyncs them (and anchors the anchored
//! ones) and only then calls `apply` with the written record. Replay at start-up is `apply` over the
//! whole log, so the state Guard recovers is by construction the state it had.
//!
//! Time is an input: every step takes `now`, and the kernel uses `max(now, highest timestamp applied)`.
//!
//! The shell's contract: it applies every record it writes, in log order. For a grant (an approval, a
//! `stop_cleared`, a `freeze_cleared`) whose anchor write failed it writes [`Kernel::unconfirmed`] next
//! and applies it too, before releasing the lock; applying `unconfirmed` voids the grant. An
//! `execution_started` is always applied (its debits stand); when its anchor write fails the shell
//! records [`Kernel::applied`] with `anchor_unavailable` and sends nothing.

mod apply;
mod buckets;
mod codec;
mod freeze;
mod gates;
mod operator;
mod recover;
mod state;
mod steps;
mod views;

pub use buckets::{BucketState, refill};
pub use freeze::freeze_covers;
pub use operator::{CLAIMED_STRING_BYTES, OutcomePlan, inert_text, inert_value};
pub use state::*;

use crate::action::ActionName;
use crate::mutation::Mutation;
use crate::policy::Policy;
use crate::reason::{Reason, ReasonCode};
use guard_audit::{Record, RecordBody, RecordType, UnixMillis};
use std::borrow::Cow;

/// Errors applying a record (a log that the kernel cannot make sense of is damage: recovery mode).
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ApplyError {
    #[error("seq {seq}: {problem}")]
    Bad { seq: u64, problem: String },
}

impl ApplyError {
    /// The sequence number of the record that was refused.
    pub fn seq(&self) -> u64 {
        match self {
            ApplyError::Bad { seq, .. } => *seq,
        }
    }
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
    /// Dry-run mode: write `record` (a `decision` that does not close the action), send `mutation`
    /// with `dryRun=All`, then write [`Kernel::finish_dry_run`], which closes it.
    DryRun {
        record: Box<RecordBody>,
        mutation: Box<Mutation>,
    },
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

impl DecideRefusal {
    pub fn code(&self) -> &'static str {
        match self {
            DecideRefusal::NotFound => "not_found",
            DecideRefusal::NotPending => "not_pending",
            DecideRefusal::Expired => "approval_expired",
            DecideRefusal::HashMismatch => "hash_mismatch",
            DecideRefusal::NotOperator => "not_operator",
            DecideRefusal::SelfApproval => "self_approval",
        }
    }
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
    /// A compensation received but not started, inside its window, as `(original, compensation)`:
    /// re-judge the original from live state, then commit that compensation or close it with
    /// [`Kernel::compensation_interrupted`].
    pub resume_compensation: Vec<(String, String)>,
    /// A `worsened` outcome left without a compensation whose window has passed: alert a human.
    pub unresolved_worsened: Vec<String>,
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

/// The sampling interval of the outcome watcher (DESIGN.md section 10).
pub const OUTCOME_SAMPLE_INTERVAL: guard_audit::Dur = guard_audit::Dur::secs(10);
/// How long after the end of an outcome window `tick` waits for the watcher before it records
/// `outcome: unknown` itself.
pub const OUTCOME_GRACE: guard_audit::Dur = guard_audit::Dur::secs(60);
/// How long idempotency keys are remembered (API.md section 10).
pub const IDEMPOTENCY_TTL: guard_audit::Dur = guard_audit::Dur::hours(24);

#[derive(Clone, Debug, Default)]
pub struct Kernel {
    state: State,
    /// `unconfirmed` records that replay found to name nothing they could void ([`marker_counts`]),
    /// by their own sequence numbers. Not part of the state: it only says how to fold the log read.
    dead_markers: std::collections::BTreeSet<u64>,
}

/// Whether the `unconfirmed` record at `marker_seq` voids the record it names. Guard names only a
/// record it wrote earlier, of a type whose effect waits for the anchor; anything else was appended
/// by someone else and names nothing. For an `execution_started` there is one more case: Guard writes
/// a marker for a start only at a start-up that finds the start after the anchored record, and the
/// anchor can pass that start only by naming a record written after the marker. So a marker the
/// anchor does not cover cannot take back a start the anchor does cover: that change was sent.
pub(crate) fn marker_counts(
    marker_seq: u64,
    named_seq: u64,
    named_type: Option<RecordType>,
    anchored_seq: Option<u64>,
) -> bool {
    if named_seq >= marker_seq {
        return false;
    }
    let Some(ty) = named_type.filter(|t| t.is_anchored()) else {
        return false;
    };
    !(ty == RecordType::ExecutionStarted
        && anchored_seq.is_some_and(|a| marker_seq > a && named_seq <= a))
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
        let dead = self.dead_markers.contains(&record.seq);
        apply::apply(&mut self.state, record, dead)
    }

    /// Rebuild the state from a verified log. `anchored_seq` is what the in-cluster anchor names (`None`
    /// with `audit.anchor: none`: every record counts as confirmed). Records of an anchored type after it,
    /// and records named by an `unconfirmed` record, grant nothing; restrictions are honoured.
    pub fn replay(records: &[Record], anchored_seq: Option<u64>) -> Result<Kernel, ApplyError> {
        let first = records.first().ok_or(ApplyError::Bad {
            seq: 0,
            problem: "an empty log has no genesis".into(),
        })?;
        if first.ty != RecordType::Genesis {
            return Err(ApplyError::Bad {
                seq: first.seq,
                problem: "the log does not begin with genesis".into(),
            });
        }
        for w in records.windows(2) {
            if w[1].seq != w[0].seq + 1 {
                return Err(ApplyError::Bad {
                    seq: w[1].seq,
                    problem: format!("sequence gap after {}", w[0].seq),
                });
            }
        }
        let mut k = Kernel::new();
        // Which records never counted is known before any of them is applied.
        let mut named = std::collections::BTreeSet::new();
        let type_of = |seq: u64| {
            seq.checked_sub(first.seq)
                .and_then(|i| usize::try_from(i).ok())
                .and_then(|i| records.get(i))
                .map(|r| r.ty)
        };
        for r in records.iter().filter(|r| r.ty == RecordType::Unconfirmed) {
            if let Ok(u) = r.payload::<guard_audit::payload::Unconfirmed>() {
                if marker_counts(r.seq, u.seq, type_of(u.seq), anchored_seq) {
                    named.insert(u.seq);
                } else {
                    k.dead_markers.insert(r.seq);
                }
            }
        }
        k.state.void_seqs.extend(named.iter().copied());
        if let Some(a) = anchored_seq {
            for r in records.iter().filter(|r| r.seq > a && r.ty.is_anchored()) {
                k.state.void_seqs.insert(r.seq);
                let grant = match r.ty {
                    RecordType::ApprovalDecided => r
                        .data
                        .get("approved")
                        .and_then(|v| v.as_bool())
                        .unwrap_or(false),
                    RecordType::StopCleared
                    | RecordType::FreezeCleared
                    | RecordType::ExecutionStarted => true,
                    _ => false,
                };
                if grant && !named.contains(&r.seq) {
                    k.state.pending_unconfirmed.insert(r.seq);
                }
            }
        }
        for r in records {
            k.apply(r)?;
        }
        Ok(k)
    }

    // ---- helpers ----

    /// The kernel's clock: never earlier than the highest timestamp applied.
    fn t(&self, now: UnixMillis) -> UnixMillis {
        now.max(self.state.high_ts)
    }

    /// The policy in force, or the built-in default (which allows nothing) before any is loaded.
    fn policy(&self) -> Cow<'_, Policy> {
        match &self.state.policy {
            Some(p) => Cow::Borrowed(p.as_ref()),
            None => Cow::Owned(Policy::builtin_default()),
        }
    }

    fn body(
        &self,
        ty: RecordType,
        t: UnixMillis,
        action_id: Option<&str>,
        data: serde_json::Value,
    ) -> RecordBody {
        let mut b = RecordBody::new(ty, t, data);
        if let Some(id) = action_id {
            b = b.with_action(id);
        }
        if !self.state.policy_sha256.is_empty() {
            b = b.with_policy(self.state.policy_sha256.clone());
        }
        b
    }

    // ---- records about Guard itself ----

    pub fn genesis(chain_id: &str, cluster_uid: &str, now: UnixMillis) -> RecordBody {
        RecordBody::new(
            RecordType::Genesis,
            now,
            serde_json::to_value(guard_audit::payload::Genesis {
                chain_id: chain_id.to_string(),
                cluster_uid: cluster_uid.to_string(),
                guard_version: crate::GUARD_VERSION.to_string(),
            })
            .unwrap_or_default(),
        )
    }

    pub fn policy_loaded(
        &self,
        policy: &Policy,
        source: &str,
        mode_floor: crate::reason::Mode,
        now: UnixMillis,
    ) -> RecordBody {
        let sha = crate::policy::policy_sha256(policy);
        let floor = (mode_floor > policy.mode).then(|| mode_floor.as_str().to_string());
        let data = guard_audit::payload::PolicyLoaded {
            policy: serde_json::to_value(policy).unwrap_or_default(),
            sha256: sha.clone(),
            source: source.to_string(),
            mode_floor: floor,
        };
        RecordBody::new(
            RecordType::PolicyLoaded,
            self.t(now),
            serde_json::to_value(data).unwrap_or_default(),
        )
        .with_policy(sha)
    }

    /// Whether an action is a read.
    pub fn is_read(action: &crate::request::ActionSel) -> bool {
        matches!(action, crate::request::ActionSel::Known { name } if ActionName::is_read(*name))
    }
}

/// Split reasons into the closing status they imply: `denied` if any is a deny reason.
fn closes_as(reasons: &[Reason]) -> &'static str {
    if reasons
        .iter()
        .any(|r| r.code.class() == crate::reason::ReasonClass::Denied)
    {
        "denied"
    } else {
        "blocked"
    }
}

fn reason(code: ReasonCode, msg: impl Into<String>) -> Reason {
    Reason::new(code, msg)
}
