//! Restart and crash recovery (DESIGN.md section 11). A crash is simulated by copying the state
//! directory while the first Guard is inside a slow call, then starting a second Guard on the copy
//! with a fresh fake cluster: whatever the second Guard sends to its cluster is its own doing.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, Record, RecordType};
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::{ApprovalState, VerdictView};
use guard_kube::fake::{FakeOp, Fault, HealthChange};
use guard_server::api::GuardApi;
use serde_json::json;
use std::time::Duration;

/// Wait until the log holds a record of type `ty`, and return it.
async fn wait_record(h: &H, ty: RecordType) -> Record {
    let end = tokio::time::Instant::now() + Duration::from_secs(3);
    loop {
        if let Ok(c) = guard_audit::reader::read_log(&h.dir)
            && let Some(r) = c.records.into_iter().rev().find(|r| r.ty == ty)
        {
            return r;
        }
        assert!(tokio::time::Instant::now() < end, "no {ty:?} record");
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

fn detail_reason(r: &guard_core::resource::ActionResource, c: ReasonCode) -> String {
    r.reasons
        .iter()
        .find(|x| x.code == c)
        .and_then(|x| x.detail.as_ref())
        .and_then(|d| d.get("reason"))
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .to_string()
}

/// Stop and resume, so the anchor names a record (`stop_cleared`) before the scenario starts.
async fn anchor_something(h: &H) -> guard_audit::AnchorHead {
    h.engine.stop(&operator(), None).await.unwrap();
    h.engine.resume(&operator()).await.unwrap();
    h.head().expect("anchored")
}

#[tokio::test]
async fn a_restart_mid_approval_keeps_the_request_pending_and_it_executes_once() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);

    let h = h.restart().await;
    assert_eq!(h.engine.ready(), Ok(()));
    let again = h.get(&r.id).await;
    assert_status(&again, Status::PendingApproval);
    assert_eq!(again.action_hash, r.action_hash);
    assert_eq!(h.engine.pending().await.unwrap().len(), 1);

    let done = h.approve(&r.id).await.unwrap();
    assert_status(&done, Status::Executed);
    assert_eq!(h.executed(), 1);

    // A second restart replays the execution and does not repeat it.
    let h = h.restart().await;
    assert_status(&h.get(&r.id).await, Status::Executed);
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

#[tokio::test]
async fn a_start_without_a_result_becomes_indeterminate_and_is_never_retried() {
    let a = H::new().await;
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let req = a.req(&agent(), a.body(&agent(), "restart", "web", json!({})));
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&a, RecordType::ExecutionStarted).await;
    let id = started.action_id.clone().unwrap();

    let b = a.crash_copy(a.head(), sick_cluster(), Dur(0)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let r = b.get(&id).await;
    assert_status(&r, Status::Failed);
    assert!(
        has(&r, ReasonCode::ExecutionIndeterminate),
        "{:?}",
        codes(&r)
    );
    assert!(
        r.outcome.is_some(),
        "the watcher runs for an indeterminate result"
    );
    assert!(
        b.notes
            .kinds()
            .contains(&"alert:execution_indeterminate".to_string())
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0, "never retried");
    // The target stays held: a new restart does not run either.
    assert_ne!(b.restart_web().await.status, Status::Executed);
    assert_eq!(b.executed(), 0);
    b.verify().await;
}

#[tokio::test]
async fn a_window_that_passed_while_down_is_unknown() {
    let a = H::new().await;
    let r = a.restart_web().await;
    assert_status(&r, Status::Executed);
    let b = a.crash_copy(a.head(), sick_cluster(), Dur::mins(5)).await;
    let got = b
        .engine
        .wait_outcome(&r.id, Duration::from_secs(2))
        .await
        .unwrap();
    assert_eq!(verdict(&got), Some(VerdictView::Unknown));
    assert_eq!(b.executed(), 0);
}

#[tokio::test]
async fn an_open_window_is_watched_again() {
    let a = H::new().await;
    let r = a.restart_web().await;
    assert_status(&r, Status::Executed);
    let cluster = sick_cluster();
    cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let b = a.crash_copy(a.head(), cluster, Dur(0)).await;
    let got = b.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&got), Some(VerdictView::Improved), "{got:?}");
    assert_eq!(b.executed(), 0);
}

#[tokio::test]
async fn an_interrupted_evaluation_is_closed() {
    let a = H::new().await;
    a.cluster
        .st()
        .fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_millis(800)));
    let engine = a.engine.clone();
    let req = a.req(&agent(), a.body(&agent(), "restart", "web", json!({})));
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let rec = wait_record(&a, RecordType::RequestReceived).await;
    let b = a.crash_copy(a.head(), sick_cluster(), Dur(0)).await;
    let r = b.get(rec.action_id.as_deref().unwrap()).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(detail_reason(&r, ReasonCode::Interrupted), "restart");
    assert_eq!(b.executed(), 0);
}

#[tokio::test]
async fn an_auto_decision_without_a_start_is_never_committed_at_recovery() {
    let a = H::new().await;
    {
        let mut st = a.cluster.st();
        st.fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_millis(1)));
        st.fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_millis(800)));
    }
    let engine = a.engine.clone();
    let req = a.req(&agent(), a.body(&agent(), "restart", "web", json!({})));
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let rec = wait_record(&a, RecordType::Decision).await;
    let b = a.crash_copy(a.head(), sick_cluster(), Dur(0)).await;
    let r = b.get(rec.action_id.as_deref().unwrap()).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::Interrupted), "{:?}", codes(&r));
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
}

/// Approve, and copy the state while the commit is reading the cluster.
async fn crash_after_approval(later: Dur, head_before: bool) -> (H, H, String) {
    let a = H::on(rollback_cluster().await, POLICY).await;
    let head0 = anchor_something(&a).await;
    let r = a.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    a.cluster
        .st()
        .fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_millis(800)));
    let engine = a.engine.clone();
    let (id, hash) = (r.id.clone(), r.action_hash.clone());
    let _inflight =
        tokio::spawn(async move { engine.decide(&operator(), &id, true, &hash, None).await });
    wait_record(&a, RecordType::ApprovalDecided).await;
    let head = if head_before { Some(head0) } else { a.head() };
    let b = a.crash_copy(head, rollback_cluster().await, later).await;
    (a, b, r.id)
}

#[tokio::test]
async fn a_confirmed_approval_without_a_start_is_committed_once() {
    let (_a, b, id) = crash_after_approval(Dur(0), false).await;
    b.until("the recovery commit", Duration::from_secs(3), |h| {
        h.executed() == 1
    })
    .await;
    let r = b.get(&id).await;
    assert_status(&r, Status::Executed);
    let b = b.restart().await;
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 1, "committed once, not at every start");
    b.verify().await;
}

#[tokio::test]
async fn a_confirmed_approval_past_its_ttl_expires_at_recovery() {
    let (_a, b, id) = crash_after_approval(Dur::mins(2), false).await;
    let r = b.get(&id).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::ApprovalExpired), "{:?}", codes(&r));
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
}

#[tokio::test]
async fn an_unanchored_approval_is_void_and_the_request_is_pending_again() {
    let (_a, b, id) = crash_after_approval(Dur(0), true).await;
    let r = b.get(&id).await;
    assert_status(&r, Status::PendingApproval);
    assert_eq!(r.approval.as_ref().unwrap().state, ApprovalState::Pending);
    assert!(
        b.records().iter().any(|x| x.ty == RecordType::Unconfirmed),
        "an unconfirmed record names the void approval"
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
    let done = b.approve(&id).await.unwrap();
    assert_status(&done, Status::Executed);
    assert_eq!(b.executed(), 1);
    b.verify().await;
}

#[tokio::test]
async fn an_unanchored_start_is_closed_not_anchored() {
    let a = H::new().await;
    let head0 = anchor_something(&a).await;
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let req = a.req(&agent(), a.body(&agent(), "restart", "web", json!({})));
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&a, RecordType::ExecutionStarted).await;
    let b = a.crash_copy(Some(head0), sick_cluster(), Dur(0)).await;
    let r = b.get(started.action_id.as_deref().unwrap()).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(detail_reason(&r, ReasonCode::Interrupted), "not_anchored");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
}

#[tokio::test]
async fn an_unanchored_resume_leaves_stop_set() {
    let a = H::new().await;
    a.engine.stop(&operator(), None).await.unwrap();
    let head0 = a.head();
    a.engine.resume(&operator()).await.unwrap();
    let b = a.crash_copy(head0, sick_cluster(), Dur(0)).await;
    assert!(b.engine.status().await.stop);
    let r = b.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
}

#[tokio::test]
async fn a_damaged_log_starts_in_recovery_mode() {
    let a = H::new().await;
    a.restart_web().await;
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("state");
    copy_state(&a.dir, &dir);
    let file = guard_audit::reader::audit_files(&dir).unwrap()[0].clone();
    let text = std::fs::read_to_string(&file).unwrap();
    std::fs::write(&file, text.replacen("\"restart\"", "\"rollback\"", 1)).unwrap();
    let cluster = sick_cluster();
    cluster.st().now = a.now();
    let anchor = std::sync::Arc::new(guard_kube::fake::FakeAnchor::default());
    let notes = std::sync::Arc::new(Recorder::default());
    let b = start(&dir, POLICY, &cluster, &anchor, &notes).await;
    assert!(b.ready().is_err());
    let r = b
        .submit(
            a.req(&agent(), a.body(&agent(), "restart", "web", json!({}))),
            None,
        )
        .await;
    assert_eq!(r.err().map(|e| e.http_status()), Some(503));
    assert_eq!(cluster.st().executed.len(), 0);
}
