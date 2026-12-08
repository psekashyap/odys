//! The engine end to end on the fake cluster: automatic restart, approvals, denial, expiry, long-poll.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::mutation::Mutation;
use guard_core::reason::{Phase, ReasonCode, Status};
use guard_core::resource::{ApprovalState, VerdictView};
use guard_kube::fake::HealthChange;
use guard_server::api::{ApiError, GuardApi};
use serde_json::json;
use std::time::Duration;

fn refused_code(r: Result<impl std::fmt::Debug, ApiError>) -> String {
    match r {
        Err(ApiError::Refused { code, .. }) => code,
        other => panic!("expected a refusal, got {other:?}"),
    }
}

async fn rollback_ready() -> H {
    H::on(rollback_cluster().await, POLICY).await
}

#[tokio::test]
async fn auto_restart_executes_once_and_records_its_outcome() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    assert!(has(&r, ReasonCode::AutoTier), "{:?}", codes(&r));
    assert_eq!(h.executed(), 1);
    assert!(matches!(
        h.cluster.st().executed[0].0,
        Mutation::Restart { .. }
    ));
    assert_eq!(verdict(&r), Some(VerdictView::Pending));
    assert_eq!(r.phase, Phase::Verifying);

    let r = h.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Improved), "{r:?}");
    assert_eq!(r.phase, Phase::Closed);
    assert_eq!(h.executed(), 1, "the outcome watcher never mutates");

    let types = h.records_of(&r.id);
    let started = types
        .iter()
        .position(|t| *t == RecordType::ExecutionStarted)
        .expect("pre record");
    let result = types
        .iter()
        .position(|t| *t == RecordType::ExecutionResult)
        .expect("post record");
    let outcome = types
        .iter()
        .position(|t| *t == RecordType::Outcome)
        .expect("outcome record");
    assert!(started < result && result < outcome, "{types:?}");
    assert_eq!(
        types
            .iter()
            .filter(|t| **t == RecordType::ExecutionStarted)
            .count(),
        1
    );
    h.verify().await;
    // The anchor names the execution_started record (the last anchored one).
    let head = h.anchor.head.lock().unwrap().clone().expect("anchored");
    let rec = h.records().into_iter().find(|x| x.seq == head.seq).unwrap();
    assert_eq!(rec.ty, RecordType::ExecutionStarted);
}

#[tokio::test]
async fn rollback_waits_for_an_operator_and_the_approval_is_single_use() {
    let h = rollback_ready().await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    assert_eq!(r.approval.as_ref().unwrap().state, ApprovalState::Pending);
    assert_eq!(h.executed(), 0);
    assert_eq!(h.engine.pending().await.unwrap().len(), 1);

    // Wrong hash.
    let wrong = h
        .engine
        .decide(&operator(), &r.id, true, "sha256:00", None)
        .await;
    assert_eq!(refused_code(wrong), "hash_mismatch");
    // The requester's own identity.
    let selfish = h
        .engine
        .decide(&agent(), &r.id, true, &r.action_hash, None)
        .await;
    assert!(
        matches!(
            selfish,
            Err(ApiError::Refused { .. } | ApiError::WrongCredentialClass)
        ),
        "{selfish:?}"
    );
    assert_eq!(h.get(&r.id).await.status, Status::PendingApproval);
    assert_eq!(h.executed(), 0);

    let done = h.approve(&r.id).await.expect("approved");
    assert_status(&done, Status::Executed);
    assert_eq!(
        done.approval.as_ref().unwrap().state,
        ApprovalState::Approved
    );
    assert_eq!(
        done.approval.as_ref().unwrap().decided_by.as_deref(),
        Some("operator:alice")
    );
    assert_eq!(h.executed(), 1);
    assert!(matches!(
        h.cluster.st().executed[0].0,
        Mutation::Rollback { .. }
    ));

    // A replayed approval grants nothing.
    let again = h.approve(&r.id).await;
    assert_eq!(refused_code(again), "not_pending");
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

#[tokio::test]
async fn deny_closes_the_action_and_executes_nothing() {
    let h = rollback_ready().await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let d = h
        .engine
        .decide(&operator(), &r.id, false, "", Some("no".into()))
        .await
        .expect("denied");
    assert_status(&d, Status::Denied);
    assert!(has(&d, ReasonCode::ApprovalDenied), "{:?}", codes(&d));
    assert_eq!(d.approval.as_ref().unwrap().state, ApprovalState::Denied);
    assert_eq!(h.executed(), 0);
    let again = h.approve(&r.id).await;
    assert_eq!(refused_code(again), "not_pending");
    assert_eq!(h.executed(), 0);
    h.verify().await;
}

#[tokio::test]
async fn an_undecided_request_expires_on_the_tick() {
    let h = rollback_ready().await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    h.advance(Dur::secs(61));
    let closed = h
        .engine
        .wait_closed(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert_status(&closed, Status::Blocked);
    assert!(
        has(&closed, ReasonCode::ApprovalExpired),
        "{:?}",
        codes(&closed)
    );
    assert_eq!(
        closed.approval.as_ref().unwrap().state,
        ApprovalState::Expired
    );
    let late = h.approve(&r.id).await;
    assert!(
        ["not_pending", "approval_expired"].contains(&refused_code(late).as_str()),
        "late approval must be refused"
    );
    assert_eq!(h.executed(), 0);
    assert!(h.notes.kinds().contains(&"approval_expired".to_string()));
}

#[tokio::test]
async fn get_with_wait_returns_when_the_approval_closes() {
    let h = rollback_ready().await;
    let r = h.submit("rollback", "web", json!({})).await;
    let engine = h.engine.clone();
    let id = r.id.clone();
    let waiter = tokio::spawn(async move {
        engine
            .get(&agent(), &id, Some(Duration::from_secs(5)))
            .await
    });
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert!(!waiter.is_finished(), "wait must hold while pending");
    let t0 = tokio::time::Instant::now();
    h.approve(&r.id).await.expect("approved");
    let got = waiter.await.unwrap().expect("resource");
    assert!(t0.elapsed() < Duration::from_secs(2));
    assert_status(&got, Status::Executed);
}

#[tokio::test]
async fn get_with_wait_returns_when_the_verdict_changes() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    assert_eq!(verdict(&r), Some(VerdictView::Pending));
    let engine = h.engine.clone();
    let id = r.id.clone();
    let waiter = tokio::spawn(async move {
        engine
            .get(&agent(), &id, Some(Duration::from_secs(5)))
            .await
    });
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert!(
        !waiter.is_finished(),
        "wait must hold while the verdict is pending"
    );
    h.finish_window(&r.id, 3).await;
    let got = tokio::time::timeout(Duration::from_secs(2), waiter)
        .await
        .expect("wait returns on the verdict")
        .unwrap()
        .expect("resource");
    assert_eq!(verdict(&got), Some(VerdictView::Improved));
}

#[tokio::test]
async fn another_principal_cannot_read_an_action() {
    let h = H::new().await;
    let r = h.restart_web().await;
    let other = h.engine.get(&other_agent(), &r.id, None).await;
    assert_eq!(other, Err(ApiError::NotFound));
    assert!(h.engine.get(&agent(), &r.id, None).await.is_ok());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_approvals_execute_once() {
    let h = rollback_ready().await;
    let r = h.submit("rollback", "web", json!({})).await;
    let mut tasks = Vec::new();
    for name in ["alice", "bob", "carol", "dave"] {
        let engine = h.engine.clone();
        let (id, hash) = (r.id.clone(), r.action_hash.clone());
        tasks.push(tokio::spawn(async move {
            engine
                .decide(
                    &guard_core::principal::Principal::Operator(name.into()),
                    &id,
                    true,
                    &hash,
                    None,
                )
                .await
        }));
    }
    let mut ok = 0;
    for t in tasks {
        match t.await.unwrap() {
            Ok(_) => ok += 1,
            Err(e) => assert_eq!(e.code(), "not_pending", "{e:?}"),
        }
    }
    assert_eq!(ok, 1);
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

#[tokio::test]
async fn dry_run_mode_sends_a_dry_run_and_changes_nothing() {
    let h = H::with_policy(&format!("{POLICY}mode: dry_run\n")).await;
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::DryRun), "{:?}", codes(&r));
    assert_eq!(h.cluster.st().dry_runs.len(), 1);
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn shadow_mode_sends_nothing() {
    let h = H::with_policy(&format!("{POLICY}mode: shadow\n")).await;
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::ShadowMode), "{:?}", codes(&r));
    assert_eq!(h.cluster.st().dry_runs.len(), 0);
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn every_start_records_the_policy() {
    // DESIGN.md section 7: policy_loaded is written at every start.
    let h = H::new().await;
    let count = |h: &H| {
        h.records()
            .iter()
            .filter(|r| r.ty == RecordType::PolicyLoaded)
            .count()
    };
    assert_eq!(count(&h), 1);
    let h = h.restart().await;
    assert_eq!(count(&h), 2);
    h.verify().await;
}

#[tokio::test]
async fn reads_are_recorded_once_and_guard_stays_ready() {
    let h = H::new().await;
    let s = h.submit("status", "web", json!({})).await;
    assert_status(&s, Status::Executed);
    let s2 = h.submit("status", "web", json!({})).await;
    assert_status(&s2, Status::Executed);
    let l = h
        .submit_as(&agent(), "list_pending", "web", json!({}), None)
        .await;
    assert!(l.is_ok(), "{l:?}");
    assert!(h.engine.ready().is_ok(), "{:?}", h.engine.ready());
    // A mutation after the reads still goes through.
    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    h.verify().await;
}
