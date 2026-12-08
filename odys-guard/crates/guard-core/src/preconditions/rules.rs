//! Small shared pieces of the checks: reason builders and what this build supports.
//!
//! Every message here is built from Guard's own facts (policy keys, validated names, numbers read from
//! the cluster), never from text an agent wrote.

use crate::action::{ActionName, TargetKind};
use crate::policy::{AllowApprovalDeny, Policy};
use crate::reason::{Reason, ReasonCode};
use crate::request::Params;
use crate::snapshot::{GitopsOwner, OwnerKind};
use serde_json::json;

/// An `approval_required` reason: `rule` is the policy key, `why` its name in POLICY.md section 6.
pub(super) fn approval(rule: impl Into<String>, why: &str, message: impl Into<String>) -> Reason {
    Reason::new(ReasonCode::ApprovalRequired, message)
        .rule(rule)
        .detail(json!({ "why": why }))
}

/// `precondition_unknown` with `detail.reason`.
pub(super) fn unknown(reason: &str, message: impl Into<String>) -> Reason {
    Reason::new(ReasonCode::PreconditionUnknown, message).detail(json!({ "reason": reason }))
}

/// Whether this build acts on `action` under this policy: cordon, uncordon and
/// terminate_db_connections are Phase 2 (lane D) and need their `experimental` switch.
pub(crate) fn action_implemented(policy: &Policy, action: ActionName) -> bool {
    let x = &policy.experimental;
    match action {
        ActionName::Cordon | ActionName::Uncordon => x.cordon,
        ActionName::TerminateDbConnections => x.terminate_db_connections,
        _ => true,
    }
}

/// Whether this build acts on `kind` for a mutating action under this policy. StatefulSet and
/// DaemonSet are Phase 2 (lane C) and need `experimental.statefulset_daemonset`; reads accept every
/// kind the catalogue lists.
pub(crate) fn kind_implemented(policy: &Policy, action: ActionName, kind: TargetKind) -> bool {
    if action.is_read() {
        return true;
    }
    match kind {
        // Nodes are only cordoned and uncordoned, which `action_implemented` gates.
        TargetKind::Deployment | TargetKind::Pod | TargetKind::Node => true,
        TargetKind::StatefulSet | TargetKind::DaemonSet => {
            policy.experimental.statefulset_daemonset
        }
    }
}

/// Whether this build acts on a pod owned by a workload of this kind (`delete_pod`): pods of
/// StatefulSets and DaemonSets need the same switch as the workloads themselves.
pub(crate) fn owner_implemented(policy: &Policy, kind: OwnerKind) -> bool {
    match kind {
        OwnerKind::Deployment | OwnerKind::ReplicaSet => true,
        OwnerKind::StatefulSet | OwnerKind::DaemonSet => policy.experimental.statefulset_daemonset,
    }
}

pub(super) fn not_implemented_owner(kind: OwnerKind) -> Reason {
    let kind = match kind {
        OwnerKind::Deployment => "Deployment",
        OwnerKind::StatefulSet => "StatefulSet",
        OwnerKind::DaemonSet => "DaemonSet",
        OwnerKind::ReplicaSet => "ReplicaSet",
    };
    Reason::new(
        ReasonCode::KindNotSupported,
        format!("delete_pod of a pod owned by a {kind} is not available in this build of Guard"),
    )
    .detail(json!({ "reason": "not_implemented" }))
}

pub(super) fn not_implemented_action(action: ActionName) -> Reason {
    Reason::new(
        ReasonCode::ActionNotPermitted,
        format!("{action} is not available in this build of Guard"),
    )
    .detail(json!({ "reason": "not_implemented" }))
}

pub(super) fn not_implemented_kind(action: ActionName, kind: TargetKind) -> Reason {
    Reason::new(
        ReasonCode::KindNotSupported,
        format!("{action} of a {kind} is not available in this build of Guard"),
    )
    .detail(json!({ "reason": "not_implemented" }))
}

/// Whether typed params belong to `action`.
pub(super) fn params_match(action: ActionName, params: &Params) -> bool {
    matches!(
        (action, params),
        (ActionName::Restart, Params::Restart)
            | (ActionName::Scale, Params::Scale { .. })
            | (ActionName::Rollback, Params::Rollback { .. })
            | (ActionName::DeletePod, Params::DeletePod { .. })
            | (ActionName::Cordon, Params::Cordon)
            | (ActionName::Uncordon, Params::Uncordon)
            | (
                ActionName::TerminateDbConnections,
                Params::TerminateDbConnections { .. }
            )
            | (ActionName::Status, Params::Status)
            | (ActionName::ListPending, Params::ListPending)
    )
}

pub(super) fn params_mismatch(action: ActionName) -> Reason {
    Reason::new(
        ReasonCode::InvalidParams,
        format!("the parameters are not those of {action}"),
    )
}

/// `actions.<name>.gitops_owned` applied to the owner Guard detected.
pub(super) fn gitops(
    setting: AllowApprovalDeny,
    owner: GitopsOwner,
    action: ActionName,
    f: &mut super::Findings,
) {
    if owner == GitopsOwner::None {
        return;
    }
    let rule = format!("actions.{action}.gitops_owned");
    let tool = crate::health::gitops_name(owner);
    match setting {
        AllowApprovalDeny::Allow => {}
        AllowApprovalDeny::RequireApproval => f.approval.push(approval(
            rule,
            "gitops_owned",
            format!("the target is GitOps-owned ({tool}); {action} needs an approval"),
        )),
        AllowApprovalDeny::Deny => f.deny.push(
            Reason::new(
                ReasonCode::GitopsOwned,
                format!("the target is GitOps-owned ({tool}); the policy refuses {action} on it"),
            )
            .rule(rule)
            .detail(json!({ "owner": tool })),
        ),
    }
}
