//! Stage 2 (static policy) and stage 4 (live cluster state) of POLICY.md section 20, as pure functions,
//! plus evidence freshness and consistency, the pins an approval binds, and the mutation plan.
//!
//! Stage 3 (STOP, freezes, one open action, cooldowns, budgets) and the windowed blast-radius limits
//! need state the kernel holds, and live in `kernel`.

mod database;
mod evidence;
mod live;
mod plan;
mod rules;
mod stage2;

use crate::action::{ActionName, Target, TargetKey, TargetKind};
use crate::mutation::Mutation;
use crate::policy::Policy;
use crate::reason::{Reason, ReasonCode};
use crate::request::{Evidence, Params, ValidatedRequest};
use crate::snapshot::{Snapshot, SnapshotResult, TargetState};
use guard_audit::UnixMillis;
use serde::{Deserialize, Serialize};
use serde_json::json;

pub use database::saturation_threshold;

/// What one stage found. `deny` reasons make the status `denied`, `block` reasons `blocked`; when a stage
/// finds both the status is `denied` (POLICY.md section 20). `approval` holds the `approval_required`
/// reasons of every rule that raised the tier (each with `rule` and `detail.why`).
#[derive(Clone, Debug, PartialEq, Default, Serialize, Deserialize)]
pub struct Findings {
    pub deny: Vec<Reason>,
    pub block: Vec<Reason>,
    pub approval: Vec<Reason>,
}

impl Findings {
    pub fn is_clear(&self) -> bool {
        self.deny.is_empty() && self.block.is_empty()
    }
    pub fn merge(&mut self, other: Findings) {
        self.deny.extend(other.deny);
        self.block.extend(other.block);
        self.approval.extend(other.approval);
    }
}

/// Facts the live stage derives for the kernel.
#[derive(Clone, Debug, PartialEq, Default, Serialize, Deserialize)]
pub struct LiveFacts {
    /// The budget / cooldown / busy key; for `delete_pod` the owning workload (or the pod when unmanaged).
    pub target_key: Option<TargetKey>,
    /// Pods affected, for the per-namespace blast radius: current replicas for restart and rollback, the
    /// absolute change for scale, one for delete_pod.
    pub pods_affected: i64,
    /// For delete_pod: the owner's replica count, for `max_percent_of_owner`.
    pub owner_replicas: Option<i64>,
    pub pins: Pins,
}

/// What an approval binds besides the action hash, compared at commit (`target_changed` otherwise).
#[derive(Clone, Debug, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Pins {
    pub uid: Option<String>,
    /// Restart: the workload's generation, so an approval does not carry over to a spec the
    /// approver never saw.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub generation: Option<i64>,
    /// Scale: the current replica count.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub replicas: Option<i64>,
    /// Rollback: the current revision, the destination revision and its template hash.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub from_revision: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub to_revision: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub to_template_hash: Option<String>,
    /// Cordon / uncordon: the node's schedulable state.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unschedulable: Option<bool>,
}

/// Stage 2: known action, tier `deny`, kind, namespace (allow-list, protected), requester scope, params
/// and the bounds that need no cluster state, evidence presence and schema. All refusals are `denied`.
/// Raises to approval: `always_require_approval`, tier `approval`.
///
/// Every stage-2 reason is reported, not only the first. Nothing here reads free text: `reason`,
/// `labels`, `decision_ref` and the evidence's contents other than its classification are never looked at.
pub fn static_checks(policy: &Policy, req: &ValidatedRequest, guard_namespace: &str) -> Findings {
    stage2::static_checks(policy, req, guard_namespace)
}

/// Evidence freshness, judged once at submit against `received_at`: `evidence_stale`,
/// `evidence_from_future`. At most one reason of each code; `detail.fields` lists the timestamps that
/// failed by their JSON Pointer.
pub fn evidence_freshness(
    policy: &Policy,
    evidence: &Evidence,
    received_at: UnixMillis,
) -> Vec<Reason> {
    evidence::freshness(policy, evidence, received_at)
}

/// Stage 4 for one known mutating action: namespace and target existence, health, paused, rollout
/// suppression (with `settle`), history, PDBs, HPA, GitOps ownership, scale step and direction,
/// per-action blast radius (`max_pods`), evidence consistency (with `on_contradiction`), node rules,
/// database registration. `at_commit` changes nothing in the rules themselves; it is recorded in
/// messages only.
///
/// Anything Guard cannot read or rely on is `precondition_unknown`. The node and database actions and
/// the StatefulSet and DaemonSet kinds (and pods they own) are refused here while their `experimental`
/// switch is off (POLICY.md section 21). The windowed limits (`max_percent_of_owner`, the per-namespace blast
/// radius) are the kernel's; [`owner_disruption_limit`] is the arithmetic it shares with this stage.
pub fn live_checks(
    policy: &Policy,
    action: ActionName,
    params: &Params,
    evidence: Option<&Evidence>,
    snapshot: &Snapshot,
    now: UnixMillis,
) -> (Findings, LiveFacts) {
    live::live_checks(policy, action, params, evidence, snapshot, now)
}

/// [`live_checks`] over what the reader returned for `target`: an incomplete snapshot, or one that
/// describes another object than `target`, is `precondition_unknown` and nothing else is judged.
pub fn live_checks_result(
    policy: &Policy,
    target: &Target,
    action: ActionName,
    params: &Params,
    evidence: Option<&Evidence>,
    snapshot: &SnapshotResult,
    now: UnixMillis,
) -> (Findings, LiveFacts) {
    match snapshot {
        SnapshotResult::Incomplete { .. } => {
            let mut f = Findings::default();
            f.block.push(
                Reason::new(
                    ReasonCode::PreconditionUnknown,
                    "Guard could not read the live state it needs",
                )
                .detail(json!({ "reason": "snapshot_incomplete" })),
            );
            (f, LiveFacts::default())
        }
        SnapshotResult::Complete { snapshot } if !describes(snapshot, target) => {
            let mut f = Findings::default();
            f.block.push(
                Reason::new(
                    ReasonCode::PreconditionUnknown,
                    "the snapshot does not describe the requested target",
                )
                .detail(json!({ "reason": "snapshot_mismatch" })),
            );
            (f, LiveFacts::default())
        }
        SnapshotResult::Complete { snapshot } => {
            live_checks(policy, action, params, evidence, snapshot, now)
        }
    }
}

/// Whether a snapshot is about `target` (a missing target is about anything: it refuses anyway).
fn describes(snapshot: &Snapshot, target: &Target) -> bool {
    let ns = target.namespace.as_deref();
    match &snapshot.target {
        TargetState::Missing => true,
        TargetState::Workload(w) => {
            w.kind == target.kind && Some(w.namespace.as_str()) == ns && w.name == target.name
        }
        TargetState::Pod(p) => {
            target.kind == TargetKind::Pod
                && Some(p.namespace.as_str()) == ns
                && p.name == target.name
        }
        TargetState::Node(n) => {
            target.kind == TargetKind::Node && ns.is_none() && n.name == target.name
        }
    }
}

/// The most pods of one workload `max_percent_of_owner` lets Guard disrupt inside the window: the
/// share of the owner's replicas, rounded up (POLICY.md section 3).
pub fn owner_disruption_limit(owner_replicas: i64, percent: i64) -> i64 {
    ceil_percent(owner_replicas, percent)
}

/// `ceil(n * percent / 100)` without overflow; zero for negative inputs.
pub(crate) fn ceil_percent(n: i64, percent: i64) -> i64 {
    let n = i128::from(n.max(0));
    let p = i128::from(percent.max(0));
    i64::try_from((n * p + 99) / 100).unwrap_or(i64::MAX)
}

/// Compare the pins recorded at approval with the ones read at commit.
pub fn pins_match(approved: &Pins, now: &Pins) -> bool {
    approved == now
}

/// Build the exact mutation from the commit snapshot. `restarted_at` is `now` in RFC 3339 (seconds);
/// `flux_owned` selects the Flux field manager for a restart.
pub fn plan_mutation(
    policy: &Policy,
    action: ActionName,
    params: &Params,
    snapshot: &Snapshot,
    now: UnixMillis,
    action_id: &str,
) -> Result<Mutation, Reason> {
    plan::plan_mutation(policy, action, params, snapshot, now, action_id)
}

/// The mutation of a compensation: scale back to `from`, roll forward to the revision left, uncordon.
///
/// Checks the pins on what Guard left behind (`target_changed` otherwise). A mutation with no
/// compensation (restart, eviction, uncordon, database) is refused; see [`has_compensation`].
pub fn plan_compensation(
    original: &Mutation,
    snapshot: &Snapshot,
    now: UnixMillis,
    action_id: &str,
) -> Result<Mutation, Reason> {
    plan::plan_compensation(original, snapshot, now, action_id)
}

/// Whether DESIGN.md section 10 defines a compensation for this mutation: scale, rollback and cordon.
pub fn has_compensation(m: &Mutation) -> bool {
    matches!(
        m,
        Mutation::Scale { .. }
            | Mutation::Rollback { .. }
            | Mutation::SetUnschedulable {
                unschedulable: true,
                ..
            }
    )
}
