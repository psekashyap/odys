//! Stage 2 of POLICY.md section 20: what the policy alone decides, before the cluster is read.

use super::Findings;
use super::rules::{
    action_implemented, approval, kind_implemented, not_implemented_action, not_implemented_kind,
    params_match, params_mismatch,
};
use crate::action::{ActionName, SYSTEM_NAMESPACES, TargetKind};
use crate::policy::{Policy, Tier};
use crate::reason::{Reason, ReasonCode};
use crate::request::{ActionSel, EvidenceCheck, Params, TargetSel, ValidatedRequest};
use serde_json::json;

pub(super) fn static_checks(
    policy: &Policy,
    req: &ValidatedRequest,
    guard_namespace: &str,
) -> Findings {
    let mut f = Findings::default();

    let action = match &req.action {
        ActionSel::Known { name } => Some(*name),
        ActionSel::Unknown { .. } => {
            f.deny.push(Reason::new(
                ReasonCode::UnknownAction,
                "not one of the actions Guard performs",
            ));
            None
        }
    };

    if let Some(a) = action {
        action_rules(policy, a, &mut f);
    }
    let namespace = target_rules(policy, action, &req.target, &mut f);
    if let Some(ns) = namespace {
        namespace_rules(policy, ns, guard_namespace, &mut f);
    }
    requester_rules(policy, req, action, namespace, &mut f);
    if let Some(a) = action {
        params_rules(policy, a, &req.params, &mut f);
        if a == ActionName::TerminateDbConnections
            && action_implemented(policy, a)
            && let Ok(params) = &req.params
        {
            super::database::static_rules(policy, &req.target, params, &mut f);
        }
        if a.is_mutating() {
            evidence_rules(policy, &req.evidence, &mut f);
        }
    }
    f
}

/// Tier `deny`, tier `approval`, and the actions this build does not carry.
fn action_rules(policy: &Policy, a: ActionName, f: &mut Findings) {
    let rule = format!("actions.{a}.tier");
    match policy.tier(a) {
        Tier::Deny => f.deny.push(
            Reason::new(
                ReasonCode::ActionNotPermitted,
                format!("the policy sets {a} to tier deny"),
            )
            .rule(rule),
        ),
        Tier::Approval if a.is_mutating() => f.approval.push(approval(
            rule,
            "tier",
            format!("the policy sets {a} to tier approval"),
        )),
        Tier::Approval | Tier::Auto => {}
    }
    if !action_implemented(policy, a) {
        f.deny.push(not_implemented_action(a));
    }
}

/// The target's kind and namespace shape; returns the namespace to judge, if any.
fn target_rules<'r>(
    policy: &Policy,
    action: Option<ActionName>,
    target: &'r TargetSel,
    f: &mut Findings,
) -> Option<&'r str> {
    match target {
        TargetSel::None => {
            if action.is_some_and(|a| a != ActionName::ListPending) {
                f.deny.push(
                    Reason::new(ReasonCode::InvalidParams, "this action needs a target")
                        .detail(json!({ "field": "/target" })),
                );
            }
            None
        }
        TargetSel::UnsupportedKind { namespace, .. } => {
            f.deny.push(Reason::new(
                ReasonCode::KindNotSupported,
                "Guard does not act on this kind",
            ));
            namespace.as_deref()
        }
        TargetSel::Known { target } => {
            if let Some(a) = action {
                kind_rules(policy, a, target.kind, f);
            }
            match (target.kind.is_namespaced(), target.namespace.as_deref()) {
                (true, None) => {
                    f.deny.push(
                        Reason::new(
                            ReasonCode::InvalidParams,
                            format!("a {} target needs a namespace", target.kind),
                        )
                        .detail(json!({ "field": "/target/namespace" })),
                    );
                    None
                }
                (false, Some(_)) => {
                    f.deny.push(
                        Reason::new(
                            ReasonCode::InvalidParams,
                            format!("a {} target has no namespace", target.kind),
                        )
                        .detail(json!({ "field": "/target/namespace" })),
                    );
                    None
                }
                (_, ns) => ns,
            }
        }
    }
}

fn kind_rules(policy: &Policy, a: ActionName, kind: TargetKind, f: &mut Findings) {
    if a == ActionName::ListPending {
        return;
    }
    if !a.supported_kinds().contains(&kind) {
        f.deny.push(Reason::new(
            ReasonCode::KindNotSupported,
            format!("{a} does not apply to a {kind}"),
        ));
        return;
    }
    let narrowed = match a {
        ActionName::Restart => Some(&policy.actions.restart.kinds),
        ActionName::Scale => Some(&policy.actions.scale.kinds),
        ActionName::Rollback => Some(&policy.actions.rollback.kinds),
        _ => None,
    };
    if let Some(kinds) = narrowed
        && !kinds.contains(&kind)
    {
        f.deny.push(
            Reason::new(
                ReasonCode::KindNotSupported,
                format!("the policy does not allow {a} of a {kind}"),
            )
            .rule(format!("actions.{a}.kinds")),
        );
        return;
    }
    if action_implemented(policy, a) && !kind_implemented(policy, a, kind) {
        f.deny.push(not_implemented_kind(a, kind));
    }
}

fn namespace_rules(policy: &Policy, ns: &str, guard_namespace: &str, f: &mut Findings) {
    if SYSTEM_NAMESPACES.contains(&ns) || ns == guard_namespace {
        f.deny.push(Reason::new(
            ReasonCode::NamespaceProtected,
            format!("namespace {ns} is protected"),
        ));
    } else if !policy.namespaces.allow.iter().any(|a| a == ns) {
        f.deny.push(
            Reason::new(
                ReasonCode::NamespaceNotAllowed,
                format!("namespace {ns} is not on the allow-list"),
            )
            .rule("namespaces.allow"),
        );
    }
}

fn requester_rules(
    policy: &Policy,
    req: &ValidatedRequest,
    action: Option<ActionName>,
    namespace: Option<&str>,
    f: &mut Findings,
) {
    let listed = if req.principal.is_requester() {
        policy.requester(&req.principal.to_string())
    } else {
        None
    };
    let Some(r) = listed else {
        f.deny.push(
            Reason::new(
                ReasonCode::RequesterNotPermitted,
                "the requester is not listed in the policy",
            )
            .rule("requesters"),
        );
        return;
    };
    if let Some(a) = action {
        if !r.actions.matches(a.as_str()) {
            f.deny.push(
                Reason::new(
                    ReasonCode::RequesterNotPermitted,
                    format!("the requester may not ask for {a}"),
                )
                .rule("requesters.actions"),
            );
        }
        if r.always_require_approval && a.is_mutating() {
            f.approval.push(approval(
                "requesters.always_require_approval",
                "always_require_approval",
                "every mutating action from this requester needs an approval",
            ));
        }
    }
    if let Some(ns) = namespace
        && !r.namespaces.matches(ns)
    {
        f.deny.push(
            Reason::new(
                ReasonCode::RequesterNotPermitted,
                format!("the requester may not act in namespace {ns}"),
            )
            .rule("requesters.namespaces"),
        );
    }
}

fn params_rules(
    policy: &Policy,
    a: ActionName,
    params: &Result<Params, Vec<crate::request::FieldProblem>>,
    f: &mut Findings,
) {
    let params = match params {
        Ok(p) => p,
        Err(problems) => {
            // The field pointers can hold parameter names the agent chose: only their number here.
            f.deny.push(
                Reason::new(ReasonCode::InvalidParams, "the parameters are not valid")
                    .detail(json!({ "problems": problems.len() })),
            );
            return;
        }
    };
    if !params_match(a, params) {
        f.deny.push(params_mismatch(a));
        return;
    }
    match params {
        Params::Scale { replicas } => scale_bounds(policy, *replicas, f),
        Params::DeletePod {
            grace_period_seconds: Some(g),
        } if *g < 1 => f.deny.push(
            Reason::new(
                ReasonCode::InvalidParams,
                "grace_period_seconds must be at least 1",
            )
            .detail(json!({ "field": "/params/grace_period_seconds" })),
        ),
        Params::Rollback {
            to_revision: Some(r),
        } if *r < 1 => f.deny.push(
            Reason::new(ReasonCode::InvalidParams, "to_revision must be at least 1")
                .detail(json!({ "field": "/params/to_revision" })),
        ),
        _ => {}
    }
}

/// The scale bounds that need no cluster state; the step limits need the current count (stage 4).
fn scale_bounds(policy: &Policy, replicas: i64, f: &mut Findings) {
    let b = &policy.actions.scale.bounds;
    let out = |rule: &str, message: String| {
        Reason::new(ReasonCode::ParamOutOfBounds, message)
            .rule(format!("actions.scale.bounds.{rule}"))
            .detail(json!({ "replicas": replicas }))
    };
    if replicas < 0 {
        f.deny.push(
            Reason::new(ReasonCode::InvalidParams, "replicas must not be negative")
                .detail(json!({ "field": "/params/replicas" })),
        );
    } else if replicas == 0 {
        if !b.allow_zero {
            f.deny.push(out(
                "allow_zero",
                "the policy does not allow scaling to zero".into(),
            ));
        }
    } else if replicas < b.min_replicas {
        f.deny.push(out(
            "min_replicas",
            format!(
                "replicas {replicas} is below the minimum {}",
                b.min_replicas
            ),
        ));
    }
    if replicas > b.max_replicas {
        f.deny.push(out(
            "max_replicas",
            format!(
                "replicas {replicas} is above the maximum {}",
                b.max_replicas
            ),
        ));
    }
}

fn evidence_rules(policy: &Policy, evidence: &EvidenceCheck, f: &mut Findings) {
    match evidence {
        EvidenceCheck::Valid { .. } => {}
        EvidenceCheck::Missing => {
            if policy.evidence.required {
                f.deny.push(
                    Reason::new(
                        ReasonCode::EvidenceMissing,
                        "the policy requires evidence with at least one signal",
                    )
                    .rule("evidence.required"),
                );
            }
        }
        EvidenceCheck::Invalid { problems } => {
            f.deny.push(
                Reason::new(
                    ReasonCode::EvidenceInvalid,
                    "the evidence does not match its schema",
                )
                .detail(json!({ "problems": problems.len() })),
            );
        }
    }
}
