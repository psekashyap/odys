//! Nodes in the fake cluster (lane D): snapshots with the cluster-wide counts, the pinned cordon and
//! uncordon patch with its bounded retry, dry runs, samples and interrupted-patch observation.

use guard_core::action::{Target, TargetKind};
use guard_core::mutation::{CORDON_ANNOTATION, ExecResult, Mutation};
use guard_core::snapshot::{GitopsDetect, NodeFacts, SnapshotRequest, SnapshotResult, TargetState};
use guard_kube::fake::{FakeCluster, HealthChange};
use guard_kube::{Cluster, ExecCtx};
use serde_json::json;

const ID: &str = "act_01JABCDEFGHJKMNPQRSTVWXYZ0";
const ID2: &str = "act_01JABCDEFGHJKMNPQRSTVWXYZ1";

fn node_target(name: &str) -> Target {
    Target {
        namespace: None,
        kind: TargetKind::Node,
        name: name.into(),
    }
}

/// A control-plane node and three workers.
fn cluster() -> FakeCluster {
    let c = FakeCluster::new();
    {
        let mut st = c.st();
        st.add_node("cp", true);
        for w in ["w1", "w2", "w3"] {
            st.add_node(w, false);
        }
    }
    c
}

async fn facts(c: &FakeCluster, name: &str) -> Option<NodeFacts> {
    let req = SnapshotRequest {
        target: node_target(name),
        with_history: false,
        gitops: GitopsDetect::default(),
        database: None,
    };
    match c.snapshot(&req).await {
        SnapshotResult::Complete { snapshot } => {
            assert_eq!(snapshot.namespace, None);
            match snapshot.target {
                TargetState::Node(n) => Some(*n),
                TargetState::Missing => None,
                other => panic!("not a node: {other:?}"),
            }
        }
        SnapshotResult::Incomplete { what } => panic!("incomplete: {what}"),
    }
}

fn patch(n: &NodeFacts, unschedulable: bool, id: &str) -> Mutation {
    Mutation::SetUnschedulable {
        node: n.name.clone(),
        uid: n.uid.clone(),
        resource_version: n.resource_version.clone(),
        unschedulable,
        action_id: id.into(),
        cordoned_by: n.cordoned_by_guard.clone(),
    }
}

fn conflict(r: &ExecResult) -> bool {
    matches!(r, ExecResult::Error { reason, .. } if reason == "conflict")
}

#[tokio::test]
async fn a_node_snapshot_carries_the_cluster_counts() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    assert!(!n.unschedulable && n.ready && !n.control_plane);
    assert_eq!(n.schedulable_workers, 3);
    assert_eq!(n.cordoned_nodes, 0);
    assert!(facts(&c, "cp").await.expect("cp").control_plane);
    assert_eq!(facts(&c, "gone").await, None);
}

#[tokio::test]
async fn cordon_then_uncordon() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    let r = c.execute(&patch(&n, true, ID), &ExecCtx::default()).await;
    assert_eq!(r, ExecResult::Ok { attempts: 1 });
    let after = facts(&c, "w1").await.expect("w1");
    assert!(after.unschedulable);
    assert_eq!(after.cordoned_by_guard.as_deref(), Some(ID));
    assert_ne!(after.resource_version, n.resource_version);
    assert_eq!(after.guard_cordoned_nodes, 1);
    assert_eq!(after.schedulable_workers, 2);
    let r = c
        .execute(&patch(&after, false, ID2), &ExecCtx::default())
        .await;
    assert_eq!(r, ExecResult::Ok { attempts: 1 });
    let back = facts(&c, "w1").await.expect("w1");
    assert!(!back.unschedulable);
    assert_eq!(back.cordoned_by_guard, None);
    assert!(
        c.st()
            .node("w1")
            .is_some_and(|n| !n.annotations.contains_key(CORDON_ANNOTATION))
    );
}

#[tokio::test]
async fn a_stale_resource_version_is_retried_while_the_node_is_unchanged() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    c.st().touch_node("w1");
    let r = c.execute(&patch(&n, true, ID), &ExecCtx::default()).await;
    assert_eq!(r, ExecResult::Ok { attempts: 2 });
    assert!(facts(&c, "w1").await.expect("w1").unschedulable);
}

#[tokio::test]
async fn a_node_that_keeps_changing_ends_in_a_conflict_after_three_attempts() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    c.st().touch_node("w1");
    c.st().touch_on_patch("w1", 3);
    let r = c.execute(&patch(&n, true, ID), &ExecCtx::default()).await;
    assert!(conflict(&r), "{r:?}");
    assert!(matches!(r, ExecResult::Error { attempts: 3, .. }), "{r:?}");
    assert!(!facts(&c, "w1").await.expect("w1").unschedulable);
}

#[tokio::test]
async fn a_node_someone_else_changed_is_not_patched() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    c.st().set_unschedulable("w1", true, None);
    let r = c.execute(&patch(&n, true, ID), &ExecCtx::default()).await;
    assert!(conflict(&r), "{r:?}");
    assert!(matches!(r, ExecResult::Error { attempts: 1, .. }), "{r:?}");
    assert_eq!(facts(&c, "w1").await.expect("w1").cordoned_by_guard, None);

    let n = facts(&c, "w2").await.expect("w2");
    let uid = c.st().recreate_node("w2");
    assert_ne!(Some(uid), Some(n.uid.clone()));
    let r = c.execute(&patch(&n, true, ID), &ExecCtx::default()).await;
    assert!(conflict(&r), "{r:?}");
    // Another UID in a merge patch is answered 422 Invalid by the API server, as on kind.
    assert!(
        matches!(
            r,
            ExecResult::Error {
                http_status: Some(422),
                attempts: 1,
                ..
            }
        ),
        "{r:?}"
    );
}

#[tokio::test]
async fn a_dry_run_changes_nothing() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    let a = c.dry_run(&patch(&n, true, ID), &ExecCtx::default()).await;
    assert_eq!(a.http_status, Some(200));
    assert_eq!(facts(&c, "w1").await.expect("w1"), n);
}

#[tokio::test]
async fn an_interrupted_cordon_is_observed_by_its_annotation() {
    let c = cluster();
    let n = facts(&c, "w1").await.expect("w1");
    let m = patch(&n, true, ID);
    let v = c.observe_interrupted(&m).await.expect("observable");
    assert_eq!(v["annotation_matches"], json!(false));
    c.execute(&m, &ExecCtx::default()).await;
    let v = c.observe_interrupted(&m).await.expect("observable");
    assert_eq!(v["annotation_matches"], json!(true));
    assert_eq!(v["unschedulable"], json!(true));
}

#[tokio::test]
async fn node_samples_follow_scripted_conditions() {
    let c = cluster();
    c.st()
        .after_node_samples("w1", 1, HealthChange::NodeNotReady);
    let t = node_target("w1");
    let s1 = c.sample(&t).await.expect("sample").expect("present");
    assert_eq!(s1.node_ready, Some(true));
    let s2 = c.sample(&t).await.expect("sample").expect("present");
    assert_eq!(s2.node_ready, Some(false));
    assert_eq!(c.sample(&node_target("gone")).await, Ok(None));
}
