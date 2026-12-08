//! The anchor (DESIGN.md section 7): a grant whose anchor write fails grants nothing, a restriction
//! stands; and STOP during a slow execution (section 4: STOP is not queued behind the action lock, and
//! the next commit sees it).
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::RecordType;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::ApprovalState;
use guard_kube::fake::{FakeOp, Fault};
use guard_server::api::{ApiError, GuardApi};
use serde_json::json;
use std::time::{Duration, Instant};

fn fail_anchor(h: &H, on: bool) {
    *h.anchor.fail_writes.lock().unwrap() = on;
}

fn refused_code<T: std::fmt::Debug>(r: Result<T, ApiError>) -> String {
    match r {
        Err(ApiError::Refused { code, .. }) => code,
        other => panic!("expected a refusal, got {other:?}"),
    }
}

#[tokio::test]
async fn an_approval_whose_anchor_write_fails_grants_nothing() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    fail_anchor(&h, true);
    assert_eq!(refused_code(h.approve(&r.id).await), "anchor_unavailable");
    let still = h.get(&r.id).await;
    assert_status(&still, Status::PendingApproval);
    assert_eq!(
        still.approval.as_ref().unwrap().state,
        ApprovalState::Pending
    );
    assert_eq!(h.executed(), 0);
    let types = h.records_of(&r.id);
    let decided = h
        .records()
        .into_iter()
        .find(|x| x.ty == RecordType::ApprovalDecided)
        .unwrap();
    let unconfirmed = h
        .records()
        .into_iter()
        .find(|x| x.ty == RecordType::Unconfirmed)
        .expect("an unconfirmed record voids the grant");
    assert_eq!(unconfirmed.seq, decided.seq + 1, "{types:?}");
    assert!(
        h.notes
            .kinds()
            .contains(&"alert:anchor_write_failing".to_string())
    );

    // Once the anchor works the request can be approved again, and runs once.
    fail_anchor(&h, false);
    let done = h.approve(&r.id).await.unwrap();
    assert_status(&done, Status::Executed);
    assert_eq!(h.executed(), 1);
    h.verify().await;

    // And the void approval stays void across a restart.
    let h = h.restart().await;
    assert_status(&h.get(&r.id).await, Status::Executed);
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_start_whose_anchor_write_fails_sends_nothing() {
    let h = H::new().await;
    fail_anchor(&h, true);
    let r = h.restart_web().await;
    assert_status(&r, Status::Failed);
    assert!(has(&r, ReasonCode::ExecutionError), "{:?}", codes(&r));
    assert_eq!(
        detail_reason(&r, ReasonCode::ExecutionError),
        "anchor_unavailable"
    );
    assert_eq!(h.executed(), 0);
    assert!(r.outcome.is_none(), "nothing was sent, nothing to watch");
    // The debit and the cooldown stand: the target is not restarted at once on a working anchor.
    fail_anchor(&h, false);
    let again = h.restart_web().await;
    assert_status(&again, Status::Blocked);
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn restrictions_stand_and_grants_fail_when_the_anchor_fails() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    fail_anchor(&h, true);
    // A denial stands.
    let d = h
        .engine
        .decide(&operator(), &r.id, false, "", None)
        .await
        .unwrap();
    assert_status(&d, Status::Denied);
    // STOP takes effect at once.
    assert!(h.engine.stop(&operator(), None).await.unwrap().stop);
    // Resume fails and STOP stays.
    assert_eq!(
        refused_code(h.engine.resume(&operator()).await),
        "anchor_unavailable"
    );
    assert!(h.engine.status().await.stop);
    // A freeze stands; unfreeze fails and the freeze stays.
    h.engine
        .freeze(&operator(), guard_audit::Dur::hours(1), None)
        .await
        .unwrap();
    assert_eq!(
        refused_code(h.engine.unfreeze(&operator()).await),
        "anchor_unavailable"
    );
    assert!(h.engine.status().await.freeze_until.is_some());
    // With the anchor back, resume works.
    fail_anchor(&h, false);
    assert!(!h.engine.resume(&operator()).await.unwrap().stop);
    let h = h.restart().await;
    assert!(!h.engine.status().await.stop);
    assert!(h.engine.status().await.freeze_until.is_some());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn stop_during_a_slow_execution_waits_for_it_and_goes_ahead_of_queued_commits() {
    let h = H::new().await;
    h.cluster.st().add_deployment(NS, "api", 2);
    make_sick(&h.cluster, "api");
    h.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_millis(1500)));

    let engine = h.engine.clone();
    let req = h.req(&agent(), h.body(&agent(), "restart", "web", json!({})));
    let slow = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&h, RecordType::ExecutionStarted).await;

    // A second restart passes evaluation and waits for the action lock.
    let engine = h.engine.clone();
    let req = h.req(&agent(), h.body(&agent(), "restart", "api", json!({})));
    let queued = tokio::spawn(async move { engine.submit(req, None).await });
    let api_decision = {
        let end = Instant::now() + Duration::from_secs(3);
        loop {
            let found = h
                .records()
                .into_iter()
                .find(|r| r.ty == RecordType::Decision && r.action_id != started.action_id);
            if let Some(r) = found {
                break r;
            }
            assert!(Instant::now() < end, "the second request was not evaluated");
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    };
    assert_eq!(
        api_decision.data["decision"], "allow",
        "{:?}",
        api_decision.data
    );

    // STOP waits for the mutation in flight (DESIGN.md section 4), and goes in ahead of the
    // queued commit.
    let st = tokio::time::timeout(Duration::from_secs(10), h.engine.stop(&operator(), None))
        .await
        .expect("STOP waits only for the mutation in flight")
        .unwrap();
    assert!(st.stop);
    assert!(
        slow.is_finished()
            || h.records()
                .iter()
                .any(|r| r.ty == RecordType::ExecutionResult)
    );
    let recs = h.records();
    let result_seq = recs
        .iter()
        .find(|r| r.ty == RecordType::ExecutionResult && r.action_id == started.action_id)
        .expect("the result of the mutation in flight is recorded before STOP returns")
        .seq;
    let stop_seq = recs
        .iter()
        .find(|r| r.ty == RecordType::StopSet)
        .unwrap()
        .seq;
    assert!(
        stop_seq > result_seq,
        "STOP never falls between a check and its mutation"
    );
    // The request already sent is not recalled.
    let first = slow.await.unwrap().unwrap().resource;
    assert_status(&first, Status::Executed);
    // The queued commit sees STOP.
    let second = queued.await.unwrap().unwrap().resource;
    assert_status(&second, Status::Blocked);
    assert!(
        has(&second, ReasonCode::StopEngaged),
        "{:?}",
        codes(&second)
    );
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

#[tokio::test]
async fn a_stop_whose_anchor_write_failed_is_anchored_once_the_anchor_works() {
    let h = H::new().await;
    fail_anchor(&h, true);
    h.engine.stop(&operator(), None).await.unwrap();
    let stop = wait_record(&h, RecordType::StopSet).await;
    assert!(h.head().is_none_or(|a| a.seq < stop.seq));
    fail_anchor(&h, false);
    // Guard repeats the write by itself, with no other anchored record in between.
    h.until("the anchor reaches stop_set", Duration::from_secs(2), |h| {
        h.head().is_some_and(|a| a.seq >= stop.seq)
    })
    .await;
    h.verify().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn a_client_that_disconnects_mid_execution_does_not_strand_the_action() {
    let h = H::new().await;
    h.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_millis(800)));
    let engine = h.engine.clone();
    let req = h.req(&agent(), h.body(&agent(), "restart", "web", json!({})));
    let call = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&h, RecordType::ExecutionStarted).await;
    // The HTTP handler's future is dropped when the client goes away.
    call.abort();
    let result = wait_record_of(
        &h,
        RecordType::ExecutionResult,
        started.action_id.as_deref(),
    )
    .await;
    assert_eq!(result.action_id, started.action_id);
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

#[tokio::test]
async fn the_audit_head_is_published_and_the_publication_recorded() {
    let h = H::new().await;
    let rec = wait_record(&h, RecordType::Anchor).await;
    let head = &rec.data["head"];
    let seq = head["seq"].as_u64().unwrap();
    assert!(seq < rec.seq, "the anchor record notes an earlier head");
    let noted = h.records().into_iter().find(|r| r.seq == seq).unwrap();
    assert_eq!(head["hash"].as_str(), Some(noted.hash.as_str()));
    h.until("anchor_published", Duration::from_secs(3), |h| {
        h.notes.kinds().contains(&"anchor_published".to_string())
    })
    .await;
    h.verify().await;
}
