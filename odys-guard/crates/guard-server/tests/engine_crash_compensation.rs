//! A crash between the fsync of a compensation's `execution_started` and its anchor write. The start
//! is void and nothing was sent for it. The worsened original must not then read as compensated, and
//! a human must be told that the worsened change is still in place (DESIGN.md section 11).
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{AnchorHead, Record, RecordType};
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::VerdictView;
use guard_kube::fake::{FakeAnchor, FakeCluster, HealthChange};
use guard_server::api::GuardApi;
use serde_json::json;
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    c
}

/// Scale `app` from 2 to 3; its rollout stalls; the verdict is worsened; Guard scales it back.
async fn worsened_scale_compensated(h: &H) -> (String, String) {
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
    h.until("the compensation executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    (r.id, id)
}

/// Keep the records up to and including `last_seq` (what a Guard killed right after that fsync left).
fn cut_after(dir: &Path, last_seq: u64) {
    for f in guard_audit::reader::audit_files(dir).unwrap() {
        let text = std::fs::read_to_string(&f).unwrap();
        let kept: String = text
            .lines()
            .filter(|l| {
                let v: serde_json::Value = serde_json::from_str(l).unwrap();
                v["seq"].as_u64().unwrap() <= last_seq
            })
            .map(|l| format!("{l}\n"))
            .collect();
        std::fs::write(&f, kept).unwrap();
    }
}

/// A Guard started on the state as a crash at `last_seq` left it: the log cut there, the anchor at
/// the newest anchored record the dead Guard had confirmed, the cluster as the original scale left it
/// (3 replicas wanted, rollout stalled).
async fn crashed_at(h: H, last_seq: u64, anchor_head: AnchorHead) -> H {
    let tmp = Arc::new(tempfile::tempdir().unwrap());
    let dir = tmp.path().join("state");
    let cluster = h.cluster.clone();
    let policy_yaml = h.policy_yaml.clone();
    let old_dir = h.dir.clone();
    let old_tmp = h.tmp.clone();
    drop(h);
    tokio::time::sleep(Duration::from_millis(100)).await;
    copy_state(&old_dir, &dir);
    drop(old_tmp);
    // No lock file of the dead Guard survives a crash copy.
    for e in std::fs::read_dir(&dir).unwrap() {
        let e = e.unwrap();
        if !e.file_name().to_string_lossy().ends_with(".jsonl") {
            let _ = std::fs::remove_file(e.path());
        }
    }
    cut_after(&dir, last_seq);
    {
        let mut st = cluster.st();
        st.executed.clear();
        st.deployment_mut(NS, "app").unwrap().replicas = 3;
        st.apply_health(NS, "app", HealthChange::Stalled);
    }
    let anchor = Arc::new(FakeAnchor::default());
    *anchor.head.lock().unwrap() = Some(anchor_head);
    let notes = Arc::new(Recorder::default());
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

fn rec_of(recs: &[Record], ty: RecordType, id: &str) -> Record {
    recs.iter()
        .find(|r| r.ty == ty && r.action_id.as_deref() == Some(id))
        .unwrap()
        .clone()
}

/// Control: Guard dies one record EARLIER, after the compensation's `request_received`. Start-up
/// judges the original again, finds it still worse, and sends the compensation.
#[tokio::test]
async fn control_a_crash_before_the_compensation_start_still_compensates() {
    let h = H::on(cluster(), POLICY).await;
    let (orig, comp) = worsened_scale_compensated(&h).await;
    let recs = h.records();
    let orig_start = rec_of(&recs, RecordType::ExecutionStarted, &orig);
    let comp_recv = rec_of(&recs, RecordType::RequestReceived, &comp);
    let h = crashed_at(h, comp_recv.seq, orig_start.head()).await;
    assert_eq!(h.engine.ready(), Ok(()));
    h.until("the compensation is sent", Duration::from_secs(5), |h| {
        h.executed() == 1
    })
    .await;
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 2);
}

/// Guard dies between the fsync of the compensation's `execution_started` and its anchor write. The
/// start is void, so the compensation is closed `not_anchored`. The original keeps its worsened
/// outcome: its compensation reads as blocked, not as executed, it carries no `compensated` reason,
/// and `compensation_blocked` is alerted.
#[tokio::test]
async fn a_crash_before_the_anchor_of_a_compensation_start_is_alerted_and_not_reported_as_done() {
    let h = H::on(cluster(), POLICY).await;
    let (orig, comp) = worsened_scale_compensated(&h).await;
    let recs = h.records();
    let orig_start = rec_of(&recs, RecordType::ExecutionStarted, &orig);
    let comp_start = rec_of(&recs, RecordType::ExecutionStarted, &comp);
    assert!(comp_start.seq > orig_start.seq);
    let h = crashed_at(h, comp_start.seq, orig_start.head()).await;
    assert_eq!(h.engine.ready(), Ok(()));
    assert_eq!(h.engine.status().await.recovery_mode, None);

    let c = h.get(&comp).await;
    assert_status(&c, Status::Blocked);
    assert_eq!(detail_reason(&c, ReasonCode::Interrupted), "not_anchored");
    let o = h.get(&orig).await;
    assert_eq!(verdict(&o), Some(VerdictView::Worsened));
    assert_eq!(
        o.outcome.as_ref().unwrap().compensation.state,
        guard_core::resource::CompensationState::Blocked
    );
    assert!(!has(&o, ReasonCode::Compensated), "{:?}", codes(&o));
    h.until("the alert", Duration::from_secs(3), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    assert_eq!(h.executed(), 0);
    h.verify().await;
}
