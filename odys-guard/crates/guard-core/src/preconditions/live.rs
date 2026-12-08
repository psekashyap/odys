//! Stage 4 of POLICY.md section 20: the live preconditions of DESIGN.md section 9.

use super::evidence::{Observed, consistency};
use super::rules::{
    action_implemented, approval, gitops, kind_implemented, not_implemented_action,
    not_implemented_kind, not_implemented_owner, owner_implemented, params_match, params_mismatch,
    unknown,
};
use super::{Findings, LiveFacts, Pins, ceil_percent};
use crate::action::{ActionName, TargetKey};
use crate::health::{pod_healthy, workload_healthy};
use crate::policy::{BlockOrApproval, DenyOrApproval, Policy};
use crate::reason::{Reason, ReasonCode};
use crate::request::{Evidence, Params};
use crate::snapshot::{
    IntOrPercent, NamespaceState, NodeFacts, OwnerKind, PodFacts, PodOwner, RevisionInfo,
    RolloutState, Snapshot, TargetState, WorkloadFacts,
};
use guard_audit::UnixMillis;
use serde_json::json;

pub(super) fn live_checks(
    policy: &Policy,
    action: ActionName,
    params: &Params,
    evidence: Option<&Evidence>,
    snapshot: &Snapshot,
    now: UnixMillis,
) -> (Findings, LiveFacts) {
    let mut f = Findings::default();
    let mut facts = LiveFacts::default();
    if !params_match(action, params) {
        f.deny.push(params_mismatch(action));
        return (f, facts);
    }
    if action.is_read() {
        f.deny.push(Reason::new(
            ReasonCode::ActionNotPermitted,
            format!("{action} is a read and has no live preconditions"),
        ));
        return (f, facts);
    }
    if !action_implemented(policy, action) {
        f.deny.push(not_implemented_action(action));
        return (f, facts);
    }
    // A Node is cluster-scoped: its snapshot carries no namespace, and no other snapshot describes one.
    let node_action = matches!(action, ActionName::Cordon | ActionName::Uncordon);
    match (node_action, snapshot.namespace, &snapshot.target) {
        (true, None, TargetState::Node(_) | TargetState::Missing) | (false, _, _) => {}
        (true, _, _) => {
            f.block.push(unknown(
                "snapshot_mismatch",
                "the snapshot does not describe a target of this action",
            ));
            return (f, facts);
        }
    }
    match snapshot.namespace {
        None if node_action => {}
        Some(NamespaceState::Active) => {}
        Some(NamespaceState::Missing) => {
            f.block.push(Reason::new(
                ReasonCode::TargetNotFound,
                "the namespace does not exist",
            ));
            return (f, facts);
        }
        Some(NamespaceState::Terminating) => {
            f.block.push(Reason::new(
                ReasonCode::TargetNotFound,
                "the namespace is being deleted",
            ));
            return (f, facts);
        }
        None => {
            f.block.push(unknown(
                "namespace_unread",
                "Guard did not read the target's namespace",
            ));
            return (f, facts);
        }
    }
    match (&snapshot.target, params) {
        (TargetState::Missing, _) => {
            f.block.push(Reason::new(
                ReasonCode::TargetNotFound,
                "the target does not exist",
            ));
        }
        (TargetState::Workload(w), _) if !kind_implemented(policy, action, w.kind) => {
            f.deny.push(not_implemented_kind(action, w.kind));
        }
        (TargetState::Workload(w), _) if !counts_sane(w) => {
            f.block.push(unknown(
                "inconsistent_counts",
                "the target's replica counts cannot be relied on",
            ));
        }
        (TargetState::Workload(w), Params::Restart) => {
            restart(policy, w, evidence, now, &mut f, &mut facts)
        }
        (TargetState::Workload(w), Params::Scale { replicas }) => {
            scale(policy, w, *replicas, evidence, now, &mut f, &mut facts)
        }
        (TargetState::Workload(w), Params::Rollback { to_revision }) => {
            rollback(policy, w, *to_revision, evidence, &mut f, &mut facts)
        }
        (TargetState::Pod(p), Params::DeletePod { .. }) => {
            delete_pod(policy, p, evidence, now, &mut f, &mut facts)
        }
        (
            TargetState::Pod(p),
            Params::TerminateDbConnections {
                max_connections, ..
            },
        ) => super::database::live(policy, p, *max_connections, evidence, &mut f, &mut facts),
        (TargetState::Node(n), Params::Cordon | Params::Uncordon) if !node_counts_sane(n) => {
            f.block.push(unknown(
                "inconsistent_counts",
                "the cluster's node counts cannot be relied on",
            ));
        }
        (TargetState::Node(n), Params::Cordon) => cordon(policy, n, evidence, &mut f, &mut facts),
        (TargetState::Node(n), Params::Uncordon) => {
            uncordon(policy, n, evidence, &mut f, &mut facts)
        }
        _ => f.block.push(unknown(
            "snapshot_mismatch",
            "the snapshot does not describe a target of this action",
        )),
    }
    (f, facts)
}

/// Negative counts or a negative generation mean the reader handed over something Guard cannot use.
fn counts_sane(w: &WorkloadFacts) -> bool {
    [w.desired, w.ready, w.updated, w.available, w.generation]
        .iter()
        .all(|n| *n >= 0)
}

fn workload_key(w: &WorkloadFacts) -> TargetKey {
    TargetKey::of(Some(&w.namespace), w.kind.as_str(), &w.name)
}

/// The pods a restart or a rollback replaces: the largest count the workload reports, less the
/// StatefulSet pods a partition keeps on the old template.
fn current_pods(w: &WorkloadFacts) -> i64 {
    let all = w.desired.max(w.ready).max(w.updated).max(w.available);
    all.saturating_sub(w.partition.max(0)).max(0)
}

fn paused(w: &WorkloadFacts, action: ActionName, f: &mut Findings) {
    if w.paused {
        f.block.push(Reason::new(
            ReasonCode::TargetPaused,
            format!("the Deployment is paused; {action} would not roll out"),
        ));
    }
}

/// A template change the controller would not roll out now (StatefulSet, DaemonSet): `target_paused`
/// with `detail.reason` naming why. The write would succeed and replace no pod.
fn would_not_roll(w: &WorkloadFacts, action: ActionName, f: &mut Findings) {
    let kind = w.kind;
    let (reason, message) = if w.on_delete {
        (
            "on_delete",
            format!("the {kind}'s update strategy is OnDelete; {action} would replace no pod"),
        )
    } else if w.partition > 0 && w.partition >= w.desired {
        (
            "partitioned",
            format!(
                "the {kind}'s partition {} keeps all {} pods on the old template; {action} would \
                 replace no pod",
                w.partition, w.desired
            ),
        )
    } else if w.ordered_ready && (w.ready < w.desired || w.problems.not_ready_pods > 0) {
        (
            "ordered_ready_blocked",
            format!(
                "a pod of the {kind} is not ready, and with podManagementPolicy OrderedReady the \
                 controller rolls nothing out until it is; delete_pod replaces that pod"
            ),
        )
    } else {
        return;
    };
    f.block
        .push(Reason::new(ReasonCode::TargetPaused, message).detail(json!({ "reason": reason })));
}

/// How rollout suppression treats a stalled rollout and the settle time.
#[derive(Clone, Copy)]
enum Suppress {
    /// restart, scale: a rollout progressing normally, and `settle` after one completes. A stalled
    /// rollout is not "in progress" for them (DESIGN.md section 9, POLICY.md section 13): restarting a
    /// crash-looping Deployment whose rollout stalled is the main use of `restart`.
    Unsettled,
    /// delete_pod, on the owner: any rollout not complete (a stalled one included: rollback is the
    /// action for that case), and `settle` after it completes. Not for a pod that is not healthy of a
    /// StatefulSet or DaemonSet: see [`delete_pod_suppression`].
    UnsettledOrStalled,
    /// rollback: only a rollout progressing normally.
    Progressing,
}

/// Rollout suppression (POLICY.md section 13), on the target or, for delete_pod, its owner.
fn suppression(
    policy: &Policy,
    w: &WorkloadFacts,
    mode: Suppress,
    now: UnixMillis,
    f: &mut Findings,
) {
    if !policy.rollout.suppress {
        return;
    }
    let lagging = w.observed_generation != Some(w.generation);
    let in_progress = lagging
        || match (w.rollout, mode) {
            (RolloutState::Progressing, _) => true,
            (RolloutState::Stalled, Suppress::UnsettledOrStalled) => true,
            (RolloutState::Stalled, Suppress::Unsettled | Suppress::Progressing)
            | (RolloutState::Complete, _) => false,
        };
    let state = if lagging {
        "not_observed"
    } else {
        rollout_name(w.rollout)
    };
    if in_progress {
        f.block.push(
            Reason::new(
                ReasonCode::RolloutInProgress,
                format!("a rollout of {} is in progress", w.name),
            )
            .rule("rollout.suppress")
            .detail(json!({ "rollout": state })),
        );
        return;
    }
    // `settle` runs from the completion of a rollout; a stalled one never completed.
    if matches!(mode, Suppress::Progressing)
        || w.rollout != RolloutState::Complete
        || policy.rollout.settle.0 <= 0
    {
        return;
    }
    match w.rollout_completed_at {
        None => f.block.push(unknown(
            "rollout_completion_unknown",
            format!(
                "Guard does not know when the last rollout of {} completed",
                w.name
            ),
        )),
        Some(done) => {
            let until = done.saturating_add(policy.rollout.settle);
            if now < until {
                f.block.push(
                    Reason::new(
                        ReasonCode::RolloutInProgress,
                        format!(
                            "a rollout of {} completed less than {} ago",
                            w.name,
                            policy.rollout.settle.to_human()
                        ),
                    )
                    .rule("rollout.settle")
                    .detail(json!({ "rollout": "settling", "until": until })),
                );
            }
        }
    }
}

fn rollout_name(r: RolloutState) -> &'static str {
    match r {
        RolloutState::Complete => "complete",
        RolloutState::Progressing => "progressing",
        RolloutState::Stalled => "stalled",
    }
}

fn when_healthy(setting: BlockOrApproval, action: ActionName, f: &mut Findings) {
    let rule = format!("actions.{action}.when_healthy");
    match setting {
        BlockOrApproval::Block => f.block.push(
            Reason::new(
                ReasonCode::TargetHealthy,
                format!("the target is healthy now; {action} would disrupt a working workload"),
            )
            .rule(rule),
        ),
        BlockOrApproval::RequireApproval => f.approval.push(approval(
            rule,
            "when_healthy",
            format!("the target is healthy now; {action} needs an approval"),
        )),
    }
}

/// The per-action `max_pods` limit against the workload's current size.
fn max_pods(action: ActionName, pods: i64, limit: i64, f: &mut Findings) {
    if pods > limit {
        f.block.push(
            Reason::new(
                ReasonCode::BlastRadiusExceeded,
                format!("{action} would replace {pods} pods; the policy allows {limit}"),
            )
            .rule(format!("actions.{action}.max_pods"))
            .detail(json!({ "pods": pods, "limit": limit })),
        );
    }
}

fn restart(
    policy: &Policy,
    w: &WorkloadFacts,
    evidence: Option<&Evidence>,
    now: UnixMillis,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    let a = ActionName::Restart;
    let cfg = &policy.actions.restart;
    paused(w, a, f);
    would_not_roll(w, a, f);
    suppression(policy, w, Suppress::Unsettled, now, f);
    if workload_healthy(w) {
        when_healthy(cfg.when_healthy, a, f);
    }
    gitops(cfg.gitops_owned, w.gitops, a, f);
    let pods = current_pods(w);
    max_pods(a, pods, cfg.max_pods, f);
    consistency(policy, evidence, &Observed::of_workload(w), f);
    *facts = LiveFacts {
        target_key: Some(workload_key(w)),
        pods_affected: pods,
        owner_replicas: None,
        pins: Pins {
            uid: Some(w.uid.clone()),
            generation: Some(w.generation),
            ..Pins::default()
        },
    };
}

fn scale(
    policy: &Policy,
    w: &WorkloadFacts,
    to: i64,
    evidence: Option<&Evidence>,
    now: UnixMillis,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    let a = ActionName::Scale;
    let cfg = &policy.actions.scale;
    let current = w.desired;
    let step = to.saturating_sub(current).saturating_abs();
    if to == current {
        f.block.push(Reason::new(
            ReasonCode::AlreadyInDesiredState,
            format!("the target already has {current} replicas"),
        ));
    }
    let out = |rule: &str, limit: i64| {
        Reason::new(
            ReasonCode::ParamOutOfBounds,
            format!("a change of {step} replicas is above the step limit of {limit}"),
        )
        .rule(format!("actions.scale.bounds.{rule}"))
        .detail(json!({ "from": current, "to": to, "limit": limit }))
    };
    // The smaller of the two step limits decides, and the reason names its key.
    let pct_limit = ceil_percent(current, cfg.bounds.max_step_percent);
    let (rule, limit) = if pct_limit < cfg.bounds.max_step {
        ("max_step_percent", pct_limit)
    } else {
        ("max_step", cfg.bounds.max_step)
    };
    if step > limit {
        f.deny.push(out(rule, limit));
    }
    suppression(policy, w, Suppress::Unsettled, now, f);
    if w.hpa {
        match cfg.when_hpa {
            BlockOrApproval::Block => f.block.push(
                Reason::new(
                    ReasonCode::HpaManaged,
                    "an autoscaler owns the replica count of the target",
                )
                .rule("actions.scale.when_hpa"),
            ),
            BlockOrApproval::RequireApproval => f.approval.push(approval(
                "actions.scale.when_hpa",
                "when_hpa",
                "an autoscaler owns the replica count; the scale needs an approval",
            )),
        }
    }
    if to < current {
        decrease(policy, w, to, f);
    }
    gitops(cfg.gitops_owned, w.gitops, a, f);
    consistency(policy, evidence, &Observed::of_workload(w), f);
    *facts = LiveFacts {
        target_key: Some(workload_key(w)),
        pods_affected: step,
        owner_replicas: None,
        pins: Pins {
            uid: Some(w.uid.clone()),
            replicas: Some(current),
            ..Pins::default()
        },
    };
}

/// A scale down: `actions.scale.decrease`, and Guard's own PodDisruptionBudget check against every
/// matching budget with an absolute `minAvailable`.
fn decrease(policy: &Policy, w: &WorkloadFacts, to: i64, f: &mut Findings) {
    match policy.actions.scale.decrease {
        crate::policy::AllowApprovalDeny::Allow => {}
        crate::policy::AllowApprovalDeny::RequireApproval => f.approval.push(approval(
            "actions.scale.decrease",
            "decrease",
            format!(
                "a scale from {} down to {to} replicas needs an approval",
                w.desired
            ),
        )),
        crate::policy::AllowApprovalDeny::Deny => f.deny.push(
            Reason::new(
                ReasonCode::ActionNotPermitted,
                "the policy refuses a scale that lowers the replica count",
            )
            .rule("actions.scale.decrease"),
        ),
    }
    for b in &w.pdbs {
        let Some(IntOrPercent::Int(min)) = b.min_available else {
            continue;
        };
        if !b.reliable() {
            f.block.push(unknown(
                "pdb_status_unreliable",
                format!(
                    "the status of PodDisruptionBudget {} cannot be relied on",
                    b.name
                ),
            ));
        } else if to < min {
            f.block.push(
                Reason::new(
                    ReasonCode::PdbNoHeadroom,
                    format!(
                        "{to} replicas is below the minAvailable {min} of PodDisruptionBudget {}",
                        b.name
                    ),
                )
                .detail(json!({ "pdb": b.name, "min_available": min, "to": to })),
            );
        }
    }
}

fn rollback(
    policy: &Policy,
    w: &WorkloadFacts,
    to_revision: Option<i64>,
    evidence: Option<&Evidence>,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    let a = ActionName::Rollback;
    let cfg = &policy.actions.rollback;
    paused(w, a, f);
    suppression(policy, w, Suppress::Progressing, UnixMillis(0), f);
    let dest = match rollback_destination(w, to_revision) {
        Ok(d) => Some(d),
        Err(r) => {
            f.block.push(r);
            None
        }
    };
    gitops(cfg.gitops_owned, w.gitops, a, f);
    let pods = current_pods(w);
    max_pods(a, pods, cfg.max_pods, f);
    consistency(policy, evidence, &Observed::of_workload(w), f);
    *facts = LiveFacts {
        target_key: Some(workload_key(w)),
        pods_affected: pods,
        owner_replicas: None,
        pins: Pins {
            uid: Some(w.uid.clone()),
            from_revision: w.revision,
            to_revision: dest.map(|(_, d)| d.revision),
            to_template_hash: dest.map(|(_, d)| d.template_hash.clone()),
            ..Pins::default()
        },
    };
}

/// The current revision and the destination ReplicaSet of a rollback: `to_revision`, or the highest
/// revision below the current one. `no_previous_revision` when there is none;
/// `precondition_unknown` when the history Guard holds cannot be relied on.
pub(super) fn rollback_destination(
    w: &WorkloadFacts,
    to_revision: Option<i64>,
) -> Result<(i64, &RevisionInfo), Reason> {
    let Some(current) = w.revision else {
        return Err(unknown(
            "revision_unknown",
            "the current revision of the Deployment is unknown",
        ));
    };
    let Some(current_entry) = w.history.iter().find(|h| h.revision == current) else {
        return Err(unknown(
            "history_unread",
            "the ReplicaSet history does not hold the current revision",
        ));
    };
    if let Some(hash) = &w.current_template_hash
        && *hash != current_entry.template_hash
    {
        return Err(unknown(
            "history_inconsistent",
            "the ReplicaSet history does not match the current template",
        ));
    }
    let mut seen: Vec<i64> = w.history.iter().map(|h| h.revision).collect();
    seen.sort_unstable();
    if seen.windows(2).any(|p| p[0] == p[1]) {
        return Err(unknown(
            "history_inconsistent",
            "two ReplicaSets carry the same revision",
        ));
    }
    let none = |message: String| {
        Reason::new(ReasonCode::NoPreviousRevision, message)
            .detail(json!({ "current": current, "requested": to_revision }))
    };
    if w.revision_history_limit == Some(0) {
        return Err(none(
            "the Deployment keeps no older ReplicaSet (revisionHistoryLimit is 0)".into(),
        ));
    }
    let dest = match to_revision {
        Some(r) if r == current => return Err(none(format!("revision {r} is the current one"))),
        Some(r) => w
            .history
            .iter()
            .find(|h| h.revision == r && r < current)
            .ok_or_else(|| {
                none(format!(
                    "revision {r} is not an earlier revision of the Deployment"
                ))
            })?,
        None => w
            .history
            .iter()
            .filter(|h| h.revision < current)
            .max_by_key(|h| h.revision)
            .ok_or_else(|| none("the Deployment has no earlier revision".into()))?,
    };
    if !dest.template.is_object() || dest.template_hash.is_empty() {
        return Err(unknown(
            "history_inconsistent",
            "the destination ReplicaSet's template is not usable",
        ));
    }
    Ok((current, dest))
}

fn owner_kind_name(k: OwnerKind) -> &'static str {
    match k {
        OwnerKind::Deployment => "Deployment",
        OwnerKind::StatefulSet => "StatefulSet",
        OwnerKind::DaemonSet => "DaemonSet",
        OwnerKind::ReplicaSet => "ReplicaSet",
    }
}

/// Rollout suppression for delete_pod on the pod's owner. A StatefulSet or DaemonSet update stalls on
/// a pod that is not healthy and waits for it without limit, and these kinds have no rollback in Guard:
/// replacing that pod is the remedy (with OrderedReady, after the template was fixed, the only one).
/// So a stalled owner does not hold the delete of a pod that is not healthy; a healthy pod of a stalled
/// owner, and every pod of a Deployment or ReplicaSet, stay held.
fn delete_pod_suppression(owner: OwnerKind, p: &PodFacts) -> Suppress {
    match owner {
        OwnerKind::StatefulSet | OwnerKind::DaemonSet if !pod_healthy(p) => Suppress::Unsettled,
        _ => Suppress::UnsettledOrStalled,
    }
}

fn delete_pod(
    policy: &Policy,
    p: &PodFacts,
    evidence: Option<&Evidence>,
    now: UnixMillis,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    let a = ActionName::DeletePod;
    let cfg = &policy.actions.delete_pod;
    let (target_key, owner_replicas) = match &p.owner {
        PodOwner::Unmanaged => {
            match cfg.unmanaged_pods {
                DenyOrApproval::Deny => f.deny.push(
                    Reason::new(
                        ReasonCode::UnmanagedPod,
                        "no Deployment, StatefulSet, DaemonSet or ReplicaSet owns the pod",
                    )
                    .rule("actions.delete_pod.unmanaged_pods"),
                ),
                DenyOrApproval::RequireApproval => f.approval.push(approval(
                    "actions.delete_pod.unmanaged_pods",
                    "unmanaged_pods",
                    "the pod has no owning workload; its deletion needs an approval",
                )),
            }
            (TargetKey::of(Some(&p.namespace), "Pod", &p.name), None)
        }
        PodOwner::Workload { kind, name, uid } => {
            if !owner_implemented(policy, *kind) {
                f.deny.push(not_implemented_owner(*kind));
            }
            let key = TargetKey::of(Some(&p.namespace), owner_kind_name(*kind), name);
            match p.owner_facts.as_deref() {
                Some(o) if o.uid == *uid && o.name == *name && o.namespace == p.namespace => {
                    if counts_sane(o) {
                        suppression(policy, o, delete_pod_suppression(*kind, p), now, f);
                    } else {
                        f.block.push(unknown(
                            "inconsistent_counts",
                            "the owning workload's replica counts cannot be relied on",
                        ));
                    }
                    (key, Some(o.desired))
                }
                Some(_) => {
                    f.block.push(unknown(
                        "owner_mismatch",
                        "the owner Guard read is not the pod's owner",
                    ));
                    (key, None)
                }
                None => {
                    f.block.push(unknown(
                        "owner_unread",
                        "Guard did not read the workload that owns the pod",
                    ));
                    (key, None)
                }
            }
        }
    };
    if pod_healthy(p) {
        when_healthy(cfg.when_healthy, a, f);
    }
    match p.pdbs.as_slice() {
        [] => {}
        [b] if !b.reliable() => f.block.push(unknown(
            "pdb_status_unreliable",
            format!(
                "the status of PodDisruptionBudget {} cannot be relied on",
                b.name
            ),
        )),
        [b] if b.disruptions_allowed <= 0 => f.block.push(
            Reason::new(
                ReasonCode::PdbNoHeadroom,
                format!("PodDisruptionBudget {} allows no disruption now", b.name),
            )
            .detail(json!({ "pdb": b.name, "disruptions_allowed": b.disruptions_allowed })),
        ),
        [_] => {}
        [_, _, ..] => f.block.push(unknown(
            "multiple_pdbs",
            "more than one PodDisruptionBudget matches the pod",
        )),
    }
    consistency(policy, evidence, &Observed::of_pod(p), f);
    *facts = LiveFacts {
        target_key: Some(target_key),
        pods_affected: 1,
        owner_replicas,
        pins: Pins {
            uid: Some(p.uid.clone()),
            ..Pins::default()
        },
    };
}

fn node_counts_sane(n: &NodeFacts) -> bool {
    [
        n.cordoned_nodes,
        n.schedulable_workers,
        n.guard_cordoned_nodes,
    ]
    .iter()
    .all(|c| *c >= 0)
}

fn node_facts(n: &NodeFacts) -> LiveFacts {
    LiveFacts {
        target_key: Some(TargetKey::of(None, "Node", &n.name)),
        pods_affected: 0,
        owner_replicas: None,
        pins: Pins {
            uid: Some(n.uid.clone()),
            unschedulable: Some(n.unschedulable),
            ..Pins::default()
        },
    }
}

/// Whether the node counts among the schedulable workers: not a control-plane node, ready, not
/// cordoned, no `NoSchedule` or `NoExecute` taint.
fn counted_schedulable(n: &NodeFacts) -> bool {
    !n.control_plane && n.ready && !n.unschedulable && !n.tainted
}

/// cordon (DESIGN.md section 9): not already cordoned, not a control-plane node unless the policy
/// allows it, and inside the node blast radius (at most `nodes.max_cordoned` nodes cordoned by Guard,
/// at least `nodes.min_schedulable` schedulable workers left).
fn cordon(
    policy: &Policy,
    n: &NodeFacts,
    evidence: Option<&Evidence>,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    let nodes = &policy.nodes;
    if n.unschedulable {
        f.block.push(Reason::new(
            ReasonCode::AlreadyInDesiredState,
            format!("node {} is already cordoned", n.name),
        ));
    }
    if n.control_plane && !nodes.allow_control_plane {
        f.deny.push(
            Reason::new(
                ReasonCode::ControlPlaneNode,
                format!("node {} is a control-plane node", n.name),
            )
            .rule("nodes.allow_control_plane"),
        );
    }
    if !n.unschedulable && n.guard_cordoned_nodes.saturating_add(1) > nodes.max_cordoned {
        f.block.push(
            Reason::new(
                ReasonCode::BlastRadiusExceeded,
                format!(
                    "{} nodes are cordoned by Guard; the policy allows {}",
                    n.guard_cordoned_nodes, nodes.max_cordoned
                ),
            )
            .rule("nodes.max_cordoned")
            .detail(json!({ "cordoned": n.guard_cordoned_nodes, "limit": nodes.max_cordoned })),
        );
    }
    let left = n
        .schedulable_workers
        .saturating_sub(i64::from(counted_schedulable(n)));
    if !n.unschedulable && left < nodes.min_schedulable {
        f.block.push(
            Reason::new(
                ReasonCode::BlastRadiusExceeded,
                format!(
                    "the cordon would leave {left} schedulable worker nodes; the policy needs {}",
                    nodes.min_schedulable
                ),
            )
            .rule("nodes.min_schedulable")
            .detail(json!({ "left": left, "limit": nodes.min_schedulable })),
        );
    }
    consistency(policy, evidence, &Observed::of_node(n), f);
    *facts = node_facts(n);
}

/// uncordon: not already schedulable; a node Guard did not cordon needs an approval while
/// `actions.uncordon.only_guard_cordoned` is on. Bounded, not health-gated.
fn uncordon(
    policy: &Policy,
    n: &NodeFacts,
    evidence: Option<&Evidence>,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    if !n.unschedulable {
        f.block.push(Reason::new(
            ReasonCode::AlreadyInDesiredState,
            format!("node {} is not cordoned", n.name),
        ));
    } else if n.cordoned_by_guard.is_none() && policy.actions.uncordon.only_guard_cordoned {
        f.approval.push(approval(
            "actions.uncordon.only_guard_cordoned",
            "only_guard_cordoned",
            format!(
                "node {} was not cordoned by Guard; its uncordon needs an approval",
                n.name
            ),
        ));
    }
    consistency(policy, evidence, &Observed::of_node(n), f);
    *facts = node_facts(n);
}
