//! Stage 2 (static policy) and stage 4 (live cluster state) of POLICY.md section 20, as pure functions,
//! plus evidence freshness and consistency, the pins an approval binds, and the mutation plan.
//!
//! Stage 3 (STOP, freezes, one open action, cooldowns, budgets) and the windowed blast-radius limits
//! need state the kernel holds, and live in `kernel`.

use crate::action::{ActionName, TargetKey};
use crate::mutation::Mutation;
use crate::policy::Policy;
use crate::reason::Reason;
use crate::request::{Evidence, Params, ValidatedRequest};
use crate::snapshot::Snapshot;
use guard_audit::UnixMillis;
use serde::{Deserialize, Serialize};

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
pub fn static_checks(policy: &Policy, req: &ValidatedRequest, guard_namespace: &str) -> Findings {
    let _ = (policy, req, guard_namespace);
    unimplemented!("lane checks: stage 2")
}

/// Evidence freshness, judged once at submit against `received_at`: `evidence_stale`,
/// `evidence_from_future`.
pub fn evidence_freshness(
    policy: &Policy,
    evidence: &Evidence,
    received_at: UnixMillis,
) -> Vec<Reason> {
    let _ = (policy, evidence, received_at);
    unimplemented!("lane checks: freshness")
}

/// Stage 4 for one known mutating action: namespace and target existence, health, paused, rollout
/// suppression (with `settle`), history, PDBs, HPA, GitOps ownership, scale step and direction,
/// per-action blast radius (`max_pods`), evidence consistency (with `on_contradiction`), node rules,
/// database registration. `at_commit` changes nothing in the rules themselves; it is recorded in
/// messages only.
pub fn live_checks(
    policy: &Policy,
    action: ActionName,
    params: &Params,
    evidence: Option<&Evidence>,
    snapshot: &Snapshot,
    now: UnixMillis,
) -> (Findings, LiveFacts) {
    let _ = (policy, action, params, evidence, snapshot, now);
    unimplemented!("lane checks: stage 4")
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
    let _ = (policy, action, params, snapshot, now, action_id);
    unimplemented!("lane checks: mutation plan")
}

/// The mutation of a compensation: scale back to `from`, roll forward to the revision left, uncordon.
pub fn plan_compensation(
    original: &Mutation,
    snapshot: &Snapshot,
    now: UnixMillis,
    action_id: &str,
) -> Result<Mutation, Reason> {
    let _ = (original, snapshot, now, action_id);
    unimplemented!("lane checks: compensation plan")
}
