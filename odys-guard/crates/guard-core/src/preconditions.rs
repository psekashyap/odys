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
    // TEMP stand-in (kernel lane): the subset the kernel tests exercise.
    use crate::action::SYSTEM_NAMESPACES;
    use crate::policy::Tier;
    use crate::reason::ReasonCode as C;
    use crate::request::{ActionSel, EvidenceCheck, TargetSel};
    let mut f = Findings::default();
    let name = match &req.action {
        ActionSel::Unknown { .. } => {
            f.deny.push(Reason::new(C::UnknownAction, "unknown action"));
            return f;
        }
        ActionSel::Known { name } => *name,
    };
    if policy.tier(name) == Tier::Deny {
        f.deny.push(
            Reason::new(C::ActionNotPermitted, "tier deny").rule(format!("actions.{name}.tier")),
        );
    }
    let mut ns = None;
    match &req.target {
        TargetSel::UnsupportedKind { .. } => {
            f.deny
                .push(Reason::new(C::KindNotSupported, "kind not supported"));
        }
        TargetSel::Known { target } => {
            if !name.supported_kinds().contains(&target.kind) {
                f.deny
                    .push(Reason::new(C::KindNotSupported, "kind not supported"));
            }
            ns = target.namespace.clone();
        }
        TargetSel::None => {}
    }
    if let Some(ns) = &ns {
        if SYSTEM_NAMESPACES.contains(&ns.as_str()) || ns == guard_namespace {
            f.deny
                .push(Reason::new(C::NamespaceProtected, "protected namespace"));
        } else if !policy.namespaces.allow.contains(ns) {
            f.deny
                .push(Reason::new(C::NamespaceNotAllowed, "namespace not allowed"));
        }
    }
    let principal = req.principal.to_string();
    match policy.requester(&principal) {
        None => f.deny.push(Reason::new(
            C::RequesterNotPermitted,
            "requester not listed",
        )),
        Some(r) => {
            if !r.actions.matches(name.as_str())
                || ns.as_deref().is_some_and(|n| !r.namespaces.matches(n))
            {
                f.deny.push(Reason::new(
                    C::RequesterNotPermitted,
                    "outside requester scope",
                ));
            }
            if r.always_require_approval && name.is_mutating() {
                f.approval.push(
                    Reason::new(C::ApprovalRequired, "requester always requires approval")
                        .detail(serde_json::json!({"why": "always_require_approval"})),
                );
            }
        }
    }
    match &req.params {
        Err(_) => f.deny.push(Reason::new(C::InvalidParams, "invalid params")),
        Ok(Params::Scale { replicas }) => {
            let b = &policy.actions.scale.bounds;
            if *replicas > b.max_replicas
                || (*replicas < b.min_replicas && !(b.allow_zero && *replicas == 0))
            {
                f.deny
                    .push(Reason::new(C::ParamOutOfBounds, "replicas out of bounds"));
            }
        }
        Ok(_) => {}
    }
    if name.is_mutating() && policy.evidence.required {
        match &req.evidence {
            EvidenceCheck::Missing => f.deny.push(Reason::new(C::EvidenceMissing, "no evidence")),
            EvidenceCheck::Invalid { .. } => {
                f.deny.push(Reason::new(C::EvidenceInvalid, "bad evidence"))
            }
            EvidenceCheck::Valid { .. } => {}
        }
    }
    if policy.tier(name) == Tier::Approval {
        f.approval.push(
            Reason::new(C::ApprovalRequired, "tier approval")
                .rule(format!("actions.{name}.tier"))
                .detail(serde_json::json!({"why": "tier"})),
        );
    }
    f
}

/// Evidence freshness, judged once at submit against `received_at`: `evidence_stale`,
/// `evidence_from_future`.
pub fn evidence_freshness(
    policy: &Policy,
    evidence: &Evidence,
    received_at: UnixMillis,
) -> Vec<Reason> {
    // TEMP stand-in (kernel lane).
    use crate::reason::ReasonCode as C;
    let mut out = vec![];
    let mut ts = vec![evidence.observed_at];
    ts.extend(evidence.signals.iter().map(|s| s.observed_at));
    if ts
        .iter()
        .any(|t| received_at.since(*t) > policy.evidence.max_age)
    {
        out.push(Reason::new(C::EvidenceStale, "evidence too old"));
    }
    if ts
        .iter()
        .any(|t| t.since(received_at) > policy.evidence.clock_skew)
    {
        out.push(Reason::new(
            C::EvidenceFromFuture,
            "evidence from the future",
        ));
    }
    out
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
    // TEMP stand-in (kernel lane): the subset the kernel tests exercise.
    use crate::policy::{AllowApprovalDeny, BlockOrApproval};
    use crate::reason::ReasonCode as C;
    use crate::snapshot::{NamespaceState, PodOwner, RolloutState, TargetState};
    let _ = (evidence, now);
    let mut f = Findings::default();
    let mut lf = LiveFacts::default();
    if matches!(
        snapshot.namespace,
        Some(NamespaceState::Missing | NamespaceState::Terminating)
    ) {
        f.block
            .push(Reason::new(C::TargetNotFound, "namespace missing"));
        return (f, lf);
    }
    match &snapshot.target {
        TargetState::Missing => f
            .block
            .push(Reason::new(C::TargetNotFound, "target missing")),
        TargetState::Workload(w) => {
            lf.target_key = Some(TargetKey::of(Some(&w.namespace), w.kind.as_str(), &w.name));
            lf.pins.uid = Some(w.uid.clone());
            lf.pods_affected = w.desired;
            if w.rollout == RolloutState::Progressing && action != ActionName::Rollback {
                f.block
                    .push(Reason::new(C::RolloutInProgress, "rollout in progress"));
            }
            match (action, params) {
                (ActionName::Restart, _) => {
                    if w.paused {
                        f.block.push(Reason::new(C::TargetPaused, "paused"));
                    }
                    if crate::health::workload_healthy(w) {
                        match policy.actions.restart.when_healthy {
                            BlockOrApproval::Block => {
                                f.block.push(Reason::new(C::TargetHealthy, "healthy"))
                            }
                            BlockOrApproval::RequireApproval => f.approval.push(
                                Reason::new(C::ApprovalRequired, "healthy")
                                    .detail(serde_json::json!({"why": "when_healthy"})),
                            ),
                        }
                    }
                    if w.desired > policy.actions.restart.max_pods {
                        f.block
                            .push(Reason::new(C::BlastRadiusExceeded, "max_pods"));
                    }
                }
                (ActionName::Scale, Params::Scale { replicas }) => {
                    lf.pins.replicas = Some(w.desired);
                    lf.pods_affected = (replicas - w.desired).abs();
                    if *replicas == w.desired {
                        f.block.push(Reason::new(C::AlreadyInDesiredState, "same"));
                    } else if *replicas < w.desired {
                        match policy.actions.scale.decrease {
                            AllowApprovalDeny::Allow => {}
                            AllowApprovalDeny::RequireApproval => f.approval.push(
                                Reason::new(C::ApprovalRequired, "decrease")
                                    .rule("actions.scale.decrease")
                                    .detail(serde_json::json!({"why": "decrease"})),
                            ),
                            AllowApprovalDeny::Deny => f
                                .deny
                                .push(Reason::new(C::ActionNotPermitted, "decrease denied")),
                        }
                    }
                    if w.hpa {
                        f.block.push(Reason::new(C::HpaManaged, "hpa"));
                    }
                }
                (ActionName::Rollback, _) => {
                    if w.paused {
                        f.block.push(Reason::new(C::TargetPaused, "paused"));
                    }
                    let cur = w.revision.unwrap_or(0);
                    match w
                        .history
                        .iter()
                        .filter(|h| h.revision < cur)
                        .max_by_key(|h| h.revision)
                    {
                        None => f.block.push(Reason::new(C::NoPreviousRevision, "none")),
                        Some(h) => {
                            lf.pins.from_revision = Some(cur);
                            lf.pins.to_revision = Some(h.revision);
                            lf.pins.to_template_hash = Some(h.template_hash.clone());
                        }
                    }
                }
                _ => f.deny.push(Reason::new(C::KindNotSupported, "kind")),
            }
        }
        TargetState::Pod(p) => {
            lf.pins.uid = Some(p.uid.clone());
            lf.pods_affected = 1;
            match &p.owner {
                PodOwner::Workload { kind, name, .. } => {
                    lf.target_key = Some(TargetKey::of(
                        Some(&p.namespace),
                        &format!("{kind:?}"),
                        name,
                    ));
                    lf.owner_replicas = p.owner_facts.as_ref().map(|o| o.desired);
                }
                PodOwner::Unmanaged => {
                    lf.target_key = Some(TargetKey::of(Some(&p.namespace), "Pod", &p.name));
                    f.deny.push(Reason::new(C::UnmanagedPod, "unmanaged"));
                }
            }
            if crate::health::pod_healthy(p) {
                f.block.push(Reason::new(C::TargetHealthy, "healthy"));
            }
        }
        TargetState::Node(n) => {
            lf.target_key = Some(TargetKey::of(None, "Node", &n.name));
            lf.pins.uid = Some(n.uid.clone());
            lf.pins.unschedulable = Some(n.unschedulable);
            if (action == ActionName::Cordon) == n.unschedulable {
                f.block.push(Reason::new(C::AlreadyInDesiredState, "same"));
            }
        }
    }
    (f, lf)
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
    // TEMP stand-in (kernel lane).
    use crate::reason::ReasonCode as C;
    use crate::snapshot::TargetState;
    let bad = || Reason::new(C::PreconditionUnknown, "cannot plan");
    match (&snapshot.target, action, params) {
        (TargetState::Workload(w), ActionName::Restart, _) => Ok(Mutation::Restart {
            namespace: w.namespace.clone(),
            kind: w.kind,
            name: w.name.clone(),
            uid: w.uid.clone(),
            generation: w.generation,
            restarted_at: now.to_rfc3339_secs(),
            add_annotations_map: !w.template_has_annotations,
            field_manager: crate::mutation::FIELD_MANAGER.into(),
        }),
        (TargetState::Workload(w), ActionName::Scale, Params::Scale { replicas }) => {
            Ok(Mutation::Scale {
                namespace: w.namespace.clone(),
                kind: w.kind,
                name: w.name.clone(),
                uid: w.uid.clone(),
                from: w.desired,
                to: *replicas,
            })
        }
        (TargetState::Workload(w), ActionName::Rollback, _) => {
            let cur = w.revision.unwrap_or(0);
            let h = w
                .history
                .iter()
                .filter(|h| h.revision < cur)
                .max_by_key(|h| h.revision)
                .ok_or_else(bad)?;
            Ok(Mutation::Rollback {
                namespace: w.namespace.clone(),
                name: w.name.clone(),
                uid: w.uid.clone(),
                generation: w.generation,
                from_revision: cur,
                to_revision: h.revision,
                to_template_hash: h.template_hash.clone(),
                template: h.template.clone(),
            })
        }
        (
            TargetState::Pod(p),
            ActionName::DeletePod,
            Params::DeletePod {
                grace_period_seconds,
            },
        ) => Ok(Mutation::EvictPod {
            namespace: p.namespace.clone(),
            name: p.name.clone(),
            uid: p.uid.clone(),
            grace_period_seconds: *grace_period_seconds,
            evict: policy.actions.delete_pod.evict,
        }),
        (TargetState::Node(n), ActionName::Cordon | ActionName::Uncordon, _) => {
            Ok(Mutation::SetUnschedulable {
                node: n.name.clone(),
                uid: n.uid.clone(),
                resource_version: n.resource_version.clone(),
                unschedulable: action == ActionName::Cordon,
                action_id: action_id.to_string(),
            })
        }
        _ => Err(bad()),
    }
}

/// The mutation of a compensation: scale back to `from`, roll forward to the revision left, uncordon.
pub fn plan_compensation(
    original: &Mutation,
    snapshot: &Snapshot,
    now: UnixMillis,
    action_id: &str,
) -> Result<Mutation, Reason> {
    // TEMP stand-in (kernel lane).
    use crate::reason::ReasonCode as C;
    use crate::snapshot::TargetState;
    let _ = now;
    let bad = || Reason::new(C::TargetChanged, "cannot plan compensation");
    match (original, &snapshot.target) {
        (
            Mutation::Scale {
                namespace,
                kind,
                name,
                uid,
                from,
                to,
            },
            TargetState::Workload(w),
        ) => Ok(Mutation::Scale {
            namespace: namespace.clone(),
            kind: *kind,
            name: name.clone(),
            uid: uid.clone(),
            from: w.desired.max(*to).min(*to),
            to: *from,
        }),
        (
            Mutation::Rollback {
                namespace,
                name,
                uid,
                from_revision,
                ..
            },
            TargetState::Workload(w),
        ) => {
            let h = w
                .history
                .iter()
                .find(|h| h.revision == *from_revision)
                .ok_or_else(bad)?;
            Ok(Mutation::Rollback {
                namespace: namespace.clone(),
                name: name.clone(),
                uid: uid.clone(),
                generation: w.generation,
                from_revision: w.revision.unwrap_or(0),
                to_revision: h.revision,
                to_template_hash: h.template_hash.clone(),
                template: h.template.clone(),
            })
        }
        (Mutation::SetUnschedulable { node, uid, .. }, TargetState::Node(n)) => {
            Ok(Mutation::SetUnschedulable {
                node: node.clone(),
                uid: uid.clone(),
                resource_version: n.resource_version.clone(),
                unschedulable: false,
                action_id: action_id.to_string(),
            })
        }
        _ => Err(bad()),
    }
}
