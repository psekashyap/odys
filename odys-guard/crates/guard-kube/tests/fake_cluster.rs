//! The fake cluster: snapshots, pinned mutations, scripted faults, samples, STOP.

use guard_core::action::{Target, TargetKind};
use guard_core::mutation::{ExecResult, FIELD_MANAGER, Mutation};
use guard_core::snapshot::{
    GitopsDetect, GitopsOwner, NamespaceState, OwnerKind, PodOwner, RolloutState, Snapshot,
    SnapshotRequest, SnapshotResult, StopRead, TargetState, WorkloadFacts,
};
use guard_kube::fake::{FakeCluster, FakeOp, Fault, HealthChange};
use guard_kube::model::{FLUX_KUSTOMIZE_LABEL, OwnerRef, PodObs};
use guard_kube::{Cluster, ClusterError, ExecCtx};
use std::time::Duration;

fn dep(ns: &str, name: &str) -> Target {
    Target {
        namespace: Some(ns.into()),
        kind: TargetKind::Deployment,
        name: name.into(),
    }
}

fn pod(ns: &str, name: &str) -> Target {
    Target {
        namespace: Some(ns.into()),
        kind: TargetKind::Pod,
        name: name.into(),
    }
}

fn req(target: Target, with_history: bool) -> SnapshotRequest {
    SnapshotRequest {
        target,
        with_history,
        gitops: GitopsDetect {
            argocd: true,
            flux: true,
            extra_labels: vec![],
            extra_annotations: vec![],
        },
        database: None,
    }
}

async fn complete(c: &FakeCluster, r: SnapshotRequest) -> Snapshot {
    match c.snapshot(&r).await {
        SnapshotResult::Complete { snapshot } => snapshot,
        SnapshotResult::Incomplete { what } => panic!("incomplete: {what}"),
    }
}

async fn workload(c: &FakeCluster, ns: &str, name: &str, history: bool) -> WorkloadFacts {
    match complete(c, req(dep(ns, name), history)).await.target {
        TargetState::Workload(w) => *w,
        other => panic!("not a workload: {other:?}"),
    }
}

fn restart_of(w: &WorkloadFacts, at: &str) -> Mutation {
    Mutation::Restart {
        namespace: w.namespace.clone(),
        kind: TargetKind::Deployment,
        name: w.name.clone(),
        uid: w.uid.clone(),
        generation: w.generation,
        restarted_at: at.into(),
        add_annotations_map: !w.template_has_annotations,
        field_manager: FIELD_MANAGER.into(),
    }
}

fn error_reason(r: &ExecResult) -> Option<&str> {
    match r {
        ExecResult::Error { reason, .. } => Some(reason),
        _ => None,
    }
}

#[tokio::test]
async fn snapshot_of_a_healthy_deployment() {
    let c = FakeCluster::new();
    let uid = c.st().add_deployment("shop", "web", 3);
    let s = complete(&c, req(dep("shop", "web"), true)).await;
    assert_eq!(s.namespace, Some(NamespaceState::Active));
    let TargetState::Workload(w) = s.target else {
        panic!()
    };
    assert_eq!(w.uid, uid);
    assert_eq!((w.desired, w.ready, w.updated, w.available), (3, 3, 3, 3));
    assert_eq!(w.rollout, RolloutState::Complete);
    assert!(w.rollout_completed_at.is_some());
    assert_eq!(w.revision, Some(1));
    assert_eq!(w.history.len(), 1);
    assert_eq!(
        w.current_template_hash.as_deref(),
        Some(w.history[0].template_hash.as_str())
    );
    assert!(!w.template_has_annotations);
    assert_eq!(w.problems.not_ready_pods, 0);
    assert_eq!(w.gitops, GitopsOwner::None);
    assert!(!w.hpa);
}

#[tokio::test]
async fn missing_namespace_and_target() {
    let c = FakeCluster::new();
    let s = complete(&c, req(dep("nowhere", "web"), false)).await;
    assert_eq!(s.namespace, Some(NamespaceState::Missing));
    assert_eq!(s.target, TargetState::Missing);
    c.st().add_namespace("shop");
    let s = complete(&c, req(dep("shop", "web"), false)).await;
    assert_eq!(s.namespace, Some(NamespaceState::Active));
    assert_eq!(s.target, TargetState::Missing);
    if let Some(n) = c.st().namespaces.get_mut("shop") {
        n.terminating = true;
    }
    let s = complete(&c, req(dep("shop", "web"), false)).await;
    assert_eq!(s.namespace, Some(NamespaceState::Terminating));
}

#[tokio::test]
async fn unsupported_kinds_are_incomplete() {
    let c = FakeCluster::new();
    c.st().add_namespace("shop");
    // StatefulSets and DaemonSets are read (lane C): a missing one is missing, not unreadable.
    for kind in [TargetKind::StatefulSet, TargetKind::DaemonSet] {
        let t = Target {
            namespace: Some("shop".into()),
            kind,
            name: "x".into(),
        };
        assert_eq!(
            complete(&c, req(t, false)).await.target,
            TargetState::Missing
        );
    }
    // Nodes are read (lane D): a missing one is missing. A node target with a namespace is not.
    let node = Target {
        namespace: None,
        kind: TargetKind::Node,
        name: "n1".into(),
    };
    assert_eq!(
        complete(&c, req(node, false)).await.target,
        TargetState::Missing
    );
    let namespaced = Target {
        namespace: Some("shop".into()),
        kind: TargetKind::Node,
        name: "n1".into(),
    };
    assert!(matches!(
        c.snapshot(&req(namespaced, false)).await,
        SnapshotResult::Incomplete { .. }
    ));
}

#[tokio::test]
async fn pod_snapshot_resolves_owner_and_pdbs() {
    let c = FakeCluster::new();
    let uid = c.st().add_deployment("shop", "web", 2);
    c.st().add_pdb("shop", "web-pdb", "web", 1);
    let name = c.st().pods_of("shop", "web")[0].clone();
    let s = complete(&c, req(pod("shop", &name), false)).await;
    let TargetState::Pod(p) = s.target else {
        panic!()
    };
    assert!(p.ready);
    assert_eq!(
        p.owner,
        PodOwner::Workload {
            kind: OwnerKind::Deployment,
            name: "web".into(),
            uid
        }
    );
    assert_eq!(p.owner_facts.as_ref().map(|w| w.desired), Some(2));
    assert_eq!(p.pdbs.len(), 1);
    assert!(p.pdbs[0].reliable());

    // A pod without a controller is unmanaged; one whose StatefulSet does not exist is unreadable.
    let mut bare = c.st().pods[0].clone();
    bare.name = "bare".into();
    bare.controller = None;
    let mut ss = bare.clone();
    ss.name = "ss-0".into();
    ss.controller = Some(OwnerRef {
        kind: "StatefulSet".into(),
        name: "ss".into(),
        uid: "u".into(),
    });
    c.st().pods.push(bare);
    c.st().pods.push(ss);
    let s = complete(&c, req(pod("shop", "bare"), false)).await;
    let TargetState::Pod(p) = s.target else {
        panic!()
    };
    assert_eq!(p.owner, PodOwner::Unmanaged);
    assert!(matches!(
        c.snapshot(&req(pod("shop", "ss-0"), false)).await,
        SnapshotResult::Incomplete { .. }
    ));
}

#[tokio::test]
async fn stale_pdb_is_unreliable() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    c.st().add_pdb("shop", "web-pdb", "web", 1);
    c.st().pdbs[0].generation = 2;
    let w = workload(&c, "shop", "web", false).await;
    assert_eq!(w.pdbs.len(), 1);
    assert!(!w.pdbs[0].reliable());
    c.st().pdbs[0].observed_generation = Some(2);
    c.st().pdbs[0].sync_failed = true;
    let w = workload(&c, "shop", "web", false).await;
    assert!(!w.pdbs[0].reliable());
}

#[tokio::test]
async fn gitops_and_hpa_detection() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 1);
    c.st()
        .deployment_mut("shop", "web")
        .map(|d| d.labels.insert(FLUX_KUSTOMIZE_LABEL.into(), "apps".into()));
    c.st().hpas.push(guard_kube::model::HpaObs {
        namespace: "shop".into(),
        name: "web".into(),
        target_api_version: "apps/v1".into(),
        target_kind: "Deployment".into(),
        target_name: "web".into(),
    });
    let w = workload(&c, "shop", "web", false).await;
    assert_eq!(w.gitops, GitopsOwner::Flux);
    assert!(w.hpa);
}

#[tokio::test]
async fn restart_applies_and_creates_a_revision() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    let w = workload(&c, "shop", "web", false).await;
    let m = restart_of(&w, "2026-12-08T10:00:00Z");
    assert_eq!(
        c.execute(&m, &ExecCtx::default()).await,
        ExecResult::Ok { attempts: 1 }
    );
    let after = workload(&c, "shop", "web", true).await;
    assert_eq!(after.generation, w.generation + 1);
    assert_eq!(after.revision, Some(2));
    assert_eq!(after.history.len(), 2);
    assert_eq!(after.restarted_at.as_deref(), Some("2026-12-08T10:00:00Z"));
    assert!(after.template_has_annotations);
    assert_eq!(after.rollout, RolloutState::Progressing);
    // The recorded value is observable after a crash.
    let seen = c.observe_interrupted(&m).await.unwrap_or_default();
    assert_eq!(seen["restarted_at_matches"], true);
    // A second restart on the old pins is a conflict, and changes nothing.
    let r = c.execute(&m, &ExecCtx::default()).await;
    assert_eq!(error_reason(&r), Some("conflict"));
    assert_eq!(
        workload(&c, "shop", "web", false).await.generation,
        after.generation
    );
}

#[tokio::test]
async fn broken_pins_conflict() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    let w = workload(&c, "shop", "web", false).await;
    c.st().bump_generation("shop", "web");
    let r = c.execute(&restart_of(&w, "t"), &ExecCtx::default()).await;
    assert_eq!(error_reason(&r), Some("conflict"));

    let w = workload(&c, "shop", "web", false).await;
    c.st().recreate_deployment("shop", "web");
    let scale = Mutation::Scale {
        namespace: "shop".into(),
        kind: TargetKind::Deployment,
        name: "web".into(),
        uid: w.uid.clone(),
        from: 2,
        to: 3,
    };
    let r = c.execute(&scale, &ExecCtx::default()).await;
    assert_eq!(error_reason(&r), Some("conflict"));
    assert_eq!(workload(&c, "shop", "web", false).await.desired, 2);
}

#[tokio::test]
async fn scale_pins_the_replica_count() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    let w = workload(&c, "shop", "web", false).await;
    let scale = |from, to| Mutation::Scale {
        namespace: "shop".into(),
        kind: TargetKind::Deployment,
        name: "web".into(),
        uid: w.uid.clone(),
        from,
        to,
    };
    let r = c.execute(&scale(3, 4), &ExecCtx::default()).await;
    assert_eq!(error_reason(&r), Some("conflict"));
    assert_eq!(
        c.execute(&scale(2, 4), &ExecCtx::default()).await,
        ExecResult::Ok { attempts: 1 }
    );
    assert_eq!(workload(&c, "shop", "web", false).await.desired, 4);
}

#[tokio::test]
async fn rollback_to_the_previous_revision() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 1);
    let w1 = workload(&c, "shop", "web", true).await;
    c.execute(&restart_of(&w1, "t1"), &ExecCtx::default()).await;
    let w2 = workload(&c, "shop", "web", true).await;
    assert_eq!(w2.revision, Some(2));
    let dest = w2.history.iter().find(|r| r.revision == 1).cloned();
    let Some(dest) = dest else { panic!() };
    let m = Mutation::Rollback {
        namespace: "shop".into(),
        name: "web".into(),
        uid: w2.uid.clone(),
        generation: w2.generation,
        from_revision: 2,
        to_revision: 1,
        to_template_hash: dest.template_hash.clone(),
        template: dest.template.clone(),
    };
    assert_eq!(
        c.dry_run(&m, &ExecCtx::default()).await.http_status,
        Some(200)
    );
    assert_eq!(
        c.execute(&m, &ExecCtx::default()).await,
        ExecResult::Ok { attempts: 1 }
    );
    let w3 = workload(&c, "shop", "web", true).await;
    // The controller reuses the old ReplicaSet and gives it the next revision number.
    assert_eq!(w3.revision, Some(3));
    assert_eq!(
        w3.current_template_hash.as_deref(),
        Some(dest.template_hash.as_str())
    );
    assert_eq!(w3.restarted_at, None);
    let seen = c.observe_interrupted(&m).await.unwrap_or_default();
    assert_eq!(seen["template_hash_matches"], true);
}

#[tokio::test]
async fn eviction_honours_budgets_and_uid() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    c.st().add_pdb("shop", "web-pdb", "web", 0);
    let name = c.st().pods_of("shop", "web")[0].clone();
    let uid = c
        .st()
        .pod_mut("shop", &name)
        .map(|p| p.uid.clone())
        .unwrap_or_default();
    let evict = |uid: &str, evict| Mutation::EvictPod {
        namespace: "shop".into(),
        name: name.clone(),
        uid: uid.into(),
        grace_period_seconds: None,
        evict,
    };
    let r = c.execute(&evict(&uid, true), &ExecCtx::default()).await;
    assert_eq!(error_reason(&r), Some("pdb_refused"));
    c.st().pdbs[0].disruptions_allowed = 1;
    let r = c
        .execute(&evict("other-uid", true), &ExecCtx::default())
        .await;
    assert_eq!(error_reason(&r), Some("conflict"));
    let r = c.execute(&evict(&uid, true), &ExecCtx::default()).await;
    assert_eq!(r, ExecResult::Ok { attempts: 1 });
    assert_eq!(c.st().pdbs[0].disruptions_allowed, 0);
    let seen = c
        .observe_interrupted(&evict(&uid, true))
        .await
        .unwrap_or_default();
    assert_eq!(seen["target"], "missing");
    // A direct delete ignores the budget.
    let other = c.st().pods_of("shop", "web")[0].clone();
    let ouid = c
        .st()
        .pod_mut("shop", &other)
        .map(|p| p.uid.clone())
        .unwrap_or_default();
    let del = Mutation::EvictPod {
        namespace: "shop".into(),
        name: other,
        uid: ouid,
        grace_period_seconds: Some(0),
        evict: false,
    };
    assert_eq!(
        c.execute(&del, &ExecCtx::default()).await,
        ExecResult::Ok { attempts: 1 }
    );
}

#[tokio::test]
async fn multiple_budgets_make_eviction_indeterminate() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    c.st().add_pdb("shop", "a", "web", 1);
    c.st().add_pdb("shop", "b", "web", 1);
    let name = c.st().pods_of("shop", "web")[0].clone();
    let uid = c
        .st()
        .pod_mut("shop", &name)
        .map(|p| p.uid.clone())
        .unwrap_or_default();
    let r = c
        .execute(
            &Mutation::EvictPod {
                namespace: "shop".into(),
                name,
                uid,
                grace_period_seconds: None,
                evict: true,
            },
            &ExecCtx::default(),
        )
        .await;
    assert!(matches!(r, ExecResult::Indeterminate { .. }));
}

#[tokio::test]
async fn a_patch_of_a_missing_node_is_rejected() {
    let c = FakeCluster::new();
    let m = Mutation::SetUnschedulable {
        node: "n1".into(),
        uid: "u".into(),
        resource_version: "1".into(),
        unschedulable: true,
        action_id: "a".into(),
        cordoned_by: None,
    };
    let r = c.execute(&m, &ExecCtx::default()).await;
    assert_eq!(error_reason(&r), Some("rejected"));
}

#[tokio::test(start_paused = true)]
async fn scripted_faults() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    let w = workload(&c, "shop", "web", false).await;
    let m = restart_of(&w, "t");
    let ctx = ExecCtx::default();

    c.st().fail_next(FakeOp::Execute, Fault::Forbidden);
    assert!(matches!(
        c.execute(&m, &ctx).await,
        ExecResult::Forbidden { .. }
    ));
    c.st().fail_next(FakeOp::Execute, Fault::Timeout);
    assert_eq!(
        c.execute(&m, &ctx).await,
        ExecResult::Timeout { attempts: 1 }
    );
    c.st().fail_next(FakeOp::Execute, Fault::Status(503));
    assert!(matches!(
        c.execute(&m, &ctx).await,
        ExecResult::Indeterminate { .. }
    ));
    c.st().fail_next(FakeOp::Execute, Fault::Unreachable);
    assert_eq!(
        error_reason(&c.execute(&m, &ctx).await),
        Some("unreachable")
    );
    c.st().fail_next(FakeOp::Execute, Fault::RateLimited);
    assert_eq!(
        error_reason(&c.execute(&m, &ctx).await),
        Some("rate_limited")
    );
    // None of those landed.
    assert_eq!(
        workload(&c, "shop", "web", false).await.generation,
        w.generation
    );

    // A timeout whose request landed: the change is there.
    c.st().fail_next(FakeOp::Execute, Fault::TimeoutLanded);
    assert_eq!(
        c.execute(&m, &ctx).await,
        ExecResult::Timeout { attempts: 1 }
    );
    assert_eq!(
        workload(&c, "shop", "web", false).await.generation,
        w.generation + 1
    );

    // Reads.
    c.st().fail_next(FakeOp::Snapshot, Fault::Forbidden);
    assert!(matches!(
        c.snapshot(&req(dep("shop", "web"), false)).await,
        SnapshotResult::Incomplete { .. }
    ));
    c.st()
        .fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_secs(60)));
    assert!(matches!(
        c.snapshot(&req(dep("shop", "web"), false)).await,
        SnapshotResult::Incomplete { .. }
    ));
    c.st()
        .fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_secs(1)));
    assert!(matches!(
        c.snapshot(&req(dep("shop", "web"), false)).await,
        SnapshotResult::Complete { .. }
    ));
    c.st().fail_next(FakeOp::Sample, Fault::Timeout);
    assert_eq!(
        c.sample(&dep("shop", "web")).await,
        Err(ClusterError::Timeout)
    );
    c.st().fail_next(FakeOp::ClusterUid, Fault::Status(500));
    assert!(c.cluster_uid().await.is_err());
    assert_eq!(c.cluster_uid().await, Ok("fake-cluster-uid".to_string()));
    // `Any` applies to whichever call comes next.
    c.st().fail_next(FakeOp::Any, Fault::Forbidden);
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Unreadable);
}

#[tokio::test]
async fn stop_marker() {
    let c = FakeCluster::new();
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Absent);
    c.st().stop_configmaps.insert("guard-stop".into());
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Present);
    assert_eq!(c.read_stop("other").await, StopRead::Absent);
    c.st().fail_next(FakeOp::ReadStop, Fault::Timeout);
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Unreadable);
}

#[tokio::test]
async fn health_changes_after_samples() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    let w = workload(&c, "shop", "web", false).await;
    c.execute(&restart_of(&w, "t"), &ExecCtx::default()).await;
    c.st()
        .after_samples("shop", "web", 2, HealthChange::CrashLooping);
    let t = dep("shop", "web");
    for _ in 0..2 {
        let s = c.sample(&t).await.ok().flatten().unwrap_or_default();
        assert_eq!(s.crashlooping, Some(0));
        assert_eq!(s.rollout, Some(RolloutState::Progressing));
    }
    let s = c.sample(&t).await.ok().flatten().unwrap_or_default();
    assert_eq!(s.crashlooping, Some(2));
    assert_eq!(s.ready, Some(0));
    assert_eq!(s.available_condition, Some(false));

    c.st()
        .after_samples("shop", "web", 0, HealthChange::Healthy);
    let s = c.sample(&t).await.ok().flatten().unwrap_or_default();
    assert_eq!((s.ready, s.crashlooping), (Some(2), Some(0)));
    assert_eq!(s.rollout, Some(RolloutState::Complete));

    // A target that disappeared samples as gone.
    c.st().deployments.clear();
    assert_eq!(c.sample(&t).await, Ok(None));
}

#[tokio::test]
async fn pod_problems_add_up() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    {
        let mut st = c.st();
        let names = st.pods_of("shop", "web");
        if let Some(p) = st.pod_mut("shop", &names[0]) {
            p.ready = false;
            p.problems.oom_killed_recent = 1;
            p.problems.restarted_recent = 2;
        }
    }
    let w = workload(&c, "shop", "web", false).await;
    assert_eq!(w.problems.not_ready_pods, 1);
    assert_eq!(w.problems.oom_killed_recent, 1);
    assert_eq!(w.problems.restarted_recent, 2);
}

/// The restart count a sample carries: the sum over the workload's pods that are not being
/// deleted. An old pod on its way out must not move the count when it finally disappears.
#[tokio::test]
async fn restarts_add_up_over_pods_that_are_not_terminating() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 3);
    let t = dep("shop", "web");
    assert_eq!(c.sample(&t).await.unwrap().unwrap().restarts, Some(0));
    {
        let mut st = c.st();
        let names = st.pods_of("shop", "web");
        st.pod_mut("shop", &names[0]).unwrap().problems.restarts = 2;
        st.pod_mut("shop", &names[1]).unwrap().problems.restarts = 3;
        let leaving = st.pod_mut("shop", &names[2]).unwrap();
        leaving.problems.restarts = 40;
        leaving.terminating = true;
    }
    let w = workload(&c, "shop", "web", false).await;
    assert_eq!(w.problems.restarts, 5);
    assert_eq!(c.sample(&t).await.unwrap().unwrap().restarts, Some(5));
}

#[tokio::test]
async fn events_and_dry_runs_are_recorded() {
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 1);
    let w = workload(&c, "shop", "web", false).await;
    let a = c.dry_run(&restart_of(&w, "t"), &ExecCtx::default()).await;
    assert_eq!(a.http_status, Some(200));
    // A dry run changes nothing.
    assert_eq!(
        workload(&c, "shop", "web", false).await.generation,
        w.generation
    );
    c.publish_event("odys-guard", "AuditHead", "seq=1").await;
    assert_eq!(c.st().events.len(), 1);
    assert_eq!(c.st().dry_runs.len(), 1);
    let _unused: Option<PodObs> = None;
}
