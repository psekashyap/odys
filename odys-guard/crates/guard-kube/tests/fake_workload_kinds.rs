//! StatefulSets and DaemonSets in the fake cluster and the shared model (lane C): snapshots, rollout
//! state without a `Progressing` condition, pod owner resolution, pinned restart and scale.

use guard_core::action::{Target, TargetKind};
use guard_core::mutation::{ExecResult, FIELD_MANAGER, Mutation};
use guard_core::snapshot::{
    GitopsDetect, OwnerKind, PodOwner, RolloutState, SnapshotRequest, SnapshotResult, TargetState,
    WorkloadFacts,
};
use guard_kube::fake::{FakeCluster, HealthChange};
use guard_kube::{Cluster, ExecCtx};

fn target(kind: TargetKind, name: &str) -> Target {
    Target {
        namespace: Some("shop".into()),
        kind,
        name: name.into(),
    }
}

fn req(t: Target) -> SnapshotRequest {
    SnapshotRequest {
        target: t,
        with_history: false,
        gitops: GitopsDetect::default(),
        database: None,
    }
}

async fn state(c: &FakeCluster, kind: TargetKind, name: &str) -> TargetState {
    match c.snapshot(&req(target(kind, name))).await {
        SnapshotResult::Complete { snapshot } => snapshot.target,
        SnapshotResult::Incomplete { what } => panic!("incomplete: {what}"),
    }
}

async fn facts(c: &FakeCluster, kind: TargetKind, name: &str) -> WorkloadFacts {
    match state(c, kind, name).await {
        TargetState::Workload(w) => *w,
        other => panic!("not a workload: {other:?}"),
    }
}

fn restart_of(w: &WorkloadFacts) -> Mutation {
    Mutation::Restart {
        namespace: w.namespace.clone(),
        kind: w.kind,
        name: w.name.clone(),
        uid: w.uid.clone(),
        generation: w.generation,
        restarted_at: "2026-12-08T10:00:00Z".into(),
        add_annotations_map: !w.template_has_annotations,
        field_manager: FIELD_MANAGER.into(),
    }
}

#[tokio::test]
async fn snapshots_of_a_healthy_statefulset_and_daemonset() {
    let c = FakeCluster::new();
    let su = c.st().add_statefulset("shop", "db", 3);
    let du = c.st().add_daemonset("shop", "agent", 2);
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(
        (s.kind, s.uid.as_str()),
        (TargetKind::StatefulSet, su.as_str())
    );
    assert_eq!((s.desired, s.ready, s.updated, s.available), (3, 3, 3, 3));
    assert_eq!(s.rollout, RolloutState::Complete);
    assert_eq!(s.available_condition, None);
    assert!(
        s.rollout_completed_at.is_some(),
        "the newest pod's creation"
    );
    assert!(guard_core::health::workload_healthy(&s));
    let d = facts(&c, TargetKind::DaemonSet, "agent").await;
    assert_eq!(
        (d.kind, d.uid.as_str()),
        (TargetKind::DaemonSet, du.as_str())
    );
    assert_eq!(d.desired, 2);
    assert!(guard_core::health::workload_healthy(&d));
    assert_eq!(c.st().pods_of("shop", "db"), vec!["db-0", "db-1", "db-2"]);
    assert_eq!(c.st().pods_of("shop", "agent").len(), 2);
}

#[tokio::test]
async fn a_crash_looping_statefulset_is_unhealthy_not_in_progress() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 2);
    c.st()
        .apply_health("shop", "db", HealthChange::CrashLooping);
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Complete);
    assert!(!guard_core::health::workload_healthy(&s));
    assert_eq!(s.problems.crashlooping, 2);
    // An update left pending while pods crash-loop is stalled, not progressing.
    c.st().apply_health("shop", "db", HealthChange::Stalled);
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Stalled);
    // An update pending with healthy pods is in progress; a lagging observed generation too.
    {
        let mut st = c.st();
        st.apply_health("shop", "db", HealthChange::Healthy);
        let x = st.statefulset_mut("shop", "db").unwrap();
        x.updated = 1;
    }
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Progressing);
    {
        let mut st = c.st();
        let x = st.statefulset_mut("shop", "db").unwrap();
        x.updated = 2;
        x.meta.generation += 1;
    }
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Progressing);
}

#[tokio::test]
async fn partition_and_on_delete_decide_what_a_rollout_must_update() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 3);
    {
        let mut st = c.st();
        let x = st.statefulset_mut("shop", "db").unwrap();
        x.partition = 2;
        x.updated = 1;
    }
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(
        s.rollout,
        RolloutState::Complete,
        "only ordinal 2 is updated"
    );
    assert_eq!(s.partition, 2);
    {
        let mut st = c.st();
        let x = st.statefulset_mut("shop", "db").unwrap();
        x.partition = 0;
        x.on_delete = true;
        x.ordered_ready = true;
    }
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Complete, "OnDelete rolls nothing");
    assert!(s.on_delete && s.ordered_ready);
}

#[tokio::test]
async fn pods_of_both_kinds_resolve_to_their_owner() {
    let c = FakeCluster::new();
    let su = c.st().add_statefulset("shop", "db", 2);
    let du = c.st().add_daemonset("shop", "agent", 1);
    for (pod, kind, name, uid) in [
        ("db-1", OwnerKind::StatefulSet, "db", su.clone()),
        ("agent-n0", OwnerKind::DaemonSet, "agent", du.clone()),
    ] {
        let TargetState::Pod(p) = state(&c, TargetKind::Pod, pod).await else {
            panic!("{pod} is not a pod")
        };
        assert_eq!(
            p.owner,
            PodOwner::Workload {
                kind,
                name: name.into(),
                uid
            }
        );
        let o = p.owner_facts.expect("owner facts");
        assert_eq!(o.name, name);
    }
    // The owner was replaced (another UID under the same name): unreadable, not a guess.
    c.st().statefulset_mut("shop", "db").unwrap().meta.uid = "other".into();
    assert!(matches!(
        c.snapshot(&req(target(TargetKind::Pod, "db-0"))).await,
        SnapshotResult::Incomplete { .. }
    ));
}

#[tokio::test]
async fn restart_and_scale_are_pinned() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 2);
    c.st().add_daemonset("shop", "agent", 2);
    let ctx = ExecCtx::default();
    for (kind, name) in [
        (TargetKind::StatefulSet, "db"),
        (TargetKind::DaemonSet, "agent"),
    ] {
        let w = facts(&c, kind, name).await;
        let m = restart_of(&w);
        assert!(matches!(c.execute(&m, &ctx).await, ExecResult::Ok { .. }));
        let after = facts(&c, kind, name).await;
        assert_eq!(after.generation, w.generation + 1);
        assert_eq!(after.restarted_at.as_deref(), Some("2026-12-08T10:00:00Z"));
        assert_eq!(after.rollout, RolloutState::Progressing, "not observed yet");
        // The same pins again: the generation moved, the test fails.
        assert!(matches!(
            c.execute(&m, &ctx).await,
            ExecResult::Error { .. }
        ));
    }
    let w = facts(&c, TargetKind::StatefulSet, "db").await;
    let scale = Mutation::Scale {
        namespace: "shop".into(),
        kind: TargetKind::StatefulSet,
        name: "db".into(),
        uid: w.uid.clone(),
        from: 2,
        to: 3,
    };
    assert!(matches!(
        c.execute(&scale, &ctx).await,
        ExecResult::Ok { .. }
    ));
    assert_eq!(facts(&c, TargetKind::StatefulSet, "db").await.desired, 3);
    assert!(matches!(
        c.execute(&scale, &ctx).await,
        ExecResult::Error { .. }
    ));
    // A DaemonSet has no scale subresource.
    let w = facts(&c, TargetKind::DaemonSet, "agent").await;
    let scale = Mutation::Scale {
        namespace: "shop".into(),
        kind: TargetKind::DaemonSet,
        name: "agent".into(),
        uid: w.uid,
        from: 2,
        to: 3,
    };
    assert!(!matches!(
        c.execute(&scale, &ctx).await,
        ExecResult::Ok { .. }
    ));
}

#[tokio::test]
async fn health_changes_apply_to_both_kinds_on_samples() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 2);
    c.st()
        .after_samples("shop", "db", 1, HealthChange::CrashLooping);
    let t = target(TargetKind::StatefulSet, "db");
    let first = c.sample(&t).await.unwrap().unwrap();
    assert_eq!(first.crashlooping, Some(0));
    let second = c.sample(&t).await.unwrap().unwrap();
    assert_eq!(second.crashlooping, Some(2));
    assert_eq!(second.ready, Some(0));
    assert_eq!(second.available_condition, None);
}

/// Put pod `pod` of the fake on the update revision (`true`) or an older one, crash-looping or not.
fn set_pod(c: &FakeCluster, pod: &str, on_update: bool, crashing: bool) {
    let mut st = c.st();
    let (rev_label, update_rev) = {
        if let Some(s) = st
            .statefulsets
            .iter()
            .find(|s| pod.starts_with(&s.meta.name))
        {
            (
                guard_kube::model::REVISION_HASH_LABEL,
                s.update_revision.clone().expect("an update revision"),
            )
        } else {
            let d = st.daemonsets.first().expect("a DaemonSet");
            (
                guard_kube::model::TEMPLATE_GENERATION_LABEL,
                d.meta.annotations[guard_kube::model::TEMPLATE_GENERATION_ANNOTATION].clone(),
            )
        }
    };
    let p = st.pod_mut("shop", pod).expect("the pod");
    let value = if on_update {
        update_rev
    } else {
        "older".to_string()
    };
    p.labels.insert(rev_label.to_string(), value);
    p.problems.crashlooping = i64::from(crashing);
    p.problems.restarted_recent = i64::from(crashing);
    p.ready = !crashing;
}

/// An update pending on a Parallel StatefulSet or a DaemonSet: the controllers replace an old pod that
/// crash-loops, so only crash-looping pods on the update revision stall the rollout. An old-revision
/// pod crash-looping leaves it progressing (still "in progress" for restart and scale).
#[tokio::test]
async fn only_update_revision_pods_crash_looping_stall_a_rollout() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 4);
    c.st().statefulset_mut("shop", "db").unwrap().updated = 2;
    for (pod, on_update) in [
        ("db-0", false),
        ("db-1", false),
        ("db-2", true),
        ("db-3", true),
    ] {
        set_pod(&c, pod, on_update, false);
    }
    set_pod(&c, "db-0", false, true);
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(
        s.rollout,
        RolloutState::Progressing,
        "old pod crash-looping"
    );
    set_pod(&c, "db-0", false, false);
    set_pod(&c, "db-3", true, true);
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(
        s.rollout,
        RolloutState::Stalled,
        "updated pod crash-looping"
    );

    // A pod without the label: Guard cannot tell its revision, so it does not count as updated.
    c.st().pod_mut("shop", "db-3").unwrap().labels.clear();
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Progressing);

    let c = FakeCluster::new();
    c.st().add_daemonset("shop", "agent", 3);
    c.st().daemonset_mut("shop", "agent").unwrap().updated = 1;
    let pods = c.st().pods_of("shop", "agent");
    set_pod(&c, &pods[0], true, false);
    set_pod(&c, &pods[1], false, false);
    set_pod(&c, &pods[2], false, true);
    let d = facts(&c, TargetKind::DaemonSet, "agent").await;
    assert_eq!(
        d.rollout,
        RolloutState::Progressing,
        "old pod crash-looping"
    );
    set_pod(&c, &pods[2], false, false);
    set_pod(&c, &pods[0], true, true);
    let d = facts(&c, TargetKind::DaemonSet, "agent").await;
    assert_eq!(
        d.rollout,
        RolloutState::Stalled,
        "updated pod crash-looping"
    );
}

/// With OrderedReady the StatefulSet controller rolls nothing while any pod is not running and ready,
/// so a crash-looping pod of either revision stalls a pending update.
#[tokio::test]
async fn ordered_ready_stalls_on_any_crash_looping_pod() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 3);
    {
        let mut st = c.st();
        let s = st.statefulset_mut("shop", "db").unwrap();
        s.ordered_ready = true;
        s.updated = 1;
    }
    set_pod(&c, "db-0", false, true);
    set_pod(&c, "db-1", false, false);
    set_pod(&c, "db-2", true, false);
    let s = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Stalled);
}

/// A StatefulSet scaled to zero (or a DaemonSet no node should run) has no pod whose creation could
/// date its last rollout. Nothing is left to settle, so the completion time is known (the epoch), not
/// unknown, which would hold every later action as `precondition_unknown` while `settle` is above zero.
#[tokio::test]
async fn a_workload_without_pods_has_nothing_to_settle() {
    let c = FakeCluster::new();
    c.st().add_statefulset("shop", "db", 0);
    c.st().add_daemonset("shop", "agent", 0);
    for kind in [TargetKind::StatefulSet, TargetKind::DaemonSet] {
        let name = if kind == TargetKind::StatefulSet {
            "db"
        } else {
            "agent"
        };
        let w = facts(&c, kind, name).await;
        assert_eq!(w.rollout, RolloutState::Complete, "{kind}");
        assert_eq!(
            w.rollout_completed_at,
            Some(guard_audit::UnixMillis(0)),
            "{kind}"
        );
    }
    // Replicas wanted but no pod yet: still unknown.
    c.st().statefulset_mut("shop", "db").unwrap().replicas = 1;
    {
        let mut st = c.st();
        let s = st.statefulset_mut("shop", "db").unwrap();
        s.updated = 1;
        s.status_replicas = 1;
    }
    let w = facts(&c, TargetKind::StatefulSet, "db").await;
    assert_eq!(w.rollout_completed_at, None);
}
