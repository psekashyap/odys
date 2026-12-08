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

/// A Deployment `web` with a second revision, whose rollout then stalled: a rollback candidate.
async fn rollback_ready() -> H {
    let h = H::new().await;
    {
        let mut st = h.cluster.st();
        let d = st.deployment_mut(NS, "web").unwrap();
        d.template["spec"]["containers"][0]["image"] = json!("registry.example/app:2");
    }
    // A spec change through the fake's own restart path creates revision 2.
    let (uid, generation) = {
        let st = h.cluster.st();
        let d = st.deployment(NS, "web").unwrap();
        (d.uid.clone(), d.generation)
    };
    let m = Mutation::Restart {
        namespace: NS.into(),
        kind: guard_core::action::TargetKind::Deployment,
        name: "web".into(),
        uid,
        generation,
        restarted_at: "2025-12-01T00:00:00Z".into(),
        add_annotations_map: true,
        field_manager: "test".into(),
    };
    let r = guard_kube::Cluster::execute(&*h.cluster, &m, &guard_kube::ExecCtx::default()).await;
    assert!(
        matches!(r, guard_core::mutation::ExecResult::Ok { .. }),
        "{r:?}"
    );
    {
        let mut st = h.cluster.st();
        st.executed.clear();
        st.apply_health(NS, "web", HealthChange::Stalled);
    }
    h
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
