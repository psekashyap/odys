//! Hand-built policies, requests and snapshots shared by the `checks_*` tests.
#![allow(dead_code)]

use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::policy::{Policy, Requester, Selector};
use guard_core::preconditions::Findings;
use guard_core::principal::Principal;
use guard_core::reason::ReasonCode;
use guard_core::request::{
    ActionSel, EvidenceCheck, Params, RequesterLabels, Signal, SignalType, SignalValue, TargetSel,
    ValidatedRequest,
};
use guard_core::snapshot::{
    GitopsOwner, IntOrPercent, NamespaceState, OwnerKind, PdbFacts, PodFacts, PodOwner,
    PodProblems, RevisionInfo, RolloutState, Snapshot, TargetState, WorkloadFacts,
};
use guard_core::{Dur, UnixMillis};
use serde_json::json;

pub const NOW: UnixMillis = UnixMillis(1_765_200_000_000);
pub const NS: &str = "shop";
pub const GUARD_NS: &str = "odys-guard";

pub fn agent() -> Principal {
    Principal::Agent("ops".into())
}

/// The shipped defaults, `shop` allowed, `agent:ops` listed with every action.
pub fn policy() -> Policy {
    let mut p = Policy::builtin_default();
    p.namespaces.allow = vec![NS.into(), "web".into()];
    p.requesters = vec![Requester {
        id: "agent:ops".into(),
        actions: Selector::all(),
        namespaces: Selector::all(),
        always_require_approval: false,
        budget: None,
    }];
    p
}

pub fn signal(ty: SignalType, value: Option<i64>) -> Signal {
    Signal {
        ty,
        name: None,
        source: "kubernetes".into(),
        observed_at: NOW.saturating_sub(Dur::secs(10)),
        value: value.map(SignalValue::Int),
        unit: None,
        query: None,
    }
}

pub fn evidence(signals: Vec<Signal>) -> guard_core::request::Evidence {
    guard_core::request::Evidence {
        observed_at: NOW.saturating_sub(Dur::secs(5)),
        signals,
        summary: Some("pods are crashing".into()),
        links: vec![],
    }
}

pub fn opaque_evidence() -> guard_core::request::Evidence {
    let mut s = signal(SignalType::Opaque, Some(5));
    s.name = Some("error rate".into());
    evidence(vec![s])
}

pub fn deploy_target(name: &str) -> Target {
    Target {
        namespace: Some(NS.into()),
        kind: TargetKind::Deployment,
        name: name.into(),
    }
}

pub fn pod_target(name: &str) -> Target {
    Target {
        namespace: Some(NS.into()),
        kind: TargetKind::Pod,
        name: name.into(),
    }
}

pub fn default_params(action: ActionName) -> Params {
    match action {
        ActionName::Restart => Params::Restart,
        ActionName::Scale => Params::Scale { replicas: 4 },
        ActionName::Rollback => Params::Rollback { to_revision: None },
        ActionName::DeletePod => Params::DeletePod {
            grace_period_seconds: None,
        },
        ActionName::Cordon => Params::Cordon,
        ActionName::Uncordon => Params::Uncordon,
        ActionName::TerminateDbConnections => Params::TerminateDbConnections {
            database: None,
            user: None,
            state: Default::default(),
            min_duration_seconds: 60,
            max_connections: 20,
        },
        ActionName::Status => Params::Status,
        ActionName::ListPending => Params::ListPending,
    }
}

/// A well-formed request from `agent:ops`.
pub fn request(action: ActionName, target: Option<Target>, params: Params) -> ValidatedRequest {
    ValidatedRequest {
        principal: agent(),
        action: ActionSel::Known { name: action },
        target: match target {
            Some(target) => TargetSel::Known { target },
            None => TargetSel::None,
        },
        params: Ok(params),
        raw_params: json!({}),
        labels: RequesterLabels::default(),
        reason: Some("the pods are crash-looping".into()),
        evidence: EvidenceCheck::Valid {
            evidence: evidence(vec![signal(SignalType::PodsCrashlooping, Some(2))]),
        },
        decision_ref: None,
        dry_run: false,
    }
}

pub fn restart_request() -> ValidatedRequest {
    request(
        ActionName::Restart,
        Some(deploy_target("web")),
        Params::Restart,
    )
}

pub fn template(hash: &str) -> serde_json::Value {
    json!({"metadata": {"labels": {"app": "web"}}, "spec": {"containers": [{"name": "web", "image": format!("web:{hash}")}]}})
}

pub fn revision(rev: i64, hash: &str) -> RevisionInfo {
    RevisionInfo {
        revision: rev,
        replicaset: format!("web-{hash}"),
        replicaset_uid: format!("rs-uid-{rev}"),
        template_hash: hash.into(),
        template: template(hash),
    }
}

/// A healthy, settled Deployment `shop/web` at revision 2 with three replicas.
pub fn healthy_deploy() -> WorkloadFacts {
    WorkloadFacts {
        kind: TargetKind::Deployment,
        namespace: NS.into(),
        name: "web".into(),
        uid: "uid-web".into(),
        generation: 7,
        observed_generation: Some(7),
        desired: 3,
        ready: 3,
        updated: 3,
        available: 3,
        available_condition: Some(true),
        rollout: RolloutState::Complete,
        rollout_completed_at: Some(NOW.saturating_sub(Dur::hours(1))),
        paused: false,
        revision: Some(2),
        history: vec![revision(1, "h1"), revision(2, "h2")],
        revision_history_limit: Some(10),
        current_template_hash: Some("h2".into()),
        template_has_annotations: true,
        restarted_at: None,
        problems: PodProblems::default(),
        hpa: false,
        gitops: GitopsOwner::None,
        pdbs: vec![],
        on_delete: false,
        partition: 0,
        ordered_ready: false,
    }
}

/// The same Deployment with two containers crash-looping.
pub fn crashing_deploy() -> WorkloadFacts {
    let mut w = healthy_deploy();
    w.ready = 1;
    w.available = 1;
    w.available_condition = Some(false);
    w.problems = PodProblems {
        crashlooping: 2,
        oom_killed_recent: 0,
        restarted_recent: 2,
        not_ready_pods: 2,
        restarts: 0,
        pod_set: None,
    };
    w
}

pub fn pdb(min_available: Option<IntOrPercent>, disruptions_allowed: i64) -> PdbFacts {
    PdbFacts {
        name: "web-pdb".into(),
        min_available,
        max_unavailable: None,
        disruptions_allowed,
        current_healthy: 3,
        desired_healthy: 2,
        generation: 1,
        observed_generation: Some(1),
        sync_failed: false,
    }
}

/// A crash-looping pod of `shop/web`.
pub fn crashing_pod() -> PodFacts {
    PodFacts {
        namespace: NS.into(),
        name: "web-h2-abcde".into(),
        uid: "uid-pod".into(),
        ip: Some("10.0.0.7".into()),
        ready: false,
        problems: PodProblems {
            crashlooping: 1,
            oom_killed_recent: 0,
            restarted_recent: 1,
            not_ready_pods: 1,
            restarts: 0,
            pod_set: None,
        },
        owner: PodOwner::Workload {
            kind: OwnerKind::Deployment,
            name: "web".into(),
            uid: "uid-web".into(),
        },
        owner_facts: Some(Box::new(crashing_deploy())),
        pdbs: vec![pdb(Some(IntOrPercent::Int(1)), 1)],
        db: None,
    }
}

pub fn snap(target: TargetState) -> Snapshot {
    Snapshot {
        read_at: NOW,
        namespace: Some(NamespaceState::Active),
        target,
    }
}

pub fn wl(w: WorkloadFacts) -> Snapshot {
    snap(TargetState::Workload(Box::new(w)))
}

pub fn pod(p: PodFacts) -> Snapshot {
    snap(TargetState::Pod(Box::new(p)))
}

/// Every code in a findings set, in order deny, block, approval.
pub fn codes(f: &Findings) -> Vec<ReasonCode> {
    f.deny
        .iter()
        .chain(f.block.iter())
        .chain(f.approval.iter())
        .map(|r| r.code)
        .collect()
}

pub fn deny_codes(f: &Findings) -> Vec<ReasonCode> {
    f.deny.iter().map(|r| r.code).collect()
}

pub fn block_codes(f: &Findings) -> Vec<ReasonCode> {
    f.block.iter().map(|r| r.code).collect()
}

/// The `detail.why` of every approval reason.
pub fn approval_whys(f: &Findings) -> Vec<String> {
    f.approval
        .iter()
        .map(|r| {
            assert_eq!(r.code, ReasonCode::ApprovalRequired);
            r.detail
                .as_ref()
                .and_then(|d| d.get("why"))
                .and_then(|w| w.as_str())
                .unwrap_or("")
                .to_string()
        })
        .collect()
}
