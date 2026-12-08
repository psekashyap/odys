//! STOP at the API server (the `guard-stop` admission policy, SECURITY.md section 6.2) as the engine sees
//! it: the STOP ConfigMap appears after Guard's own check at commit, so the API server refuses Guard's
//! write with a 403. The action ends `failed` / `execution_forbidden`, nothing is applied, the pre and
//! post records are both written, and a later request is blocked by Guard's own check.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::RecordType;
use guard_core::mutation::ExecResult;
use guard_core::reason::{ReasonCode, Status};
use guard_kube::fake::{FakeOp, Fault};

#[tokio::test]
async fn a_write_the_api_server_refuses_under_stop_ends_failed_execution_forbidden() {
    let h = H::new().await;
    // The policy's refusal: Guard read "no ConfigMap" at commit, the API server already sees one.
    h.cluster.st().fail_next(FakeOp::Execute, Fault::Forbidden);
    let r = h.restart_web().await;
    assert_status(&r, Status::Failed);
    assert!(has(&r, ReasonCode::ExecutionForbidden), "{:?}", codes(&r));
    // One write was sent, and the API server refused it.
    let sent = h.cluster.st().executed.clone();
    assert_eq!(sent.len(), 1, "{sent:?}");
    assert!(
        matches!(sent[0].1, ExecResult::Forbidden { .. }),
        "{sent:?}"
    );
    let recs = h.records_of(&r.id);
    assert!(recs.contains(&RecordType::ExecutionStarted), "{recs:?}");
    assert!(recs.contains(&RecordType::ExecutionResult), "{recs:?}");
    h.verify().await;

    // The ConfigMap is now visible to Guard too: the next request is blocked before any write.
    h.cluster.st().stop_configmaps.insert("guard-stop".into());
    let again = h.restart_web().await;
    assert_status(&again, Status::Blocked);
    assert!(has(&again, ReasonCode::StopEngaged), "{:?}", codes(&again));
    assert_eq!(h.executed(), 1, "no second write");
}

#[tokio::test]
async fn a_restart_with_the_stop_configmap_present_stays_blocked() {
    let h = H::new().await;
    h.cluster.st().stop_configmaps.insert("guard-stop".into());
    let h = h.restart().await;
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    h.cluster.st().stop_configmaps.clear();
    assert_status(&h.restart_web().await, Status::Executed);
}
