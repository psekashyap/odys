//! Snapshots of the fake cluster give the kernel's live checks every fact they need: no
//! `precondition_unknown` for a settled Deployment, a pod of a Deployment, or a pod of a bare ReplicaSet.

use guard_core::UnixMillis;
use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::policy::load_policy_str;
use guard_core::preconditions::live_checks;
use guard_core::reason::ReasonCode;
use guard_core::request::Params;
use guard_core::snapshot::{
    GitopsDetect, OwnerKind, PodOwner, RolloutState, SnapshotRequest, SnapshotResult, TargetState,
};
use guard_kube::Cluster;
use guard_kube::fake::FakeCluster;
use guard_kube::model::{OwnerRef, ReplicaSetObs, ReplicaSetWorkload, Selector};
use serde_json::json;

const POLICY: &str = "apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces:
  allow: [shop]
requesters:
  - id: \"agent:claude-code\"
";

async fn snapshot(c: &FakeCluster, kind: TargetKind, name: &str) -> guard_core::snapshot::Snapshot {
    let req = SnapshotRequest {
        target: Target {
            namespace: Some("shop".into()),
            kind,
            name: name.into(),
        },
        with_history: true,
        gitops: GitopsDetect::default(),
        database: None,
    };
    match c.snapshot(&req).await {
        SnapshotResult::Complete { snapshot } => snapshot,
        SnapshotResult::Incomplete { what } => panic!("{what}"),
    }
}

fn unknown_reasons(f: &guard_core::preconditions::Findings) -> Vec<String> {
    f.deny
        .iter()
        .chain(f.block.iter())
        .filter(|r| r.code == ReasonCode::PreconditionUnknown)
        .map(|r| format!("{r:?}"))
        .collect()
}

#[tokio::test]
async fn settled_deployment_and_its_pod_are_fully_known() {
    let policy = load_policy_str(POLICY, "odys-guard").unwrap();
    let c = FakeCluster::new();
    c.st().add_deployment("shop", "web", 2);
    let now = c.st().now;
    let s = snapshot(&c, TargetKind::Deployment, "web").await;
    let TargetState::Workload(w) = &s.target else {
        panic!()
    };
    assert_eq!(w.rollout, RolloutState::Complete);
    assert!(w.rollout_completed_at.is_some());
    let (f, _) = live_checks(
        &policy,
        ActionName::Restart,
        &Params::Restart,
        None,
        &s,
        now,
    );
    assert!(unknown_reasons(&f).is_empty(), "{:?}", unknown_reasons(&f));

    let pod = c.st().pods_of("shop", "web")[0].clone();
    let s = snapshot(&c, TargetKind::Pod, &pod).await;
    let (f, _) = live_checks(
        &policy,
        ActionName::DeletePod,
        &Params::DeletePod {
            grace_period_seconds: None,
        },
        None,
        &s,
        now,
    );
    assert!(unknown_reasons(&f).is_empty(), "{:?}", unknown_reasons(&f));
}

#[tokio::test]
async fn pod_of_a_bare_replicaset_has_owner_facts() {
    let policy = load_policy_str(POLICY, "odys-guard").unwrap();
    let c = FakeCluster::new();
    c.st().add_namespace("shop");
    let created = UnixMillis(c.st().now.0 - 3_600_000);
    let rs_uid = c.st().new_uid();
    c.st().replicasets.push(ReplicaSetObs {
        namespace: "shop".into(),
        name: "batch".into(),
        uid: rs_uid.clone(),
        controller: None,
        revision: None,
        template_hash: Some("abc".into()),
        template: json!({"metadata": {"labels": {"app": "batch"}}}),
        workload: ReplicaSetWorkload {
            selector: Selector::labels(&[("app", "batch")]),
            generation: 1,
            observed_generation: Some(1),
            replicas: 1,
            status_replicas: 1,
            ready: 1,
            available: 1,
            created_at: Some(created),
        },
    });
    let pod_uid = c.st().new_uid();
    c.st().pods.push(guard_kube::model::PodObs {
        namespace: "shop".into(),
        name: "batch-x".into(),
        uid: pod_uid,
        ip: None,
        labels: [("app".to_string(), "batch".to_string())]
            .into_iter()
            .collect(),
        ready: false,
        controller: Some(OwnerRef {
            kind: "ReplicaSet".into(),
            name: "batch".into(),
            uid: rs_uid.clone(),
        }),
        problems: Default::default(),
        created_at: None,
        terminating: false,
    });
    let s = snapshot(&c, TargetKind::Pod, "batch-x").await;
    let TargetState::Pod(p) = &s.target else {
        panic!()
    };
    assert_eq!(
        p.owner,
        PodOwner::Workload {
            kind: OwnerKind::ReplicaSet,
            name: "batch".into(),
            uid: rs_uid
        }
    );
    let o = p.owner_facts.as_ref().unwrap();
    assert_eq!(o.rollout, RolloutState::Complete);
    assert_eq!(o.rollout_completed_at, Some(created));
    assert_eq!(o.desired, 1);
    let now = c.st().now;
    let (f, _) = live_checks(
        &policy,
        ActionName::DeletePod,
        &Params::DeletePod {
            grace_period_seconds: None,
        },
        None,
        &s,
        now,
    );
    assert!(unknown_reasons(&f).is_empty(), "{:?}", unknown_reasons(&f));
}
