//! The exact mutation of each action (DESIGN.md section 8) and of each compensation (section 10),
//! built from typed fields and the commit snapshot only.

use super::live::rollback_destination;
use super::rules::{
    action_implemented, kind_implemented, not_implemented_action, not_implemented_kind,
    not_implemented_owner, owner_implemented, params_match, params_mismatch, unknown,
};
use crate::action::ActionName;
use crate::mutation::{FIELD_MANAGER, FLUX_FIELD_MANAGER, Mutation};
use crate::policy::{GitopsTool, Policy};
use crate::reason::{Reason, ReasonCode};
use crate::request::Params;
use crate::snapshot::{
    GitopsOwner, NodeFacts, PodFacts, PodOwner, Snapshot, TargetState, WorkloadFacts,
};
use guard_audit::UnixMillis;
use serde_json::json;

fn missing() -> Reason {
    Reason::new(ReasonCode::TargetNotFound, "the target does not exist")
}

fn wrong_shape() -> Reason {
    unknown(
        "snapshot_mismatch",
        "the snapshot does not describe a target of this action",
    )
}

/// The workload the snapshot describes. `gate` is the policy and action of a new mutation; a
/// compensation passes `None`, since it only undoes a mutation Guard already made.
fn workload<'s>(
    snapshot: &'s Snapshot,
    gate: Option<(&Policy, ActionName)>,
) -> Result<&'s WorkloadFacts, Reason> {
    match &snapshot.target {
        TargetState::Workload(w) => match gate {
            Some((policy, action)) if !kind_implemented(policy, action, w.kind) => {
                Err(not_implemented_kind(action, w.kind))
            }
            _ => Ok(w),
        },
        TargetState::Missing => Err(missing()),
        _ => Err(wrong_shape()),
    }
}

fn node(snapshot: &Snapshot) -> Result<&NodeFacts, Reason> {
    match &snapshot.target {
        TargetState::Node(n) if snapshot.namespace.is_none() => Ok(n),
        TargetState::Missing => Err(missing()),
        _ => Err(wrong_shape()),
    }
}

/// The node patch: `unschedulable`, pinned by the node's UID and the resourceVersion of the commit
/// read; Guard's annotation as read then rides along for the re-check before a retry.
fn set_unschedulable(n: &NodeFacts, unschedulable: bool, action_id: &str) -> Mutation {
    Mutation::SetUnschedulable {
        node: n.name.clone(),
        uid: n.uid.clone(),
        resource_version: n.resource_version.clone(),
        unschedulable,
        action_id: action_id.to_string(),
        cordoned_by: n.cordoned_by_guard.clone(),
    }
}

fn pod(snapshot: &Snapshot) -> Result<&PodFacts, Reason> {
    match &snapshot.target {
        TargetState::Pod(p) => Ok(p),
        TargetState::Missing => Err(missing()),
        _ => Err(wrong_shape()),
    }
}

pub(super) fn plan_mutation(
    policy: &Policy,
    action: ActionName,
    params: &Params,
    snapshot: &Snapshot,
    now: UnixMillis,
    action_id: &str,
) -> Result<Mutation, Reason> {
    if !params_match(action, params) {
        return Err(params_mismatch(action));
    }
    if action.is_read() || !action_implemented(policy, action) {
        return Err(not_implemented_action(action));
    }
    match params {
        Params::Restart => {
            let w = workload(snapshot, Some((policy, action)))?;
            let flux =
                w.gitops == GitopsOwner::Flux && policy.gitops.detect.contains(&GitopsTool::Flux);
            Ok(Mutation::Restart {
                namespace: w.namespace.clone(),
                kind: w.kind,
                name: w.name.clone(),
                uid: w.uid.clone(),
                generation: w.generation,
                restarted_at: now.to_rfc3339_secs(),
                add_annotations_map: !w.template_has_annotations,
                field_manager: if flux {
                    FLUX_FIELD_MANAGER
                } else {
                    FIELD_MANAGER
                }
                .to_string(),
            })
        }
        Params::Scale { replicas } => {
            let w = workload(snapshot, Some((policy, action)))?;
            Ok(Mutation::Scale {
                namespace: w.namespace.clone(),
                kind: w.kind,
                name: w.name.clone(),
                uid: w.uid.clone(),
                from: w.desired,
                to: *replicas,
            })
        }
        Params::Rollback { to_revision } => {
            let w = workload(snapshot, Some((policy, action)))?;
            let (current, dest) = rollback_destination(w, *to_revision)?;
            Ok(Mutation::Rollback {
                namespace: w.namespace.clone(),
                name: w.name.clone(),
                uid: w.uid.clone(),
                generation: w.generation,
                from_revision: current,
                to_revision: dest.revision,
                to_template_hash: dest.template_hash.clone(),
                template: dest.template.clone(),
            })
        }
        Params::DeletePod {
            grace_period_seconds,
        } => {
            let p = pod(snapshot)?;
            if let PodOwner::Workload { kind, .. } = &p.owner
                && !owner_implemented(policy, *kind)
            {
                return Err(not_implemented_owner(*kind));
            }
            Ok(Mutation::EvictPod {
                namespace: p.namespace.clone(),
                name: p.name.clone(),
                uid: p.uid.clone(),
                grace_period_seconds: *grace_period_seconds,
                evict: policy.actions.delete_pod.evict,
            })
        }
        Params::TerminateDbConnections { .. } => {
            super::database::plan(policy, pod(snapshot)?, params)
        }
        Params::Cordon => Ok(set_unschedulable(node(snapshot)?, true, action_id)),
        Params::Uncordon => Ok(set_unschedulable(node(snapshot)?, false, action_id)),
        _ => Err(not_implemented_action(action)),
    }
}

fn changed(message: impl Into<String>) -> Reason {
    Reason::new(ReasonCode::TargetChanged, message)
}

pub(super) fn plan_compensation(
    original: &Mutation,
    snapshot: &Snapshot,
    now: UnixMillis,
    action_id: &str,
) -> Result<Mutation, Reason> {
    let _ = now;
    match original {
        Mutation::Scale {
            namespace,
            kind,
            name,
            uid,
            from,
            to,
        } => {
            let w = workload(snapshot, None)?;
            if w.uid != *uid || w.namespace != *namespace || w.name != *name || w.kind != *kind {
                return Err(changed("the object Guard scaled has been replaced"));
            }
            if w.desired != *to {
                return Err(changed(format!(
                    "the replica count is {}, not the {to} Guard set",
                    w.desired
                ))
                .detail(json!({ "expected": to, "found": w.desired })));
            }
            Ok(Mutation::Scale {
                namespace: namespace.clone(),
                kind: *kind,
                name: name.clone(),
                uid: uid.clone(),
                from: *to,
                to: *from,
            })
        }
        Mutation::Rollback {
            namespace,
            name,
            uid,
            from_revision,
            to_template_hash,
            ..
        } => {
            let w = workload(snapshot, None)?;
            if w.uid != *uid || w.namespace != *namespace || w.name != *name {
                return Err(changed(
                    "the Deployment Guard rolled back has been replaced",
                ));
            }
            if w.current_template_hash.as_deref() != Some(to_template_hash.as_str()) {
                return Err(changed(
                    "the current revision is no longer the one the rollback created",
                ));
            }
            let Some(current) = w.revision else {
                return Err(unknown(
                    "revision_unknown",
                    "the current revision of the Deployment is unknown",
                ));
            };
            let Some(left) = w.history.iter().find(|h| h.revision == *from_revision) else {
                return Err(changed(format!(
                    "revision {from_revision}, which the rollback left, is gone"
                )));
            };
            if left.revision == current || !left.template.is_object() {
                return Err(changed(format!(
                    "revision {from_revision} cannot be rolled forward to"
                )));
            }
            Ok(Mutation::Rollback {
                namespace: namespace.clone(),
                name: name.clone(),
                uid: uid.clone(),
                generation: w.generation,
                from_revision: current,
                to_revision: left.revision,
                to_template_hash: left.template_hash.clone(),
                template: left.template.clone(),
            })
        }
        Mutation::SetUnschedulable {
            node: name,
            uid,
            unschedulable: true,
            action_id: original_id,
            ..
        } => {
            let n = node(snapshot)?;
            if n.uid != *uid || n.name != *name {
                return Err(changed("the node Guard cordoned has been replaced"));
            }
            if !n.unschedulable {
                return Err(changed("the node is no longer cordoned"));
            }
            if n.cordoned_by_guard.as_deref() != Some(original_id.as_str()) {
                return Err(changed(
                    "the node no longer carries the cordon annotation of the action it undoes",
                ));
            }
            Ok(set_unschedulable(n, false, action_id))
        }
        Mutation::Restart { .. }
        | Mutation::EvictPod { .. }
        | Mutation::SetUnschedulable { .. }
        | Mutation::TerminateDb { .. } => Err(Reason::new(
            ReasonCode::ActionNotPermitted,
            "this action has no compensating action",
        )
        .detail(json!({ "reason": "no_compensation" }))),
    }
}
