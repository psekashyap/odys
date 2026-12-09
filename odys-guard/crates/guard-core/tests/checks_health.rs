//! "Healthy now" (DESIGN.md section 9) and the health snapshots of API.md section 16.

mod checks_support;

use checks_support::*;
use guard_core::action::TargetKind;
use guard_core::health::{
    HealthSnapshot, node_snapshot, pod_healthy, pod_snapshot, snapshot_of, status_result,
    workload_healthy, workload_snapshot,
};
use guard_core::resource::GuardView;
use guard_core::snapshot::{
    GitopsOwner, IntOrPercent, NodeFacts, PodFacts, RolloutState, TargetState, WorkloadFacts,
};

/// A case name, a change to the healthy facts, and the expected judgement.
type Row<T> = (&'static str, fn(&mut T), bool);

#[test]
fn workload_health_table() {
    let rows: &[Row<WorkloadFacts>] = &[
        ("healthy", |_| {}, true),
        (
            "generation not observed",
            |w| w.observed_generation = Some(6),
            false,
        ),
        (
            "observed generation unknown",
            |w| w.observed_generation = None,
            false,
        ),
        ("one not ready", |w| w.ready = 2, false),
        ("one not updated", |w| w.updated = 2, false),
        ("one not available", |w| w.available = 2, false),
        ("more ready than desired", |w| w.ready = 4, false),
        (
            "Available false",
            |w| w.available_condition = Some(false),
            false,
        ),
        (
            "Available unknown on a Deployment",
            |w| w.available_condition = None,
            false,
        ),
        (
            "no Available condition on a StatefulSet",
            |w| {
                w.kind = TargetKind::StatefulSet;
                w.available_condition = None;
            },
            true,
        ),
        ("crash-looping", |w| w.problems.crashlooping = 1, false),
        (
            "OOM-killed recently",
            |w| w.problems.oom_killed_recent = 1,
            false,
        ),
        (
            "restarted recently",
            |w| w.problems.restarted_recent = 1,
            false,
        ),
        (
            "stalled rollout counts only through the numbers",
            |w| w.rollout = RolloutState::Stalled,
            true,
        ),
        (
            "scaled to zero and settled",
            |w| {
                w.desired = 0;
                w.ready = 0;
                w.updated = 0;
                w.available = 0;
            },
            true,
        ),
    ];
    for (name, f, want) in rows {
        let mut w = healthy_deploy();
        f(&mut w);
        assert_eq!(workload_healthy(&w), *want, "{name}");
    }
}

#[test]
fn pod_health_table() {
    let rows: &[Row<PodFacts>] = &[
        (
            "ready, no restart",
            |p| {
                p.ready = true;
                p.problems = Default::default();
            },
            true,
        ),
        (
            "not ready",
            |p| {
                p.ready = false;
                p.problems = Default::default();
            },
            false,
        ),
        (
            "ready but restarted recently",
            |p| {
                p.ready = true;
                p.problems = Default::default();
                p.problems.restarted_recent = 1;
            },
            false,
        ),
        (
            "ready but waiting in CrashLoopBackOff",
            |p| {
                p.ready = true;
                p.problems = Default::default();
                p.problems.crashlooping = 1;
            },
            false,
        ),
    ];
    for (name, f, want) in rows {
        let mut p = crashing_pod();
        f(&mut p);
        assert_eq!(pod_healthy(&p), *want, "{name}");
    }
}

#[test]
fn snapshots() {
    let w = crashing_deploy();
    assert_eq!(
        workload_snapshot(&w),
        HealthSnapshot {
            desired: Some(3),
            ready: Some(1),
            available: Some(1),
            updated: Some(3),
            crashlooping: Some(2),
            oom_killed: Some(0),
            restarts: Some(0),
            available_condition: Some(false),
            rollout: Some(RolloutState::Complete),
            revision: Some(2),
            ..HealthSnapshot::default()
        }
    );
    // The restart count of the pods reaches the snapshot the outcome verdict compares.
    let mut restarted = crashing_deploy();
    restarted.problems.restarts = 7;
    assert_eq!(workload_snapshot(&restarted).restarts, Some(7));
    // So does the pod set, where the reader computed one.
    assert_eq!(workload_snapshot(&restarted).pod_set, None);
    restarted.problems.pod_set = Some(99);
    assert_eq!(workload_snapshot(&restarted).pod_set, Some(99));
    let p = crashing_pod();
    assert_eq!(pod_snapshot(&p).restarts, Some(p.problems.restarts));
    let s = pod_snapshot(&p);
    assert_eq!(s.desired, Some(1));
    assert_eq!(s.ready, Some(0));
    assert_eq!(s.crashlooping, Some(1));
    assert_eq!(s.node_ready, None);

    let n = node();
    let s = node_snapshot(&n);
    assert_eq!(s.node_ready, Some(true));
    assert_eq!(s.node_pressure, Some(false));
    assert_eq!(s.unschedulable, Some(false));
    assert_eq!(s.desired, None);

    assert_eq!(snapshot_of(&TargetState::Missing), None);
}

fn node() -> NodeFacts {
    NodeFacts {
        name: "worker-1".into(),
        uid: "uid-node".into(),
        resource_version: "42".into(),
        unschedulable: false,
        ready: true,
        pressure: false,
        control_plane: false,
        tainted: false,
        cordoned_by_guard: None,
        cordoned_nodes: 0,
        schedulable_workers: 3,
        guard_cordoned_nodes: 0,
    }
}

fn gv() -> GuardView {
    GuardView {
        stop: false,
        freeze: false,
        busy: false,
        cooldown_until: None,
    }
}

#[test]
fn status_results() {
    let mut w = healthy_deploy();
    w.gitops = GitopsOwner::Flux;
    w.pdbs = vec![pdb(Some(IntOrPercent::Int(2)), 1)];
    let r = status_result(&TargetState::Workload(Box::new(w)), gv()).unwrap();
    assert!(r.healthy);
    assert_eq!(r.paused, Some(false));
    assert_eq!(r.hpa, Some(false));
    assert_eq!(r.gitops.as_deref(), Some("flux"));
    let pdb = r.pdb.unwrap();
    assert_eq!(
        (pdb.matching, pdb.disruptions_allowed, pdb.reliable),
        (1, 1, true)
    );

    let mut p = crashing_pod();
    p.pdbs[0].sync_failed = true;
    let r = status_result(&TargetState::Pod(Box::new(p)), gv()).unwrap();
    assert!(!r.healthy);
    assert!(!r.pdb.unwrap().reliable);
    assert_eq!(r.paused, None);

    let r = status_result(&TargetState::Node(Box::new(node())), gv()).unwrap();
    assert!(r.healthy);
    assert_eq!(r.pdb, None);

    assert!(status_result(&TargetState::Missing, gv()).is_none());

    // The result serialises to the closed StatusResult schema: numbers, booleans, enumerations.
    let r = status_result(&TargetState::Workload(Box::new(healthy_deploy())), gv()).unwrap();
    let v = serde_json::to_value(&r).unwrap();
    assert_eq!(v["gitops"], "none");
    assert!(v.get("pdb").is_none());
}

#[test]
fn a_managed_pods_outcome_baseline_is_its_owner() {
    // The outcome watcher samples the owning workload after a delete_pod, so the baseline must be
    // the owner's health, not the deleted pod's.
    let p = crashing_pod();
    let owner = p.owner_facts.as_deref().cloned().expect("managed pod");
    let t = TargetState::Pod(Box::new(p));
    assert_eq!(
        guard_core::health::outcome_baseline(&t, None),
        Some(workload_snapshot(&owner))
    );
    let w = TargetState::Workload(Box::new(owner.clone()));
    assert_eq!(
        guard_core::health::outcome_baseline(&w, None),
        snapshot_of(&w)
    );
}
