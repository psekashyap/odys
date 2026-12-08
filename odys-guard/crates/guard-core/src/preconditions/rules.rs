//! Small shared pieces of the checks: reason builders and what this build supports.
//!
//! Every message here is built from Guard's own facts (policy keys, validated names, numbers read from
//! the cluster), never from text an agent wrote.

use crate::action::{ActionName, TargetKind};
use crate::policy::AllowApprovalDeny;
use crate::reason::{Reason, ReasonCode};
use crate::request::Params;
use crate::snapshot::GitopsOwner;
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

/// Whether this build carries the action at all. The node and database actions are Phase 2 lanes
/// (DESIGN.md section 16.1).
pub(crate) fn action_implemented(action: ActionName) -> bool {
    !matches!(
        action,
        ActionName::Cordon | ActionName::Uncordon | ActionName::TerminateDbConnections
    )
}

/// Whether this build acts on `kind` for a mutating action. StatefulSet and DaemonSet are Phase 2
/// (lane C); reads accept every kind the catalogue lists.
pub(crate) fn kind_implemented(action: ActionName, kind: TargetKind) -> bool {
    if action.is_read() {
        return true;
    }
    matches!(kind, TargetKind::Deployment | TargetKind::Pod)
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
