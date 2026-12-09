//! `guard audit conform` on logs the real engine wrote (DESIGN.md section 12.1). Each test drives the
//! engine on the fake cluster through one flow, then replays the log it left with `guard-conform`,
//! which shares no code with the kernel: with the anchor as it stands and with none, the log must
//! conform, and no check may have been skipped for want of what the log holds.
//!
//! No test here moves the clock past the end of an outcome window plus its grace while a watcher is
//! still working: see `finding_conform_outcome.rs` for what the engine writes then.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{AnchorHead, Dur, RecordType};
use guard_conform::Report;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::VerdictView;
use guard_kube::fake::{FakeCluster, FakeOp, Fault, HealthChange};
use guard_server::api::GuardApi;
use serde_json::json;
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

/// One token per restart bucket refill period, no cooldown: the second restart is refused for budget.
const ONE_TOKEN: &str = r#"apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces:
  allow: [shop]
requesters:
  - id: "agent:bot"
cooldowns:
  namespace: 0s
rollout:
  settle: 0s
outcome:
  window: 30s
actions:
  restart:
    cooldown: 0s
    budget: { capacity: 1, refill_every: 10m }
"#;

/// The log in `dir` conforms and every check could be made.
fn conforms(dir: &Path, anchor: Option<&AnchorHead>) -> Report {
    let report = guard_conform::check_path(dir, anchor).expect("the log reads");
    assert!(report.conforms(), "{report}");
    assert!(
        report.not_checkable.is_empty(),
        "{report}\n{:?}",
        report.not_checkable
    );
    assert!(!report.torn_tail, "{report}");
    report
}

/// The log of `h` conforms, read with the anchor as it stands and with no anchor. The report of the
/// anchored reading.
fn log_conforms(h: &H) -> Report {
    let head = h.head();
    conforms(&h.dir, None);
    conforms(&h.dir, head.as_ref())
}

fn count(h: &H, ty: RecordType) -> usize {
    h.records().iter().filter(|r| r.ty == ty).count()
}

fn add_sick(h: &H, name: &str) {
    h.cluster.st().add_deployment(NS, name, 2);
    make_sick(&h.cluster, name);
}

/// `web` (sick) and a healthy `app` of 2 replicas.
fn cluster_with_app() -> Arc<FakeCluster> {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    c
}

#[tokio::test]
async fn an_automatic_restart_conforms() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    let r = h.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Improved), "{r:?}");

    let report = log_conforms(&h);
    assert_eq!(
        (report.actions, report.starts, report.void_starts),
        (1, 1, 0)
    );
    assert_eq!(count(&h, RecordType::Outcome), 1);
}

#[tokio::test]
async fn an_approved_rollback_conforms() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    // Pending: the log conforms before anything started.
    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (1, 0));

    let done = h.approve(&r.id).await.expect("approved");
    assert_status(&done, Status::Executed);
    h.finish_window(&r.id, 2).await;

    let report = log_conforms(&h);
    assert_eq!(
        (report.actions, report.starts, report.void_starts),
        (1, 1, 0)
    );
    assert_eq!(count(&h, RecordType::ApprovalDecided), 1);
}

#[tokio::test]
async fn a_denied_request_conforms() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    // The policy denies it: the namespace is not allowed.
    let mut body = h.body(&agent(), "restart", "web", json!({}));
    body["target"]["namespace"] = json!("elsewhere");
    let refused = h
        .engine
        .submit(h.req(&agent(), body), None)
        .await
        .expect("submit")
        .resource;
    assert_status(&refused, Status::Denied);
    assert!(
        has(&refused, ReasonCode::NamespaceNotAllowed),
        "{:?}",
        codes(&refused)
    );
    // An operator denies it.
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let d = h
        .engine
        .decide(&operator(), &r.id, false, "", Some("no".into()))
        .await
        .expect("denied");
    assert_status(&d, Status::Denied);

    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (2, 0));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn stop_then_resume_conforms() {
    let h = H::new().await;
    h.engine
        .stop(&operator(), Some("incident".into()))
        .await
        .unwrap();
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (1, 0));

    h.engine.resume(&operator()).await.unwrap();
    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    h.finish_window(&r.id, 2).await;

    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (2, 1));
    assert_eq!(count(&h, RecordType::StopSet), 1);
    assert_eq!(count(&h, RecordType::StopCleared), 1);
}

#[tokio::test]
async fn an_exhausted_budget_and_its_refill_conform() {
    let h = H::with_policy(ONE_TOKEN).await;
    add_sick(&h, "api");
    let first = h.restart_web().await;
    assert_status(&first, Status::Executed);
    let r = h.submit("restart", "api", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (2, 1));

    // The window ends first, then the bucket refills: the next start names a level the replay must
    // reach from the recorded capacity and refill period alone.
    h.finish_window(&first.id, 2).await;
    h.advance(Dur::mins(10));
    let r = h
        .submit_as(&agent(), "restart", "api", json!({}), Some("after-refill"))
        .await
        .expect("submit")
        .resource;
    assert_status(&r, Status::Executed);
    h.finish_window_of(&r.id, "api", 2).await;

    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (3, 2));
}

#[tokio::test]
async fn a_worsened_outcome_with_its_compensation_conforms() {
    let h = H::on(cluster_with_app(), POLICY).await;
    h.cluster
        .st()
        .after_samples(NS, "app", 1, HealthChange::Stalled);
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    let comp = h
        .get(&r.id)
        .await
        .outcome
        .as_ref()
        .and_then(|o| o.compensation.action_id.clone())
        .expect("a compensation is linked");
    wait_record_of(&h, RecordType::ExecutionResult, Some(&comp)).await;
    // The original's verdict, the compensation's start and its result are in the log.
    let report = log_conforms(&h);
    assert_eq!(
        (report.actions, report.starts, report.void_starts),
        (2, 2, 0)
    );

    // The compensation's own window ends; it is never compensated.
    h.finish_window_of(&comp, "app", 2).await;
    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (2, 2));
    assert_eq!(h.executed(), 2);
}

#[tokio::test]
async fn a_crash_before_the_anchor_write_leaves_a_void_start_and_conforms() {
    let a = H::new().await;
    // The anchor names a record before the scenario starts.
    a.engine.stop(&operator(), None).await.unwrap();
    a.engine.resume(&operator()).await.unwrap();
    let head0 = a.head().expect("anchored");
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let req = a.req(&agent(), a.body(&agent(), "restart", "web", json!({})));
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&a, RecordType::ExecutionStarted).await;
    let id = started.action_id.clone().unwrap();

    // What the crash leaves: a start in the log that the anchor does not name. Read against the
    // anchor it is void; no `unconfirmed` record names it yet.
    let left = tempfile::tempdir().unwrap();
    copy_state(&a.dir, left.path());
    let report = conforms(left.path(), Some(&head0));
    assert_eq!((report.starts, report.void_starts), (1, 1));

    // The Guard that starts on it names the start void and closes the action; nothing is sent.
    let b = a
        .crash_copy(Some(head0.clone()), sick_cluster(), Dur(0))
        .await;
    let r = b.get(&id).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(detail_reason(&r, ReasonCode::Interrupted), "not_anchored");
    let named: Vec<u64> = b
        .records()
        .iter()
        .filter(|x| x.ty == RecordType::Unconfirmed)
        .filter_map(|x| x.data.get("seq").and_then(serde_json::Value::as_u64))
        .collect();
    assert_eq!(named, vec![started.seq]);
    // Void by the anchor, and void by the `unconfirmed` record alone.
    let report = conforms(&b.dir, Some(&head0));
    assert_eq!((report.starts, report.void_starts), (1, 1));
    let report = conforms(&b.dir, None);
    assert_eq!((report.starts, report.void_starts), (1, 1));
    assert_eq!(b.executed(), 0);

    // The void start's debit and cooldown stand. Once the restart cooldown (10 minutes) has passed,
    // and before the target's bucket (2 tokens, one each 30 minutes) has refilled, the next restart
    // records one token left there: what the replay must reach with the void start's token gone.
    b.advance(Dur::mins(11));
    let r = b
        .submit_as(&agent(), "restart", "web", json!({}), Some("after-crash"))
        .await
        .expect("submit")
        .resource;
    assert_status(&r, Status::Executed);
    let second = wait_record_of(&b, RecordType::ExecutionStarted, Some(&r.id)).await;
    let target_level = second.data["debits"]
        .as_array()
        .unwrap()
        .iter()
        .find(|d| {
            d["bucket"]
                .as_str()
                .is_some_and(|b| b.starts_with("target:"))
        })
        .map(|d| d["level_before"].clone());
    assert_eq!(target_level, Some(json!(1)), "{}", second.data);
    b.finish_window(&r.id, 2).await;
    let report = log_conforms(&b);
    assert_eq!(
        (report.actions, report.starts, report.void_starts),
        (2, 2, 1)
    );
}

/// The same crash, forty minutes after a first restart: a refill of the target's bucket (one token
/// each 30 minutes) was due when the void start was written. A void start takes a token from the
/// level as it stood and refills nothing, in the kernel and in the checker alike: 31 minutes later
/// the next restart records one token there (2 - 1 - 1 + 1), and the log conforms.
#[tokio::test]
async fn a_void_start_written_when_a_refill_was_due_conforms() {
    let a = H::new().await;
    let first = a.restart_web().await;
    assert_status(&first, Status::Executed);
    a.finish_window(&first.id, 2).await;
    let head0 = a.head().expect("anchored");
    a.advance(Dur::mins(40));
    // The rollout of the first restart is over and the pods crash-loop again.
    make_sick(&a.cluster, "web");
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let req = a.req(&agent(), a.body(&agent(), "restart", "web", json!({})));
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    a.until("the second start", Duration::from_secs(3), |h| {
        h.records()
            .iter()
            .filter(|r| r.ty == RecordType::ExecutionStarted)
            .count()
            == 2
    })
    .await;

    let b = a
        .crash_copy(Some(head0.clone()), sick_cluster(), Dur(0))
        .await;
    assert_eq!(b.executed(), 0);
    b.advance(Dur::mins(31));
    let r = b
        .submit_as(&agent(), "restart", "web", json!({}), Some("after-crash"))
        .await
        .expect("submit")
        .resource;
    assert_status(&r, Status::Executed);
    let third = wait_record_of(&b, RecordType::ExecutionStarted, Some(&r.id)).await;
    let target_level = third.data["debits"]
        .as_array()
        .unwrap()
        .iter()
        .find(|d| {
            d["bucket"]
                .as_str()
                .is_some_and(|b| b.starts_with("target:"))
        })
        .map(|d| d["level_before"].clone());
    assert_eq!(target_level, Some(json!(1)), "{}", third.data);
    b.finish_window(&r.id, 2).await;
    let report = log_conforms(&b);
    assert_eq!(
        (report.actions, report.starts, report.void_starts),
        (3, 3, 1)
    );
}

#[tokio::test]
async fn a_start_whose_anchor_write_fails_conforms() {
    let h = H::new().await;
    *h.anchor.fail_writes.lock().unwrap() = true;
    let r = h.restart_web().await;
    assert_ne!(r.status, Status::Executed, "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    let report = log_conforms(&h);
    assert_eq!(report.actions, 1);

    *h.anchor.fail_writes.lock().unwrap() = false;
    let r = h
        .submit_as(&agent(), "restart", "web", json!({}), Some("anchor-back"))
        .await
        .expect("submit")
        .resource;
    // Whatever Guard answers once the anchor is back, its log conforms.
    if r.status == Status::Executed {
        h.finish_window(&r.id, 2).await;
    }
    log_conforms(&h);
}

#[tokio::test]
async fn a_run_time_freeze_and_an_expired_approval_conform() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    h.engine
        .freeze(&operator(), Dur::hours(1), Some("release".into()))
        .await
        .unwrap();
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::ChangeFreeze), "{:?}", codes(&r));
    h.engine.unfreeze(&operator()).await.unwrap();

    // A rollback nobody decides expires; an approval after that is refused.
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    h.advance(Dur::mins(2));
    wait_record_of(&h, RecordType::ApprovalExpired, Some(&r.id)).await;
    assert!(h.approve(&r.id).await.is_err());

    let report = log_conforms(&h);
    assert_eq!((report.actions, report.starts), (2, 0));
    assert_eq!(h.executed(), 0);
}

/// Several flows in one log, with a restart of Guard in the middle: the replay carries buckets, the
/// cooldown, STOP and a used approval across all of it.
#[tokio::test]
async fn one_log_with_every_flow_and_a_restart_of_guard_conforms() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    h.cluster.st().add_deployment(NS, "app", 2);

    // An approved rollback.
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    assert_status(&h.approve(&r.id).await.expect("approved"), Status::Executed);
    h.finish_window(&r.id, 2).await;

    // STOP, a refused request, resume.
    h.engine.stop(&operator(), None).await.unwrap();
    let blocked = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&blocked, Status::Blocked);
    h.engine.resume(&operator()).await.unwrap();

    let h = h.restart().await;
    assert_eq!(h.engine.ready(), Ok(()));

    // A scale that worsens and is scaled back.
    h.cluster
        .st()
        .after_samples(NS, "app", 1, HealthChange::Stalled);
    let r = h
        .submit_as(
            &agent(),
            "scale",
            "app",
            json!({"replicas": 3}),
            Some("again"),
        )
        .await
        .expect("submit")
        .resource;
    assert_status(&r, Status::Executed);
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 3
    })
    .await;
    let comp = h
        .get(&r.id)
        .await
        .outcome
        .as_ref()
        .and_then(|o| o.compensation.action_id.clone())
        .expect("a compensation is linked");
    h.finish_window_of(&comp, "app", 2).await;

    let h = h.restart().await;
    let report = log_conforms(&h);
    assert_eq!(
        (report.actions, report.starts, report.void_starts),
        (4, 3, 0)
    );
    h.verify().await;
}
