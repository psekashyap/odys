//! Outcome verification and compensation (DESIGN.md section 10): a worsened scale is scaled back once,
//! linked to the original; a compensation is never compensated; after a restart a worsened outcome
//! starts a compensation only on a verdict judged again from live state.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::RecordType;
use guard_core::mutation::Mutation;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::{CompensationState, VerdictView};
use guard_kube::fake::{FakeCluster, HealthChange};
use guard_server::api::GuardApi;
use serde_json::json;
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

/// `web` (sick) and a healthy `app` of 2 replicas.
fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    c
}

/// Scale `app` from 2 to 3; its rollout stalls after the first sample.
async fn worsened_scale(h: &H) -> (String, String) {
    h.cluster
        .st()
        .after_samples(NS, "app", 1, HealthChange::Stalled);
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    let comp = h
        .engine
        .wait_outcome(&r.id, Duration::from_millis(1))
        .await
        .unwrap();
    let id = comp
        .outcome
        .as_ref()
        .and_then(|o| o.compensation.action_id.clone())
        .expect("a compensation is linked");
    (r.id, id)
}

#[tokio::test]
async fn a_worsened_scale_is_scaled_back_once_and_the_compensation_is_never_compensated() {
    let h = H::on(cluster(), POLICY).await;
    let (orig, comp) = worsened_scale(&h).await;
    h.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    let muts: Vec<Mutation> = h
        .cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect();
    assert!(
        matches!(muts[1], Mutation::Scale { from: 3, to: 2, .. }),
        "{:?}",
        muts[1]
    );
    let c = h.get(&comp).await;
    assert_status(&c, Status::Executed);
    assert_eq!(c.compensates.as_deref(), Some(orig.as_str()));
    assert_eq!(c.requester.id, "guard:compensation");
    let o = h.get(&orig).await;
    assert_eq!(
        o.outcome.as_ref().unwrap().compensation.state,
        CompensationState::Executed
    );
    assert!(h.notes.kinds().contains(&"outcome_worsened".to_string()));
    assert!(
        h.notes
            .kinds()
            .contains(&"compensation_executed".to_string())
    );
    // The requester of the original sees the compensation.
    assert!(h.engine.get(&agent(), &comp, None).await.is_ok());

    // The compensation makes things worse too: its pods crash-loop, and the rollout stays stalled.
    let n = h.samples(NS, "app");
    {
        let mut st = h.cluster.st();
        st.after_samples(NS, "app", n + 1, HealthChange::CrashLooping);
        st.after_samples(NS, "app", n + 1, HealthChange::Stalled);
    }
    let c = h.finish_window_of(&comp, "app", 4).await;
    assert_eq!(verdict(&c), Some(VerdictView::Worsened), "{c:?}");
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(h.executed(), 2, "a compensation is never compensated");
    assert_eq!(
        h.records()
            .iter()
            .filter(|r| r.ty == RecordType::RequestReceived
                && r.data.get("compensates").is_some_and(|v| !v.is_null()))
            .count(),
        1
    );
    h.verify().await;
}

#[tokio::test]
async fn a_compensation_refused_by_stop_is_blocked_and_alerts() {
    let h = H::on(cluster(), POLICY).await;
    h.cluster
        .st()
        .after_samples(NS, "app", 1, HealthChange::Stalled);
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    h.engine.stop(&operator(), None).await.unwrap();
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened));
    h.until("the compensation is refused", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    let o = h.get(&r.id).await;
    let comp = o.outcome.as_ref().unwrap().compensation.clone();
    assert_eq!(comp.state, CompensationState::Blocked);
    let c = h.get(comp.action_id.as_deref().unwrap()).await;
    assert_status(&c, Status::Blocked);
    assert!(has(&c, ReasonCode::StopEngaged), "{:?}", codes(&c));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn with_compensate_off_a_worsened_outcome_only_alerts() {
    let policy = POLICY.replace(
        "outcome:\n  window: 30s\n",
        "outcome:\n  window: 30s\n  compensate: off\n",
    );
    let h = H::on(cluster(), &policy).await;
    h.cluster
        .st()
        .after_samples(NS, "app", 1, HealthChange::Stalled);
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened));
    assert_eq!(
        r.outcome.as_ref().unwrap().compensation.state,
        CompensationState::NotAvailable
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 1);
}

/// Keep only the records up to `seq` (a Guard that died right after writing it).
fn cut_after(dir: &Path, seq: u64) {
    for f in guard_audit::reader::audit_files(dir).unwrap() {
        let text = std::fs::read_to_string(&f).unwrap();
        let kept: Vec<&str> = text
            .lines()
            .filter(|l| {
                let v: serde_json::Value = serde_json::from_str(l).unwrap();
                v["seq"].as_u64().unwrap() <= seq
            })
            .collect();
        let mut out = kept.join("\n");
        if !out.is_empty() {
            out.push('\n');
        }
        std::fs::write(&f, out).unwrap();
    }
}

/// A Guard that died between a worsened outcome and its compensation, restarted over `after`.
async fn died_before_compensating(after: Arc<FakeCluster>) -> (H, String) {
    let a = H::on(cluster(), POLICY).await;
    let (orig, _) = worsened_scale(&a).await;
    a.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    let outcome = wait_record_of(&a, RecordType::Outcome, Some(&orig)).await;
    let tmp = Arc::new(tempfile::tempdir().unwrap());
    let dir = tmp.path().join("state");
    copy_state(&a.dir, &dir);
    cut_after(&dir, outcome.seq);
    after.st().now = a.now();
    let anchor = Arc::new(guard_kube::fake::FakeAnchor::default());
    *anchor.head.lock().unwrap() = a
        .records()
        .into_iter()
        .filter(|r| r.seq <= outcome.seq && r.ty.is_anchored())
        .map(|r| r.head())
        .next_back();
    let notes = Arc::new(Recorder::default());
    let engine = start(&dir, POLICY, &after, &anchor, &notes).await;
    let b = H {
        tmp,
        dir,
        cluster: after,
        anchor,
        notes,
        policy_yaml: POLICY.into(),
        engine,
    };
    (b, orig)
}

/// `app` scaled to 3 by the first Guard, its rollout stalled.
fn still_worse() -> Arc<FakeCluster> {
    let c = cluster();
    {
        let mut st = c.st();
        st.deployment_mut(NS, "app").unwrap().replicas = 3;
        st.apply_health(NS, "app", HealthChange::Stalled);
    }
    c
}

#[tokio::test]
async fn after_a_restart_a_worsened_outcome_is_judged_again_and_compensated_once() {
    let (b, orig) = died_before_compensating(still_worse()).await;
    b.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 1
    })
    .await;
    assert!(matches!(
        b.cluster.st().executed[0].0,
        Mutation::Scale { from: 3, to: 2, .. }
    ));
    let o = b.get(&orig).await;
    assert_eq!(
        o.outcome.as_ref().unwrap().compensation.state,
        CompensationState::Executed
    );
    let b = b.restart().await;
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(b.executed(), 1);
}

#[tokio::test]
async fn after_a_restart_a_worsened_outcome_that_recovered_is_not_compensated() {
    let recovered = still_worse();
    recovered
        .st()
        .apply_health(NS, "app", HealthChange::Healthy);
    let (b, _orig) = died_before_compensating(recovered).await;
    b.until("the alert", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    assert_eq!(b.executed(), 0);
}

/// The re-judgement uses the same rule as the watcher: a replica count that is not the one Guard
/// set cannot be attributed to Guard's scale. Here someone set `app` to 5 while Guard was down. The
/// verdict judged again is `unknown`, so no compensation is even received.
#[tokio::test]
async fn after_a_restart_a_replica_count_changed_by_someone_else_is_not_compensated() {
    let changed = still_worse();
    changed.st().deployment_mut(NS, "app").unwrap().replicas = 5;
    let (b, orig) = died_before_compensating(changed).await;
    b.until("the alert", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
    assert_eq!(b.cluster.st().deployment(NS, "app").unwrap().replicas, 5);
    assert!(
        !b.records()
            .iter()
            .any(|r| r.ty == RecordType::RequestReceived
                && r.data.get("compensates").is_some_and(|v| !v.is_null())),
        "a compensation was received"
    );
    let o = b.get(&orig).await;
    assert_eq!(o.outcome.as_ref().unwrap().compensation.action_id, None);
}

#[tokio::test]
async fn one_failed_sample_does_not_suppress_the_compensation() {
    let h = H::on(cluster(), POLICY).await;
    h.cluster.st().fail_next(
        guard_kube::fake::FakeOp::Sample,
        guard_kube::fake::Fault::Timeout,
    );
    let (_orig, comp) = worsened_scale(&h).await;
    h.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    assert_status(&h.get(&comp).await, Status::Executed);
}
