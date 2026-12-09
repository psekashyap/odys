//! The outcome verdict over API objects as the API server returns them (DESIGN.md section 10):
//! through Guard's own conversion, `model::deployment_facts`, `health::workload_snapshot` and
//! `verdict::judge`. The conversion module is private, so `src/convert.rs` is compiled into this test
//! unchanged (its own unit tests run here a second time).
#![allow(
    dead_code,
    unused_imports,
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::panic
)]

// `convert.rs` says `use crate::model::{...}`.
use guard_kube::model;

#[path = "../src/convert.rs"]
mod convert;

use guard_core::UnixMillis;
use guard_core::health::{HealthSnapshot, workload_snapshot};
use guard_core::snapshot::{GitopsDetect, RolloutState};
use guard_core::verdict::{Verdict, badness, judge};
use k8s_openapi::api::apps::v1::Deployment;
use k8s_openapi::api::core::v1::Pod;
use serde_json::{Value, json};

const RS_UID: &str = "rs-1";
const D_UID: &str = "d-1";

fn deployment(generation: i64, replicas: i64, status: Value) -> model::DeploymentObs {
    let v = json!({
        "apiVersion": "apps/v1", "kind": "Deployment",
        "metadata": {"name": "app", "namespace": "shop", "uid": D_UID, "generation": generation,
            "annotations": {"deployment.kubernetes.io/revision": "1"}},
        "spec": {"replicas": replicas,
            "selector": {"matchLabels": {"app": "app"}},
            "strategy": {"type": "RollingUpdate",
                "rollingUpdate": {"maxSurge": "25%", "maxUnavailable": "25%"}},
            "template": {"metadata": {"labels": {"app": "app"}},
                "spec": {"containers": [{"name": "main", "image": "registry.example/app:1"}]}}},
        "status": status,
    });
    let d: Deployment = serde_json::from_value(v).unwrap();
    convert::deployment(&d).unwrap()
}

fn replicaset(replicas: i64, ready: i64) -> model::ReplicaSetObs {
    convert::replicaset_raw(&json!({
        "apiVersion": "apps/v1", "kind": "ReplicaSet",
        "metadata": {"name": "app-5d4f8c7b9", "namespace": "shop", "uid": RS_UID, "generation": 2,
            "labels": {"app": "app", "pod-template-hash": "5d4f8c7b9"},
            "annotations": {"deployment.kubernetes.io/revision": "1"},
            "ownerReferences": [{"apiVersion": "apps/v1", "kind": "Deployment", "name": "app",
                "uid": D_UID, "controller": true}]},
        "spec": {"replicas": replicas,
            "selector": {"matchLabels": {"app": "app", "pod-template-hash": "5d4f8c7b9"}},
            "template": {"metadata": {"labels": {"app": "app", "pod-template-hash": "5d4f8c7b9"}},
                "spec": {"containers": [{"name": "main", "image": "registry.example/app:1"}]}}},
        "status": {"replicas": replicas, "readyReplicas": ready, "availableReplicas": ready,
            "observedGeneration": 2},
    }))
    .unwrap()
}

fn pod(name: &str, extra_meta: Value, status: Value, now: UnixMillis) -> model::PodObs {
    let mut meta = json!({"name": name, "namespace": "shop", "uid": format!("uid-{name}"),
        "creationTimestamp": "2026-12-08T09:00:00Z",
        "labels": {"app": "app", "pod-template-hash": "5d4f8c7b9"},
        "ownerReferences": [{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "app-5d4f8c7b9",
            "uid": RS_UID, "controller": true}]});
    for (k, v) in extra_meta.as_object().unwrap() {
        meta[k] = v.clone();
    }
    let p: Pod = serde_json::from_value(json!({"apiVersion": "v1", "kind": "Pod",
        "metadata": meta, "status": status}))
    .unwrap();
    convert::pod(&p, now).unwrap()
}

fn running_pod(name: &str, restarts: i64, now: UnixMillis) -> model::PodObs {
    pod(
        name,
        json!({}),
        json!({"phase": "Running", "podIP": "10.0.0.7",
            "conditions": [{"type": "Ready", "status": "True"}],
            "containerStatuses": [{"name": "main", "image": "registry.example/app:1", "imageID": "",
                "ready": true, "restartCount": restarts,
                "state": {"running": {"startedAt": "2026-12-08T09:00:05Z"}}}]}),
        now,
    )
}

fn snapshot(
    d: &model::DeploymentObs,
    rs: model::ReplicaSetObs,
    pods: Vec<model::PodObs>,
) -> HealthSnapshot {
    let around = model::Surroundings {
        replicasets: vec![rs],
        pods,
        pdbs: Vec::new(),
        hpas: Vec::new(),
    };
    let facts = model::deployment_facts(d, &around, false, &GitopsDetect::default()).unwrap();
    workload_snapshot(&facts)
}

const COMPLETED: &str = r#"{"type": "Progressing", "status": "True", "reason": "NewReplicaSetAvailable",
    "lastUpdateTime": "2026-12-08T09:00:30Z", "lastTransitionTime": "2026-12-08T09:00:00Z"}"#;

fn progressing_completed() -> Value {
    serde_json::from_str(COMPLETED).unwrap()
}

fn healthy(generation: i64, replicas: i64) -> model::DeploymentObs {
    deployment(
        generation,
        replicas,
        json!({"observedGeneration": generation, "replicas": replicas,
            "updatedReplicas": replicas, "readyReplicas": replicas,
            "availableReplicas": replicas,
            "conditions": [progressing_completed(),
                {"type": "Available", "status": "True", "reason": "MinimumReplicasAvailable"}]}),
    )
}

/// The Deployment scaled from 2 to 3 while its third pod is not ready: the scale is observed,
/// `replicas` and `updatedReplicas` are 3, `readyReplicas` and `availableReplicas` are 2, `Available`
/// is False (MinimumReplicasUnavailable: 2 < 3 - floor(25% of 3)), and `Progressing` is still the
/// `NewReplicaSetAvailable` of the last rollout, which the Deployment controller does not rewrite
/// for a scale.
fn scaled_to_three_with_two_ready() -> model::DeploymentObs {
    deployment(
        2,
        3,
        json!({"observedGeneration": 2, "replicas": 3, "updatedReplicas": 3,
            "readyReplicas": 2, "availableReplicas": 2, "unavailableReplicas": 1,
            "conditions": [progressing_completed(),
                {"type": "Available", "status": "False", "reason": "MinimumReplicasUnavailable"}]}),
    )
}

/// Guard scales a healthy Deployment from 2 to 3 and the third pod is still starting. Guard reads
/// the rollout as Complete and `Available` as false, which is the first place of the badness tuple.
/// The same two pods serve and nothing crash-loops, so samples like this are not `worsened`: the
/// verdict is `unknown` (`not_settled`) however many of them there are.
#[test]
fn a_scale_up_whose_new_pod_is_still_starting_is_not_worsened() {
    let now = UnixMillis::parse_rfc3339("2026-12-08T10:03:00Z").unwrap();
    let before = snapshot(
        &healthy(1, 2),
        replicaset(2, 2),
        vec![running_pod("a", 0, now), running_pod("b", 0, now)],
    );
    assert_eq!(badness(&before, Some(3)), (0, 0, 1, 0));

    let starting = pod(
        "c",
        json!({"creationTimestamp": "2026-12-08T10:00:01Z"}),
        json!({"phase": "Pending",
            "conditions": [{"type": "Ready", "status": "False", "reason": "ContainersNotReady"}],
            "containerStatuses": [{"name": "main", "image": "registry.example/app:1", "imageID": "",
                "ready": false, "restartCount": 0,
                "state": {"waiting": {"reason": "ContainerCreating"}}}]}),
        now,
    );
    let during = snapshot(
        &scaled_to_three_with_two_ready(),
        replicaset(3, 2),
        vec![running_pod("a", 0, now), running_pod("b", 0, now), starting],
    );
    assert_eq!(during.rollout, Some(RolloutState::Complete));
    assert_eq!(during.crashlooping, Some(0));
    assert_eq!(during.oom_killed, Some(0));
    assert_eq!(during.restarts, Some(0));
    assert_eq!(during.ready, Some(2), "the same two pods serve as before");
    assert_eq!(badness(&during, Some(3)), (1, 0, 1, 0));
    for n in [2, 18] {
        let samples = vec![Some(during.clone()); n];
        let (v, why) = judge(&before, &samples, Some(3));
        assert_eq!((v, why.as_deref()), (Verdict::Unknown, Some("not_settled")));
    }
}

/// The same scale-up with a third pod that crash-loops: `worsened`.
#[test]
fn a_scale_up_whose_new_pod_crash_loops_is_worsened() {
    let now = UnixMillis::parse_rfc3339("2026-12-08T10:03:00Z").unwrap();
    let before = snapshot(
        &healthy(1, 2),
        replicaset(2, 2),
        vec![running_pod("a", 0, now), running_pod("b", 0, now)],
    );
    let crashing = pod(
        "c",
        json!({"creationTimestamp": "2026-12-08T10:00:01Z"}),
        json!({"phase": "Running",
            "conditions": [{"type": "Ready", "status": "False", "reason": "ContainersNotReady"}],
            "containerStatuses": [{"name": "main", "image": "registry.example/app:1", "imageID": "",
                "ready": false, "restartCount": 3,
                "state": {"waiting": {"reason": "CrashLoopBackOff"}},
                "lastState": {"terminated": {"exitCode": 1, "reason": "Error",
                    "finishedAt": "2026-12-08T10:02:30Z"}}}]}),
        now,
    );
    let during = snapshot(
        &scaled_to_three_with_two_ready(),
        replicaset(3, 2),
        vec![running_pod("a", 0, now), running_pod("b", 0, now), crashing],
    );
    assert_eq!(during.crashlooping, Some(1));
    let samples = vec![Some(during.clone()), Some(during)];
    assert_eq!(judge(&before, &samples, Some(3)).0, Verdict::Worsened);
}

/// The restart counts of init containers and native sidecars are in the sum, and a pod being
/// deleted is left out of it.
#[test]
fn init_container_restarts_count_and_terminating_pods_do_not() {
    let now = UnixMillis::parse_rfc3339("2026-12-08T10:00:20Z").unwrap();
    let with_sidecar = pod(
        "a",
        json!({}),
        json!({"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}],
            "initContainerStatuses": [{"name": "mesh", "image": "i", "imageID": "", "ready": true,
                "restartCount": 3, "state": {"running": {"startedAt": "2026-12-08T09:00:05Z"}}}],
            "containerStatuses": [{"name": "main", "image": "i", "imageID": "", "ready": true,
                "restartCount": 1, "state": {"running": {"startedAt": "2026-12-08T09:00:05Z"}}}]}),
        now,
    );
    assert_eq!(with_sidecar.problems.restarts, 4);
    let leaving = pod(
        "b",
        json!({"deletionTimestamp": "2026-12-08T10:00:01Z"}),
        json!({"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}],
            "containerStatuses": [{"name": "main", "image": "i", "imageID": "", "ready": true,
                "restartCount": 40, "state": {"running": {"startedAt": "2026-12-08T09:00:05Z"}}}]}),
        now,
    );
    let s = snapshot(
        &healthy(1, 2),
        replicaset(2, 2),
        vec![with_sidecar, leaving],
    );
    assert_eq!(s.restarts, Some(4));
}

/// The snapshot's pod set stands for the UIDs of the pods that are not terminating: the same pods
/// in any order give the same number, a replaced pod gives another, and a pod on its way out is
/// not part of it.
#[test]
fn the_pod_set_changes_when_a_pod_is_replaced() {
    let now = UnixMillis::parse_rfc3339("2026-12-08T10:00:20Z").unwrap();
    let of = |pods: Vec<model::PodObs>| snapshot(&healthy(1, 2), replicaset(2, 2), pods).pod_set;
    let ab = of(vec![running_pod("a", 0, now), running_pod("b", 0, now)]);
    assert!(ab.is_some_and(|n| (0..1 << 48).contains(&n)), "{ab:?}");
    assert_eq!(
        of(vec![running_pod("b", 0, now), running_pod("a", 0, now)]),
        ab
    );
    // The restart counts are not part of it.
    assert_eq!(
        of(vec![running_pod("a", 3, now), running_pod("b", 0, now)]),
        ab
    );
    // `b` replaced by `c`: no restart count moved.
    let ac = of(vec![running_pod("a", 0, now), running_pod("c", 0, now)]);
    assert!(ac.is_some());
    assert_ne!(ac, ab);
    // `c` is being deleted: the set is `a` and `b` again.
    let leaving = pod(
        "c",
        json!({"deletionTimestamp": "2026-12-08T10:00:01Z"}),
        json!({"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}],
            "containerStatuses": [{"name": "main", "image": "i", "imageID": "", "ready": true,
                "restartCount": 0, "state": {"running": {"startedAt": "2026-12-08T09:00:05Z"}}}]}),
        now,
    );
    assert_eq!(
        of(vec![
            running_pod("a", 0, now),
            running_pod("b", 0, now),
            leaving
        ]),
        ab
    );
}
