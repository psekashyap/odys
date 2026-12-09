//! The failure cases of DESIGN.md section 12.3 through the real engine on the fake cluster (Phase 2,
//! lane E). Each test names its row; the same rows run on kind in `tests/e2e/tests/lane_e.rs`.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::mutation::Mutation;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::{ActionResource, CompensationState, VerdictView};
use guard_kube::fake::{FakeCluster, HealthChange};
use guard_server::api::GuardApi;
use serde_json::json;
use std::sync::Arc;
use std::time::Duration;

/// `web` (sick) and a healthy `app` of 2 replicas.
fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    c
}

fn executed(h: &H) -> Vec<Mutation> {
    h.cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect()
}

fn compensation_of(r: &ActionResource) -> (CompensationState, Option<String>) {
    let c = &r.outcome.as_ref().expect("outcome").compensation;
    (c.state, c.action_id.clone())
}

async fn blocked_alert_and_event(h: &H) {
    h.until("the alert", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    h.until("the Kubernetes Event", Duration::from_secs(3), |h| {
        h.cluster
            .st()
            .events
            .iter()
            .any(|e| e.reason == "CompensationBlocked" && e.namespace == GUARD_NS)
    })
    .await;
}

/// Scale `app` from 2 to 3; from the first sample on its new pods cannot start.
async fn scale_into_a_broken_image(h: &H) -> ActionResource {
    {
        let mut st = h.cluster.st();
        st.after_samples(NS, "app", 1, HealthChange::CrashLooping);
        st.after_samples(NS, "app", 1, HealthChange::Stalled);
    }
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    r
}

#[tokio::test]
async fn row_restart_that_clears_a_crash_loop_is_improved() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    let r = h.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Improved), "{r:?}");
    assert_eq!(compensation_of(&r).0, CompensationState::None);
    assert_eq!(h.executed(), 1);
}

/// The rollout of the restart completes, the pods are ready, and then their containers crash and
/// come back between two samples: every sample shows a healthy Deployment, only the restart count
/// moved. That is not `improved`.
#[tokio::test]
async fn row_restart_whose_pods_come_up_and_then_restart_is_not_improved() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        for name in st.pods_of(NS, "web") {
            st.pod_mut(NS, &name).unwrap().problems.restarts += 1;
        }
    }
    let r = h.finish_window(&r.id, 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(compensation_of(&r).0, CompensationState::None);
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn row_restart_that_changes_nothing_is_no_change() {
    let h = H::new().await;
    let r = h.restart_web().await;
    // The rollout of the restart completes and the new pods crash-loop exactly as before.
    let n = h.samples(NS, "web");
    h.until("a sample", Duration::from_secs(3), |h| {
        h.samples(NS, "web") > n
    })
    .await;
    make_sick(&h.cluster, "web");
    let r = h.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::NoChange), "{r:?}");
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn row_scale_up_into_an_image_that_cannot_start_is_worsened_and_scaled_back() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the scale-back", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    assert!(
        matches!(executed(&h)[1], Mutation::Scale { from: 3, to: 2, .. }),
        "{:?}",
        executed(&h)
    );
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 2);
    let r = h.get(&r.id).await;
    assert_eq!(compensation_of(&r).0, CompensationState::Executed);
}

#[tokio::test]
async fn row_an_approved_rollback_to_a_broken_revision_is_worsened_and_rolled_forward() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    // Revision 2 is stalled but its pods run; revision 1 crash-loops once rolled back to.
    let before_hash = {
        let mut st = h.cluster.st();
        for p in st.pods.iter_mut() {
            p.problems = Default::default();
        }
        st.after_samples(NS, "web", 1, HealthChange::CrashLooping);
        st.after_samples(NS, "web", 1, HealthChange::Stalled);
        let d = st.deployment(NS, "web").unwrap().clone();
        guard_kube::model::owned_replicasets(&d, &st.replicasets)
            .into_iter()
            .find(|rs| rs.revision == d.revision)
            .and_then(|rs| rs.template_hash.clone())
            .unwrap()
    };
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let r = h.approve(&r.id).await.expect("approved");
    assert_status(&r, Status::Executed);
    let start = h.samples(NS, "web");
    h.until("samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= start + 3
    })
    .await;
    h.advance(Dur::secs(301));
    let r = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the roll-forward", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    match &executed(&h)[1] {
        Mutation::Rollback {
            to_template_hash, ..
        } => assert_eq!(*to_template_hash, before_hash),
        other => panic!("not a roll-forward: {other:?}"),
    }
    let r = h.get(&r.id).await;
    assert_eq!(compensation_of(&r).0, CompensationState::Executed);
}

#[tokio::test]
async fn row_a_target_deleted_during_the_window_is_unknown() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    let n = h.samples(NS, "app");
    h.until("a sample", Duration::from_secs(3), |h| {
        h.samples(NS, "app") > n
    })
    .await;
    h.cluster.st().deployments.retain(|d| d.name != "app");
    let r = h.finish_window_of(&r.id, "app", 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 1, "nothing to compensate");
}

#[tokio::test]
async fn row_stop_during_the_window_blocks_the_compensation_and_alerts() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    h.engine.stop(&operator(), None).await.unwrap();
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened));
    blocked_alert_and_event(&h).await;
    let r = h.get(&r.id).await;
    let (state, comp) = compensation_of(&r);
    assert_eq!(state, CompensationState::Blocked);
    let c = h.get(&comp.unwrap()).await;
    assert!(has(&c, ReasonCode::StopEngaged), "{:?}", codes(&c));
    assert_eq!(h.executed(), 1);
}

/// Someone else changes the replica count during the window: the samples no longer show what Guard
/// left, so the outcome is `unknown` (`replicas_changed`) and no compensation is started.
#[tokio::test]
async fn row_a_third_party_replica_change_during_the_window_is_unknown_and_not_compensated() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    let n = h.samples(NS, "app");
    h.until("a sample", Duration::from_secs(3), |h| {
        h.samples(NS, "app") > n
    })
    .await;
    // Someone else scales `app` to 5 during the window.
    h.cluster.st().deployment_mut(NS, "app").unwrap().replicas = 5;
    let r = h.finish_window_of(&r.id, "app", 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    let outcome = wait_record_of(&h, RecordType::Outcome, Some(&r.id)).await;
    assert_eq!(outcome.data["why"], "replicas_changed", "{}", outcome.data);
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(h.executed(), 1);
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 5);
    let r = h.get(&r.id).await;
    assert_eq!(compensation_of(&r).1, None, "{r:?}");
    assert!(
        !h.records()
            .iter()
            .any(|x| x.ty == RecordType::RequestReceived
                && x.data.get("compensates").is_some_and(|v| !v.is_null())),
        "a compensation was received"
    );
}

/// The replica count changes after the verdict, before the compensation's own snapshot: the pin on
/// what Guard left behind refuses the compensation with `target_changed`.
#[tokio::test]
async fn a_replica_change_between_the_verdict_and_the_compensation_blocks_it_as_target_changed() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    // The next snapshot is the compensation's: it takes long enough for the change below.
    h.cluster.st().fail_next(
        guard_kube::fake::FakeOp::Snapshot,
        guard_kube::fake::Fault::Slow(Duration::from_millis(400)),
    );
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.cluster.st().deployment_mut(NS, "app").unwrap().replicas = 5;
    blocked_alert_and_event(&h).await;
    let r = h.get(&r.id).await;
    let (state, comp) = compensation_of(&r);
    assert_eq!(state, CompensationState::Blocked);
    let c = h.get(&comp.unwrap()).await;
    assert_status(&c, Status::Blocked);
    assert!(has(&c, ReasonCode::TargetChanged), "{:?}", codes(&c));
    assert_eq!(h.executed(), 1);
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 5);
}

#[tokio::test]
async fn row_guard_killed_during_the_window_gives_a_verdict_and_never_a_second_action() {
    let a = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&a).await;
    let n = a.samples(NS, "app");
    a.until("a sample", Duration::from_secs(3), |h| {
        h.samples(NS, "app") > n
    })
    .await;
    wait_record_of(&a, RecordType::ExecutionResult, Some(&r.id)).await;
    // A Guard killed now, restarted ten seconds later over the cluster as it is.
    let now = cluster();
    {
        let mut st = now.st();
        let uid = a.cluster.st().deployment(NS, "app").unwrap().uid.clone();
        let generation = a.cluster.st().deployment(NS, "app").unwrap().generation;
        let d = st.deployment_mut(NS, "app").unwrap();
        d.uid = uid;
        d.replicas = 3;
        d.generation = generation;
        st.apply_health(NS, "app", HealthChange::CrashLooping);
        st.apply_health(NS, "app", HealthChange::Stalled);
    }
    let b = a.crash_copy(a.head(), now, Dur::secs(10)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let got = b.finish_window_of(&r.id, "app", 2).await;
    assert!(
        matches!(
            verdict(&got),
            Some(VerdictView::Worsened | VerdictView::Unknown)
        ),
        "{got:?}"
    );
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert!(
        !executed(&b)
            .iter()
            .any(|m| matches!(m, Mutation::Scale { from: 2, to: 3, .. })),
        "the scale is never sent again: {:?}",
        executed(&b)
    );
    assert!(b.executed() <= 1, "at most the scale-back");
    b.verify().await;
}
