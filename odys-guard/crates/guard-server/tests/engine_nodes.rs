//! Cordon and uncordon through the real engine on the fake cluster (Phase 2, lane D), behind
//! `experimental.cordon`: the approval, the pinned patch with Guard's annotation, the node blast
//! radius, the uncordon of a node Guard cordoned, outcome verification of a cordon and its uncordon
//! compensation, an interrupted patch, and a restart during the window.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::action::{Target, TargetKind};
use guard_core::mutation::{CORDON_ANNOTATION, Mutation};
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::{ActionResource, CompensationState, VerdictView};
use guard_kube::fake::{FakeCluster, FakeOp, Fault, HealthChange};
use guard_server::api::GuardApi;
use serde_json::{Value, json};
use std::sync::Arc;
use std::time::Duration;

/// The engine tests' policy with cordon switched on, one Guard cordon at a time, one schedulable
/// worker kept.
fn on() -> String {
    format!(
        "{POLICY}nodes:\n  max_cordoned: 1\n  min_schedulable: 1\nexperimental:\n  cordon: true\n"
    )
}

/// The usual sick `web`, a control-plane node `cp` and three workers.
fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    {
        let mut st = c.st();
        st.add_node("cp", true);
        for w in ["w1", "w2", "w3"] {
            st.add_node(w, false);
        }
    }
    c
}

fn body(h: &H, action: &str, node: &str) -> Value {
    let mut b = h.body(&agent(), action, node, json!({}));
    b["target"] = json!({"kind": "Node", "name": node});
    b
}

async fn submit(h: &H, action: &str, node: &str) -> ActionResource {
    let r = h.req(&agent(), body(h, action, node));
    h.engine.submit(r, None).await.expect("submit").resource
}

fn node_samples(h: &H, node: &str) -> u32 {
    let key = Target {
        namespace: None,
        kind: TargetKind::Node,
        name: node.into(),
    }
    .key()
    .0;
    h.cluster.st().samples.get(&key).copied().unwrap_or(0)
}

/// Let the watcher take `n` more samples of the node, then end the window (two minutes for a cordon
/// and an uncordon).
async fn finish(h: &H, id: &str, node: &str, n: u32) -> ActionResource {
    let start = node_samples(h, node);
    h.until("samples", Duration::from_secs(3), |h| {
        node_samples(h, node) >= start + n
    })
    .await;
    h.advance(Dur::secs(121));
    h.engine
        .wait_outcome(id, Duration::from_secs(3))
        .await
        .expect("resource")
}

fn unschedulable(h: &H, node: &str) -> bool {
    h.cluster.st().node(node).unwrap().unschedulable
}

fn annotation(h: &H, node: &str) -> Option<String> {
    h.cluster
        .st()
        .node(node)
        .unwrap()
        .annotations
        .get(CORDON_ANNOTATION)
        .cloned()
}

fn executed(h: &H) -> Vec<Mutation> {
    h.cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect()
}

/// Cordon `w1` with an operator's approval; returns the action.
async fn cordon_w1(h: &H) -> ActionResource {
    let r = submit(h, "cordon", "w1").await;
    assert_status(&r, Status::PendingApproval);
    assert_eq!(h.executed(), 0);
    let r = h.approve(&r.id).await.expect("approved");
    assert_status(&r, Status::Executed);
    r
}

#[tokio::test]
async fn the_switch_off_refuses_cordon_and_uncordon() {
    let h = H::on(cluster(), POLICY).await;
    for action in ["cordon", "uncordon"] {
        let r = submit(&h, action, "w1").await;
        assert_status(&r, Status::Denied);
        assert!(has(&r, ReasonCode::ActionNotPermitted), "{:?}", codes(&r));
    }
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn an_approved_cordon_marks_the_node_with_its_id() {
    let h = H::on(cluster(), &on()).await;
    let r = cordon_w1(&h).await;
    assert!(unschedulable(&h, "w1"));
    assert_eq!(annotation(&h, "w1").as_deref(), Some(r.id.as_str()));
    let muts = executed(&h);
    assert!(
        matches!(&muts[0], Mutation::SetUnschedulable { unschedulable: true, action_id, .. } if *action_id == r.id),
        "{muts:?}"
    );
    h.verify().await;
}

#[tokio::test]
async fn guard_uncordons_a_node_it_cordoned_without_approval() {
    let h = H::on(cluster(), &on()).await;
    let c = cordon_w1(&h).await;
    let c = finish(&h, &c.id, "w1", 2).await;
    assert_eq!(verdict(&c), Some(VerdictView::NoChange), "{c:?}");
    let r = submit(&h, "uncordon", "w1").await;
    assert_status(&r, Status::Executed);
    assert!(!unschedulable(&h, "w1"));
    assert_eq!(annotation(&h, "w1"), None);
}

#[tokio::test]
async fn a_node_someone_else_cordoned_needs_approval_to_uncordon() {
    let h = H::on(cluster(), &on()).await;
    h.cluster.st().set_unschedulable("w2", true, None);
    let r = submit(&h, "uncordon", "w2").await;
    assert_status(&r, Status::PendingApproval);
    assert_eq!(h.executed(), 0);
    let r = h.approve(&r.id).await.expect("approved");
    assert_status(&r, Status::Executed);
    assert!(!unschedulable(&h, "w2"));
}

#[tokio::test]
async fn the_control_plane_and_the_blast_radius_are_refused() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, "cordon", "cp").await;
    assert_status(&r, Status::Denied);
    assert!(has(&r, ReasonCode::ControlPlaneNode), "{:?}", codes(&r));

    cordon_w1(&h).await;
    // A second Guard cordon would exceed nodes.max_cordoned.
    let r = submit(&h, "cordon", "w2").await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BlastRadiusExceeded), "{:?}", codes(&r));
    // An already cordoned node.
    let r = submit(&h, "cordon", "w1").await;
    assert!(
        has(&r, ReasonCode::AlreadyInDesiredState) || has(&r, ReasonCode::TargetBusy),
        "{:?}",
        codes(&r)
    );
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn an_approval_does_not_carry_over_to_a_node_changed_meanwhile() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, "cordon", "w1").await;
    assert_status(&r, Status::PendingApproval);
    // Someone cordons it by hand before the operator approves.
    h.cluster.st().set_unschedulable("w1", true, None);
    let r = h.approve(&r.id).await.expect("decided");
    assert_ne!(r.status, Status::Executed, "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    assert_eq!(annotation(&h, "w1"), None);
}

#[tokio::test]
async fn a_worsened_cordon_is_uncordoned_once() {
    let h = H::on(cluster(), &on()).await;
    h.cluster
        .st()
        .after_node_samples("w1", 1, HealthChange::NodeNotReady);
    let c = cordon_w1(&h).await;
    let c = finish(&h, &c.id, "w1", 3).await;
    assert_eq!(verdict(&c), Some(VerdictView::Worsened), "{c:?}");
    h.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    let muts = executed(&h);
    assert!(
        matches!(
            &muts[1],
            Mutation::SetUnschedulable {
                unschedulable: false,
                ..
            }
        ),
        "{muts:?}"
    );
    assert!(!unschedulable(&h, "w1"));
    assert_eq!(annotation(&h, "w1"), None);
    let o = h.get(&c.id).await;
    let comp = o.outcome.as_ref().unwrap().compensation.clone();
    assert_eq!(comp.state, CompensationState::Executed);
    let u = h.get(comp.action_id.as_deref().unwrap()).await;
    assert_eq!(u.compensates.as_deref(), Some(c.id.as_str()));

    // The uncordon is never compensated, whatever its verdict.
    let u = finish(&h, &u.id, "w1", 2).await;
    assert!(verdict(&u).is_some());
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 2);
    h.verify().await;
}

#[tokio::test]
async fn a_worsened_cordon_someone_else_took_over_is_not_uncordoned() {
    let h = H::on(cluster(), &on()).await;
    h.cluster
        .st()
        .after_node_samples("w1", 1, HealthChange::NodeNotReady);
    let c = cordon_w1(&h).await;
    // An operator re-marks the node as their own cordon during the window.
    let n = node_samples(&h, "w1");
    h.until("a sample", Duration::from_secs(3), |h| {
        node_samples(h, "w1") > n
    })
    .await;
    if let Some(node) = h.cluster.st().node_mut("w1") {
        node.annotations
            .insert(CORDON_ANNOTATION.into(), "maintenance".into());
    }
    let c = finish(&h, &c.id, "w1", 2).await;
    assert_eq!(verdict(&c), Some(VerdictView::Worsened), "{c:?}");
    h.until("the alert", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    let o = h.get(&c.id).await;
    let comp = o.outcome.as_ref().unwrap().compensation.clone();
    assert_eq!(comp.state, CompensationState::Blocked);
    let u = h.get(comp.action_id.as_deref().unwrap()).await;
    assert!(has(&u, ReasonCode::TargetChanged), "{:?}", codes(&u));
    assert_eq!(h.executed(), 1);
    assert!(unschedulable(&h, "w1"));
    h.until("a Kubernetes Event", Duration::from_secs(3), |h| {
        h.cluster
            .st()
            .events
            .iter()
            .any(|e| e.reason == "CompensationBlocked" && e.namespace == GUARD_NS)
    })
    .await;
}

#[tokio::test]
async fn a_stale_resource_version_is_retried_and_counted() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, "cordon", "w1").await;
    // A status update moves the resourceVersion after the commit read, before the write.
    h.cluster.st().touch_on_patch("w1", 1);
    let r = h.approve(&r.id).await.expect("approved");
    assert_status(&r, Status::Executed);
    let result = h
        .records()
        .into_iter()
        .rev()
        .find(|x| x.ty == RecordType::ExecutionResult && x.action_id.as_deref() == Some(&r.id))
        .unwrap();
    assert_eq!(result.data["attempts"], json!(2), "{}", result.data);
}

#[tokio::test]
async fn an_interrupted_cordon_is_observed_not_retried() {
    let a = H::on(cluster(), &on()).await;
    let r = submit(&a, "cordon", "w1").await;
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let hash = r.action_hash.clone();
    let id = r.id.clone();
    let _inflight =
        tokio::spawn(async move { engine.decide(&operator(), &id, true, &hash, None).await });
    wait_record(&a, RecordType::ExecutionStarted).await;

    // The cluster as it is after the write landed: w1 cordoned with this action's id.
    let landed = cluster();
    {
        let (uid, rv) = {
            let st = a.cluster.st();
            let n = st.node("w1").unwrap();
            (n.uid.clone(), n.resource_version)
        };
        let mut st = landed.st();
        st.guard_set_unschedulable("w1", true, &r.id);
        let n = st.node_mut("w1").unwrap();
        n.uid = uid;
        n.resource_version = rv + 1;
    }
    let b = a.crash_copy(a.head(), landed, Dur(0)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let got = b.get(&r.id).await;
    assert_status(&got, Status::Failed);
    assert!(
        has(&got, ReasonCode::ExecutionIndeterminate),
        "{:?}",
        codes(&got)
    );
    let result = b
        .records()
        .into_iter()
        .rev()
        .find(|x| x.ty == RecordType::ExecutionResult && x.action_id.as_deref() == Some(&r.id))
        .unwrap();
    let seen = &result.data["observed"];
    assert_eq!(seen["uid_matches"], json!(true), "{seen}");
    assert_eq!(seen["annotation_matches"], json!(true), "{seen}");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0, "never retried");
    b.verify().await;
}

#[tokio::test]
async fn a_restart_during_the_window_never_cordons_again() {
    let h = H::on(cluster(), &on()).await;
    let c = cordon_w1(&h).await;
    let h = h.restart().await;
    let c = finish(&h, &c.id, "w1", 2).await;
    assert!(
        verdict(&c).is_some_and(|v| v != VerdictView::Pending),
        "{c:?}"
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 1, "one cordon, across the restart");
    h.verify().await;
}

/// `kubectl uncordon` then `kubectl cordon` on a node Guard once cordoned: the old annotation stays,
/// but the cordon now in place is a human's. Its uncordon needs an approval, and it does not count
/// against `nodes.max_cordoned` (a cordon of another worker is not blocked by it).
#[tokio::test]
async fn a_human_cordon_under_an_old_guard_annotation_is_not_guards() {
    let h = H::on(cluster(), &on()).await;
    let c = cordon_w1(&h).await;
    let c = finish(&h, &c.id, "w1", 2).await;
    assert_eq!(verdict(&c), Some(VerdictView::NoChange), "{c:?}");
    {
        let mut st = h.cluster.st();
        st.kubectl_set_unschedulable("w1", false);
        st.kubectl_set_unschedulable("w1", true);
    }
    assert_eq!(annotation(&h, "w1").as_deref(), Some(c.id.as_str()));

    let r = submit(&h, "uncordon", "w1").await;
    assert_status(&r, Status::PendingApproval);
    assert!(
        r.reasons
            .iter()
            .any(|x| x.detail.as_ref().and_then(|d| d.get("why"))
                == Some(&json!("only_guard_cordoned"))),
        "{:?}",
        r.reasons
    );
    assert!(unschedulable(&h, "w1"));
    let r = submit(&h, "cordon", "w2").await;
    assert_status(&r, Status::PendingApproval);
    assert!(!has(&r, ReasonCode::BlastRadiusExceeded), "{:?}", codes(&r));
    assert_eq!(h.executed(), 1);
}

/// The same hand-over inside a worsened cordon's window: the uncordon compensation does not lift the
/// human's cordon; it is blocked with `target_changed` and the alert fires.
#[tokio::test]
async fn a_worsened_cordon_a_human_re_cordoned_is_not_uncordoned() {
    let h = H::on(cluster(), &on()).await;
    h.cluster
        .st()
        .after_node_samples("w1", 1, HealthChange::NodeNotReady);
    let c = cordon_w1(&h).await;
    let n = node_samples(&h, "w1");
    h.until("a sample", Duration::from_secs(3), |h| {
        node_samples(h, "w1") > n
    })
    .await;
    {
        let mut st = h.cluster.st();
        st.kubectl_set_unschedulable("w1", false);
        st.kubectl_set_unschedulable("w1", true);
    }
    let c = finish(&h, &c.id, "w1", 2).await;
    assert_eq!(verdict(&c), Some(VerdictView::Worsened), "{c:?}");
    h.until("the alert", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    let o = h.get(&c.id).await;
    let comp = o.outcome.as_ref().unwrap().compensation.clone();
    assert_eq!(comp.state, CompensationState::Blocked);
    let u = h.get(comp.action_id.as_deref().unwrap()).await;
    assert!(has(&u, ReasonCode::TargetChanged), "{:?}", codes(&u));
    assert_eq!(h.executed(), 1);
    assert!(unschedulable(&h, "w1"));
}

/// `nodes.min_schedulable` counts only workers where general workloads can land: with w2 and w3
/// tainted `NoSchedule`, a cordon of w1 would leave none and is blocked.
#[tokio::test]
async fn tainted_workers_do_not_count_as_schedulable() {
    let h = H::on(cluster(), &on()).await;
    for w in ["w2", "w3"] {
        if let Some(n) = h.cluster.st().node_mut(w) {
            n.taints = vec![("dedicated".into(), "NoSchedule".into())];
        }
    }
    let r = submit(&h, "cordon", "w1").await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BlastRadiusExceeded), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
}

/// Two cordons approved at the same time with `nodes.max_cordoned: 1`: the engine commits one at a
/// time and re-reads the node counts at each commit, so exactly one node is cordoned.
#[tokio::test]
async fn two_cordons_approved_together_cordon_one_node() {
    let h = H::on(cluster(), &on()).await;
    let a = submit(&h, "cordon", "w1").await;
    let b = submit(&h, "cordon", "w2").await;
    assert_status(&a, Status::PendingApproval);
    assert_status(&b, Status::PendingApproval);
    let (ra, rb) = tokio::join!(h.approve(&a.id), h.approve(&b.id));
    let (ra, rb) = (ra.expect("decided"), rb.expect("decided"));
    let done: Vec<&ActionResource> = [&ra, &rb]
        .into_iter()
        .filter(|r| r.status == Status::Executed)
        .collect();
    assert_eq!(done.len(), 1, "{:?} {:?}", ra.status, rb.status);
    let other = if ra.status == Status::Executed {
        &rb
    } else {
        &ra
    };
    assert_status(other, Status::Blocked);
    assert!(
        has(other, ReasonCode::BlastRadiusExceeded),
        "{:?}",
        codes(other)
    );
    assert_eq!(h.executed(), 1);
    assert_eq!(
        ["w1", "w2"].iter().filter(|n| unschedulable(&h, n)).count(),
        1
    );
}

/// STOP blocks a cordon at submit, and an approved cordon at its commit.
#[tokio::test]
async fn stop_blocks_a_cordon_at_submit_and_at_commit() {
    let h = H::on(cluster(), &on()).await;
    let pending = submit(&h, "cordon", "w1").await;
    assert_status(&pending, Status::PendingApproval);
    h.cluster.st().stop_configmaps.insert("guard-stop".into());
    let r = submit(&h, "cordon", "w2").await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    let r = h.approve(&pending.id).await.expect("decided");
    assert_ne!(r.status, Status::Executed, "{:?}", codes(&r));
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    assert!(!unschedulable(&h, "w1"));
}

/// A node list that fails gives no counts to judge the blast radius by: `precondition_unknown`, and
/// nothing is sent.
#[tokio::test]
async fn a_failing_node_list_is_precondition_unknown() {
    let h = H::on(cluster(), &on()).await;
    h.cluster
        .st()
        .fail_next(FakeOp::Snapshot, Fault::Status(500));
    let r = submit(&h, "cordon", "w1").await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::PreconditionUnknown), "{:?}", codes(&r));

    // The same at the commit of an approved cordon.
    let r = submit(&h, "cordon", "w1").await;
    assert_status(&r, Status::PendingApproval);
    h.cluster
        .st()
        .fail_next(FakeOp::Snapshot, Fault::Status(500));
    let r = h.approve(&r.id).await.expect("decided");
    assert_ne!(r.status, Status::Executed, "{:?}", codes(&r));
    assert!(has(&r, ReasonCode::PreconditionUnknown), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
}
