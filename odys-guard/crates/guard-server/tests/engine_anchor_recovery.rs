//! The in-cluster anchor at start-up and `guard audit accept-loss` (DESIGN.md sections 7 and 11): the
//! genesis record is anchored before anything else, each start-up finding puts Guard in recovery mode,
//! accept-loss is the operator's exit, and records appended to the volume grant nothing.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{AnchorHead, Dur, Record, RecordBody, RecordType, payload as p};
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::ApprovalState;
use guard_kube::fake::{FakeAnchor, FakeCluster};
use guard_server::api::{ApiError, GuardApi};
use serde_json::json;
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

fn refused_code<T: std::fmt::Debug>(r: Result<T, ApiError>) -> String {
    match r {
        Err(ApiError::Refused { code, .. }) => code,
        other => panic!("expected a refusal, got {other:?}"),
    }
}

async fn finding(h: &H) -> Option<String> {
    h.engine.status().await.recovery_mode
}

/// A copy of the state directory as it is now (a volume snapshot).
fn snapshot(h: &H) -> tempfile::TempDir {
    let tmp = tempfile::tempdir().unwrap();
    copy_state(&h.dir, tmp.path());
    tmp
}

/// A Guard on a copy of `src` with the anchor holding `head`, over `cluster` (its clock as set).
async fn start_on(src: &Path, head: Option<AnchorHead>, cluster: Arc<FakeCluster>) -> H {
    let tmp = Arc::new(tempfile::tempdir().unwrap());
    let dir = tmp.path().join("state");
    copy_state(src, &dir);
    let anchor = Arc::new(FakeAnchor::default());
    *anchor.head.lock().unwrap() = head;
    let notes = Arc::new(Recorder::default());
    let engine = start(&dir, POLICY, &cluster, &anchor, &notes).await;
    H {
        tmp,
        dir,
        cluster,
        anchor,
        notes,
        policy_yaml: POLICY.into(),
        engine,
    }
}

fn cluster_at(now: guard_audit::UnixMillis) -> Arc<FakeCluster> {
    let c = sick_cluster();
    c.st().now = now;
    c
}

/// Make the record `seq` fail verification (its hash no longer recomputes).
fn damage(dir: &Path, seq: u64) {
    let recs = guard_audit::reader::read_log(dir).unwrap().records;
    let rec = recs.iter().find(|r| r.seq == seq).unwrap();
    let fake = format!("sha256:{}", "0".repeat(64));
    for f in guard_audit::reader::audit_files(dir).unwrap() {
        let text = std::fs::read_to_string(&f).unwrap();
        let needle = format!("\"hash\":\"{}\"", rec.hash);
        if text.contains(&needle) {
            std::fs::write(
                &f,
                text.replacen(&needle, &format!("\"hash\":\"{fake}\""), 1),
            )
            .unwrap();
            return;
        }
    }
    panic!("record {seq} not found");
}

/// Append a well-formed record at the tail, its hash computed: what someone who can write the volume
/// while Guard is down can do.
fn forge(dir: &Path, body: RecordBody) -> Record {
    let recs = guard_audit::reader::read_log(dir).unwrap().records;
    let rec = guard_audit::chain::seal(body, recs.last()).unwrap();
    let line = guard_audit::chain::record_line(&rec).unwrap();
    let file = guard_audit::reader::audit_files(dir)
        .unwrap()
        .pop()
        .unwrap();
    let mut text = std::fs::read_to_string(&file).unwrap();
    text.push_str(&line);
    text.push('\n');
    std::fs::write(&file, text).unwrap();
    rec
}

/// Stop the Guard, wait until it has released the log, run `f` on the state directory, start it again.
async fn while_down(h: H, f: impl FnOnce(&Path)) -> H {
    let H {
        tmp,
        dir,
        cluster,
        anchor,
        notes,
        policy_yaml,
        engine,
    } = h;
    drop(engine);
    let end = tokio::time::Instant::now() + Duration::from_secs(2);
    while guard_audit::writer::LogWriter::open_for_recovery(&dir, 1 << 20).is_err() {
        assert!(tokio::time::Instant::now() < end, "the log stays locked");
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    f(&dir);
    let engine = start_when_unlocked(&dir, &policy_yaml, &cluster, &anchor, &notes).await;
    H {
        tmp,
        dir,
        cluster,
        anchor,
        notes,
        policy_yaml,
        engine,
    }
}

fn last_of(h: &H, ty: RecordType) -> Record {
    h.records().into_iter().rev().find(|r| r.ty == ty).unwrap()
}

fn unconfirmed(h: &H) -> Vec<p::Unconfirmed> {
    h.records()
        .into_iter()
        .filter(|r| r.ty == RecordType::Unconfirmed)
        .map(|r| r.payload().unwrap())
        .collect()
}

async fn anchor_something(h: &H) -> AnchorHead {
    h.engine.stop(&operator(), None).await.unwrap();
    h.engine.resume(&operator()).await.unwrap();
    h.head().expect("anchored")
}

// ---- a fresh install ----

#[tokio::test]
async fn a_fresh_install_anchors_genesis_first() {
    let h = H::new().await;
    let recs = h.records();
    assert_eq!(recs[0].ty, RecordType::Genesis);
    assert_eq!(h.anchor.written.lock().unwrap()[0], recs[0].head());
    let st = h.engine.status().await;
    assert!(st.ready && st.recovery_mode.is_none() && st.not_ready.is_none());
    assert!(st.anchored.is_some());
}

#[tokio::test]
async fn a_genesis_that_cannot_be_anchored_leaves_guard_not_ready_until_it_can() {
    let cluster = sick_cluster();
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("state");
    let anchor = Arc::new(FakeAnchor::default());
    *anchor.fail_writes.lock().unwrap() = true;
    let notes = Arc::new(Recorder::default());
    let engine = start(&dir, POLICY, &cluster, &anchor, &notes).await;
    assert!(engine.ready().is_err());
    let st = engine.status().await;
    assert_eq!(st.recovery_mode, None, "a fresh install is not a rollback");
    assert!(st.not_ready.is_some());
    // Nothing but genesis is written until the anchor names it.
    let only = guard_audit::reader::read_log(&dir).unwrap().records;
    assert_eq!(only.len(), 1);
    assert_eq!(only[0].ty, RecordType::Genesis);
    let r = engine
        .submit(
            guard_core::request::validate(
                &json!({"action": "restart", "target": {"namespace": NS, "kind": "Deployment", "name": "web"},
                        "requester": {"id": "agent:bot"}, "reason": "test"}),
                &agent(),
            )
            .unwrap(),
            None,
        )
        .await;
    assert_eq!(r.err().map(|e| e.http_status()), Some(503));

    // The write is tried again; once it lands Guard starts normally.
    *anchor.fail_writes.lock().unwrap() = false;
    let end = tokio::time::Instant::now() + Duration::from_secs(5);
    while engine.ready().is_err() {
        assert!(tokio::time::Instant::now() < end, "never became ready");
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    let recs = guard_audit::reader::read_log(&dir).unwrap().records;
    assert_eq!(anchor.head.lock().unwrap().clone(), Some(recs[0].head()));
    assert_eq!(recs[0].hash, only[0].hash, "the same genesis");
    assert!(recs.iter().any(|r| r.ty == RecordType::Startup));
}

/// A fresh install whose anchor refuses every write at once (a Role without `update`): one retry each
/// tick, never more retries running side by side.
#[tokio::test]
async fn a_genesis_anchor_that_keeps_failing_is_retried_once_a_tick() {
    let cluster = sick_cluster();
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("state");
    let anchor = Arc::new(FakeAnchor::default());
    *anchor.fail_writes.lock().unwrap() = true;
    let notes = Arc::new(Recorder::default());
    let engine = start(&dir, POLICY, &cluster, &anchor, &notes).await;
    // The tick is 20 ms: 25 ticks in half a second, so about 26 attempts, the first at start.
    tokio::time::sleep(Duration::from_millis(500)).await;
    let n = anchor.attempt_count();
    assert!(n >= 5, "the genesis write is retried: {n} attempts");
    assert!(n <= 40, "{n} attempts in 25 ticks: retries multiply");
    assert!(engine.ready().is_err());
}

/// Start-up run again (a genesis retry) that fails before it reaches a finding leaves Guard not ready,
/// never ready with a closed log; once the cause is gone it starts normally.
#[tokio::test]
async fn a_start_up_retry_that_fails_leaves_guard_not_ready() {
    let cluster = sick_cluster();
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("state");
    let anchor = Arc::new(FakeAnchor::default());
    *anchor.fail_writes.lock().unwrap() = true;
    let notes = Arc::new(Recorder::default());
    let engine = start(&dir, POLICY, &cluster, &anchor, &notes).await;
    assert!(engine.ready().is_err());
    // Someone else holds the log: start-up cannot open it.
    let held = guard_audit::writer::LogWriter::open_for_recovery(&dir, 1 << 20).unwrap();
    *anchor.fail_writes.lock().unwrap() = false;
    let end = tokio::time::Instant::now() + Duration::from_millis(400);
    while tokio::time::Instant::now() < end {
        assert!(engine.ready().is_err(), "ready with the log closed");
        let st = engine.status().await;
        assert!(!st.ready && st.not_ready.is_some(), "{st:?}");
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
    drop(held);
    let end = tokio::time::Instant::now() + Duration::from_secs(5);
    while engine.ready().is_err() {
        assert!(tokio::time::Instant::now() < end, "never became ready");
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    let recs = guard_audit::reader::read_log(&dir).unwrap().records;
    assert_eq!(anchor.head.lock().unwrap().clone(), Some(recs[0].head()));
    assert_eq!(recs[1].ty, RecordType::Startup, "genesis, then start-up");
}

#[tokio::test]
async fn an_empty_anchor_beside_a_longer_log_is_a_rollback() {
    let a = H::new().await;
    assert_status(&a.restart_web().await, Status::Executed);
    let b = start_on(&a.dir, None, cluster_at(a.now())).await;
    assert!(b.engine.ready().is_err());
    assert_eq!(finding(&b).await.as_deref(), Some("anchor_missing"));
}

/// In recovery mode the log is not replayed, so STOP, freezes and pending approvals are unknown: STOP
/// reads as set (nothing runs), and neither a freeze nor a pending approval is claimed.
#[tokio::test]
async fn recovery_mode_reports_stop_set() {
    let a = H::new().await;
    let r = a.submit("restart", "web", json!({})).await;
    assert_status(&r, Status::Executed);
    let b = start_on(&a.dir, None, cluster_at(a.now())).await;
    let st = b.engine.status().await;
    assert_eq!(st.recovery_mode.as_deref(), Some("anchor_missing"));
    assert!(st.stop, "{st:?}");
    assert_eq!(st.freeze_until, None);
    assert_eq!(st.pending, 0);
    assert!(b.engine.metrics().contains("guard_stop 1\n"));
}

// ---- a rolled-back volume ----

#[tokio::test]
async fn a_rolled_back_volume_is_recovery_mode_and_accept_loss_voids_and_stops() {
    let a = H::on(rollback_cluster().await, POLICY).await;
    let r = a.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let snap = snapshot(&a);
    assert_status(&a.approve(&r.id).await.unwrap(), Status::Executed);
    let head = a.head().unwrap();

    let cluster = rollback_cluster().await;
    cluster.st().now = a.now();
    let b = start_on(snap.path(), Some(head.clone()), cluster).await;
    assert!(b.engine.ready().is_err());
    let st = b.engine.status().await;
    assert_eq!(st.recovery_mode.as_deref(), Some("anchor_missing"));
    assert!(st.recovery_detail.unwrap().contains(&head.seq.to_string()));
    let refused = b
        .submit_as(&agent(), "restart", "web", json!({}), None)
        .await;
    assert_eq!(refused.err().map(|e| e.http_status()), Some(503));
    assert!(
        b.notes
            .kinds()
            .contains(&"recovery_mode_entered".to_string())
    );
    let before = b.records().len();

    // Operators only.
    assert!(matches!(
        b.engine.accept_loss(&agent()).await,
        Err(ApiError::WrongCredentialClass)
    ));
    assert_eq!(
        b.records().len(),
        before,
        "nothing appended in recovery mode"
    );

    let st = b.engine.accept_loss(&operator()).await.unwrap();
    assert!(st.ready && st.recovery_mode.is_none(), "{st:?}");
    assert!(st.stop, "accept-loss ends in STOP");
    let reset = last_of(&b, RecordType::StateReset);
    let data: p::StateReset = reset.payload().unwrap();
    assert_eq!(data.finding, "anchor_missing");
    assert_eq!(data.missing_anchor, Some(head.clone()));
    assert_eq!(data.anchor_at_recovery, Some(head.seq));
    assert_eq!(data.by, "operator:alice");
    assert_eq!(b.head(), Some(reset.head()), "the reset is anchored");
    assert!(b.notes.kinds().contains(&"state_reset".to_string()));

    // The approval that the lost tail consumed cannot be used: the request is closed.
    let v = b.get(&r.id).await;
    assert_status(&v, Status::Blocked);
    assert_eq!(detail_reason(&v, ReasonCode::Interrupted), "state_reset");
    assert_eq!(v.approval.as_ref().unwrap().state, ApprovalState::Voided);
    assert!(b.approve(&r.id).await.is_err());
    b.engine.resume(&operator()).await.unwrap();
    assert!(b.approve(&r.id).await.is_err());
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
    b.verify().await;
    let b = b.restart().await;
    assert_eq!(b.engine.ready(), Ok(()));
    assert!(!b.engine.status().await.stop);
}

#[tokio::test]
async fn accept_loss_outside_recovery_mode_is_refused() {
    let h = H::new().await;
    assert_eq!(
        refused_code(h.engine.accept_loss(&operator()).await),
        "not_in_recovery_mode"
    );
    assert!(!h.records().iter().any(|r| r.ty == RecordType::StateReset));
}

// ---- the anchor cannot be read ----

#[tokio::test]
async fn an_unreadable_anchor_is_recovery_mode_and_accept_loss_is_refused() {
    let h = H::new().await;
    *h.anchor.fail_reads.lock().unwrap() = true;
    let h = h.restart().await;
    assert_eq!(finding(&h).await.as_deref(), Some("anchor_unreadable"));
    let before = h.records().len();
    assert_eq!(
        refused_code(h.engine.accept_loss(&operator()).await),
        "anchor_unreadable"
    );
    assert_eq!(h.records().len(), before);
    // Access restored: the next start is normal.
    *h.anchor.fail_reads.lock().unwrap() = false;
    let h = h.restart().await;
    assert_eq!(h.engine.ready(), Ok(()));
    assert_eq!(finding(&h).await, None);
}

// ---- a damaged chain ----

#[tokio::test]
async fn a_broken_chain_is_cut_back_moved_aside_and_reset() {
    let a = H::new().await;
    anchor_something(&a).await;
    assert_status(&a.restart_web().await, Status::Executed);
    let head = a.head().unwrap();
    // The record right after the anchored one (the execution's result).
    let bad = head.seq + 1;
    assert!(a.records().last().unwrap().seq >= bad);
    let snap = snapshot(&a);
    damage(snap.path(), bad);
    let b = start_on(snap.path(), Some(head.clone()), cluster_at(a.now())).await;
    assert_eq!(finding(&b).await.as_deref(), Some("chain_broken"));
    let st = b.engine.accept_loss(&operator()).await.unwrap();
    assert!(st.ready && st.stop);
    let data: p::StateReset = last_of(&b, RecordType::StateReset).payload().unwrap();
    assert_eq!(data.finding, "chain_broken");
    assert_eq!(data.first_bad_seq, Some(bad));
    assert_eq!(data.missing_anchor, None, "the anchored record was kept");
    assert!(!data.moved_aside.is_empty());
    let lost: Vec<_> = std::fs::read_dir(&b.dir)
        .unwrap()
        .filter_map(|e| e.ok())
        .filter(|e| e.file_name().to_string_lossy().contains(".lost-"))
        .collect();
    assert_eq!(lost.len(), 1, "the cut tail is kept aside");
    // The kept prefix is the old log up to the bad record.
    let recs = b.records();
    assert_eq!(
        recs[usize::try_from(bad).unwrap()].ty,
        RecordType::StateReset
    );
    b.verify().await;
}

/// A record appended while Guard was down that verifies but that the kernel refuses (here a second
/// `policy_loaded` without a policy, or an `unconfirmed` record without its payload): recovery mode with its own finding, and
/// accept-loss cuts the log at that record.
#[tokio::test]
async fn a_record_the_kernel_refuses_is_recovery_mode_and_accept_loss_cuts_it() {
    for (name, body) in [
        (
            "unparsable policy",
            RecordBody::new(
                RecordType::PolicyLoaded,
                guard_audit::UnixMillis(0),
                json!({"policy": "not a policy"}),
            ),
        ),
        (
            "empty unconfirmed",
            RecordBody::new(
                RecordType::Unconfirmed,
                guard_audit::UnixMillis(0),
                json!({}),
            ),
        ),
    ] {
        let h = H::new().await;
        let head = anchor_something(&h).await;
        let mut forged = None;
        let h = while_down(h, |dir| {
            let mut b = body.clone();
            b.ts = guard_audit::reader::read_log(dir)
                .unwrap()
                .records
                .last()
                .unwrap()
                .ts;
            forged = Some(forge(dir, b));
        })
        .await;
        let forged = forged.unwrap();
        assert!(h.engine.ready().is_err(), "{name}");
        assert_eq!(
            finding(&h).await.as_deref(),
            Some("replay_failed"),
            "{name}"
        );
        let st = h.engine.accept_loss(&operator()).await.unwrap();
        assert!(st.ready && st.stop, "{name}: {st:?}");
        let data: p::StateReset = last_of(&h, RecordType::StateReset).payload().unwrap();
        assert_eq!(data.finding, "replay_failed", "{name}");
        assert_eq!(data.first_bad_seq, Some(forged.seq), "{name}");
        assert_eq!(
            data.missing_anchor, None,
            "{name}: the anchored record was kept"
        );
        assert!(h.records().iter().all(|r| r.hash != forged.hash), "{name}");
        assert!(h.records().iter().any(|r| r.head() == head), "{name}");
        let h = h.restart().await;
        assert_eq!(h.engine.ready(), Ok(()), "{name}");
        h.verify().await;
    }
}

#[tokio::test]
async fn a_damaged_genesis_starts_a_new_log_with_the_reset() {
    let a = H::new().await;
    assert_status(&a.restart_web().await, Status::Executed);
    let snap = snapshot(&a);
    damage(snap.path(), 0);
    let b = start_on(snap.path(), a.head(), cluster_at(a.now())).await;
    assert_eq!(finding(&b).await.as_deref(), Some("chain_broken"));
    let st = b.engine.accept_loss(&operator()).await.unwrap();
    assert!(st.ready && st.stop);
    let recs = b.records();
    assert_eq!(recs[0].ty, RecordType::Genesis);
    assert_eq!(recs[1].ty, RecordType::StateReset);
    let data: p::StateReset = recs[1].payload().unwrap();
    assert_eq!(data.first_bad_seq, Some(0));
    assert_eq!(data.missing_anchor, a.head());
    b.verify().await;
}

#[tokio::test]
async fn an_unconfirmed_state_reset_is_recovery_mode_and_accept_loss_runs_again() {
    let a = H::new().await;
    anchor_something(&a).await;
    assert_status(&a.restart_web().await, Status::Executed);
    let head = a.head().unwrap();
    let bad = a.records().last().unwrap().seq;
    let snap = snapshot(&a);
    damage(snap.path(), bad);
    let b = start_on(snap.path(), Some(head), cluster_at(a.now())).await;
    *b.anchor.fail_writes.lock().unwrap() = true;
    assert_eq!(
        refused_code(b.engine.accept_loss(&operator()).await),
        "anchor_unavailable"
    );
    assert!(b.engine.ready().is_err(), "stays in recovery mode");
    let first = last_of(&b, RecordType::StateReset);
    *b.anchor.fail_writes.lock().unwrap() = false;

    let b = b.restart().await;
    assert_eq!(
        finding(&b).await.as_deref(),
        Some("state_reset_unconfirmed")
    );
    b.engine.accept_loss(&operator()).await.unwrap();
    let data: p::StateReset = last_of(&b, RecordType::StateReset).payload().unwrap();
    assert_eq!(data.finding, "state_reset_unconfirmed");
    assert_eq!(data.first_bad_seq, Some(first.seq));
    assert_eq!(b.engine.ready(), Ok(()));
    b.verify().await;
}

// ---- the clock ----

#[tokio::test]
async fn a_log_ahead_of_the_clock_is_cut_at_the_first_future_record() {
    let a = H::new().await;
    anchor_something(&a).await;
    let t0 = a.now();
    a.advance(Dur::mins(10));
    assert_status(&a.restart_web().await, Status::Executed);
    let head = a.head().unwrap();
    let b = start_on(
        &a.dir,
        Some(head.clone()),
        cluster_at(t0.saturating_add(Dur::mins(1))),
    )
    .await;
    assert_eq!(finding(&b).await.as_deref(), Some("clock_ahead"));
    b.engine.accept_loss(&operator()).await.unwrap();
    let limit = b.now().saturating_add(Dur::secs(30));
    let old = a.records();
    let first_future = old.iter().find(|r| r.ts > limit).unwrap().seq;
    let data: p::StateReset = last_of(&b, RecordType::StateReset).payload().unwrap();
    assert_eq!(data.finding, "clock_ahead");
    assert_eq!(data.first_bad_seq, Some(first_future));
    assert_eq!(
        data.missing_anchor,
        Some(head),
        "the anchored record was cut too"
    );
    assert!(b.records().iter().all(|r| r.ts <= limit));
    assert_eq!(b.engine.ready(), Ok(()));
    b.verify().await;
}

// ---- what accept-loss confirms and what it does not ----

#[tokio::test]
async fn grants_after_the_anchor_in_the_kept_prefix_stay_void() {
    let a = H::on(rollback_cluster().await, POLICY).await;
    let head0 = anchor_something(&a).await;
    let r = a.submit("rollback", "web", json!({})).await;
    assert_status(&a.approve(&r.id).await.unwrap(), Status::Executed);
    let approval = last_of(&a, RecordType::ApprovalDecided).seq;
    let start = last_of(&a, RecordType::ExecutionStarted).seq;
    let snap = snapshot(&a);
    damage(snap.path(), a.records().last().unwrap().seq);
    let cluster = rollback_cluster().await;
    cluster.st().now = a.now();
    let b = start_on(snap.path(), Some(head0.clone()), cluster).await;
    assert_eq!(finding(&b).await.as_deref(), Some("chain_broken"));
    b.engine.accept_loss(&operator()).await.unwrap();
    let reset = last_of(&b, RecordType::StateReset);
    let named: Vec<(u64, String)> = b
        .records()
        .into_iter()
        .filter(|x| x.ty == RecordType::Unconfirmed && x.seq < reset.seq)
        .map(|x| {
            let u: p::Unconfirmed = x.payload().unwrap();
            (u.seq, u.why)
        })
        .collect();
    assert!(
        named.contains(&(approval, "after_anchor_at_reset".into())),
        "{named:?}"
    );
    assert!(
        named.contains(&(start, "after_anchor_at_reset".into())),
        "{named:?}"
    );
    let data: p::StateReset = reset.payload().unwrap();
    assert_eq!(data.anchor_at_recovery, Some(head0.seq));
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0);
    b.verify().await;
}

#[tokio::test]
async fn without_an_anchored_record_in_the_kept_prefix_every_freeze_stays() {
    let a = H::new().await;
    a.engine
        .freeze(&operator(), Dur::hours(1), None)
        .await
        .unwrap();
    a.engine.unfreeze(&operator()).await.unwrap();
    let cleared = last_of(&a, RecordType::FreezeCleared).seq;
    let snap = snapshot(&a);
    a.engine.stop(&operator(), None).await.unwrap();
    let head = a.head().unwrap();
    let b = start_on(snap.path(), Some(head), cluster_at(a.now())).await;
    assert_eq!(finding(&b).await.as_deref(), Some("anchor_missing"));
    let st = b.engine.accept_loss(&operator()).await.unwrap();
    assert!(
        st.freeze_until.is_some(),
        "the freeze stays until its own end"
    );
    assert!(
        unconfirmed(&b)
            .iter()
            .any(|u| u.seq == cleared && u.why == "anchor_missing_at_reset")
    );
}

// ---- appended records ----

#[tokio::test]
async fn a_forged_approval_appended_while_down_grants_nothing() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let hash = r.action_hash.clone();
    let id = r.id.clone();
    let mut forged = None;
    let h = while_down(h, |dir| {
        let last = guard_audit::reader::read_log(dir)
            .unwrap()
            .records
            .pop()
            .unwrap();
        let body = RecordBody::new(
            RecordType::ApprovalDecided,
            last.ts,
            serde_json::to_value(p::ApprovalDecided {
                approved: true,
                by: "operator:mallory".into(),
                shown_hash: hash,
                message: None,
            })
            .unwrap(),
        )
        .with_action(id);
        forged = Some(forge(dir, body));
    })
    .await;
    let forged = forged.unwrap();
    assert_eq!(h.engine.ready(), Ok(()));
    let v = h.get(&r.id).await;
    assert_status(&v, Status::PendingApproval);
    assert_eq!(v.approval.as_ref().unwrap().state, ApprovalState::Pending);
    assert!(
        unconfirmed(&h)
            .iter()
            .any(|u| u.seq == forged.seq && u.why == "after_anchor_at_startup")
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 0);
    // It stays void after the anchor moves past it.
    let h = h.restart().await;
    assert_status(&h.get(&r.id).await, Status::PendingApproval);
    h.verify().await;
}

#[tokio::test]
async fn a_forged_stop_cleared_appended_while_down_leaves_stop_set() {
    let h = H::new().await;
    h.engine.stop(&operator(), None).await.unwrap();
    let h = while_down(h, |dir| {
        let last = guard_audit::reader::read_log(dir)
            .unwrap()
            .records
            .pop()
            .unwrap();
        let body = RecordBody::new(
            RecordType::StopCleared,
            last.ts,
            serde_json::to_value(p::StopCleared {
                by: "operator:mallory".into(),
            })
            .unwrap(),
        );
        forge(dir, body);
    })
    .await;
    assert_eq!(h.engine.ready(), Ok(()));
    assert!(h.engine.status().await.stop);
    let r = h.restart_web().await;
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
}

#[tokio::test]
async fn an_unanchored_freeze_clear_leaves_the_freeze_and_an_unanchored_stop_holds() {
    let a = H::new().await;
    a.engine
        .freeze(&operator(), Dur::hours(1), None)
        .await
        .unwrap();
    let head = a.head();
    a.engine.unfreeze(&operator()).await.unwrap();
    a.engine.stop(&operator(), None).await.unwrap();
    let b = a.crash_copy(head, sick_cluster(), Dur(0)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let st = b.engine.status().await;
    assert!(st.freeze_until.is_some());
    assert!(st.stop, "a restriction is honoured unconfirmed");
}

// ---- the anchor write itself ----

#[tokio::test]
async fn an_ambiguous_anchor_write_that_landed_counts() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    *h.anchor.lands_but_times_out.lock().unwrap() = true;
    assert_status(&h.approve(&r.id).await.unwrap(), Status::Executed);
    assert!(unconfirmed(&h).is_empty());
    assert_eq!(h.executed(), 1);
}

/// An anchor that stalls: the write and the read-back after it share one timeout, so an approval waits
/// for the anchor at most that long, and the grant is voided.
#[tokio::test]
async fn a_stalled_anchor_holds_a_grant_back_for_one_timeout_only() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    *h.anchor.hangs.lock().unwrap() = true;
    let t0 = tokio::time::Instant::now();
    let out = tokio::time::timeout(Duration::from_secs(3), h.approve(&r.id))
        .await
        .expect("the approval waits for the anchor without end");
    let took = t0.elapsed();
    assert!(took >= ANCHOR_BUDGET, "{took:?}");
    assert!(
        took < ANCHOR_BUDGET * 2 - Duration::from_millis(50),
        "write and read-back each took a timeout: {took:?}"
    );
    assert!(out.is_err(), "{out:?}");
    assert_eq!(h.executed(), 0);
    assert_eq!(unconfirmed(&h).len(), 1);
    *h.anchor.hangs.lock().unwrap() = false;
}

#[tokio::test]
async fn a_repeated_anchor_write_names_the_newest_anchored_record() {
    let h = H::new().await;
    *h.anchor.fail_writes.lock().unwrap() = true;
    h.engine.stop(&operator(), None).await.unwrap();
    h.engine
        .freeze(&operator(), Dur::hours(1), None)
        .await
        .unwrap();
    let newest = last_of(&h, RecordType::FreezeSet).head();
    *h.anchor.fail_writes.lock().unwrap() = false;
    h.until("the repeated write", Duration::from_secs(3), |h| {
        h.head() == Some(newest.clone())
    })
    .await;
}

#[tokio::test]
async fn the_anchor_only_moves_forward_while_it_flaps() {
    let h = H::new().await;
    let anchor = h.anchor.clone();
    let flapper = tokio::spawn(async move {
        for i in 0..100 {
            *anchor.fail_writes.lock().unwrap() = i % 3 == 0;
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
        *anchor.fail_writes.lock().unwrap() = false;
    });
    // Steps all the while the anchor flaps, so the ticker's repeated writes interleave with them.
    while !flapper.is_finished() {
        let _ = h.engine.stop(&operator(), None).await;
        let _ = h.engine.resume(&operator()).await;
        tokio::time::sleep(Duration::from_millis(3)).await;
    }
    flapper.await.unwrap();
    tokio::time::sleep(Duration::from_millis(100)).await;
    // The fake refuses a backward write by itself; what counts is that Guard never asked for one.
    assert!(h.anchor.attempt_count() > 30);
    let back = h.anchor.backward_attempts();
    assert!(
        back.is_empty(),
        "backward anchor writes attempted: {back:?}"
    );
    let w = h.anchor.written.lock().unwrap().clone();
    assert!(w.windows(2).all(|p| p[0].seq < p[1].seq), "{w:?}");
    let h = h.restart().await;
    assert_eq!(h.engine.ready(), Ok(()));
    h.verify().await;
}
