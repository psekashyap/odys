//! A watcher that finishes after the ticker closed its window. The ticker writes `outcome: unknown`
//! (`window_passed_without_verdict`) once the clock is 60 seconds past the end of a window with no
//! verdict (`Kernel::tick`, `OUTCOME_GRACE`). The watcher of the same action, when it finishes after
//! that (a sample that hung, a suspended process, a clock that jumped forward), must write nothing:
//! one execution has one `outcome` record, and the log and Guard's answers agree about the verdict.
//! Found by `guard audit conform` on the logs the engine tests leave behind.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::reason::Status;
use guard_core::resource::VerdictView;
use guard_kube::fake::{FakeOp, Fault, HealthChange};
use std::time::Duration;

#[tokio::test]
async fn a_late_watcher_writes_no_second_outcome() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    // The watcher has samples enough for a verdict (the target recovered); its next sample takes a
    // second.
    h.until("samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= 3
    })
    .await;
    h.cluster
        .st()
        .fail_next(FakeOp::Sample, Fault::Slow(Duration::from_secs(1)));
    tokio::time::sleep(Duration::from_millis(150)).await;
    // While it waits for that sample, the clock passes the window (30 s) and the grace (60 s).
    h.advance(Dur::secs(91));

    // The ticker closes the verification as unknown...
    let first = wait_record_of(&h, RecordType::Outcome, Some(&r.id)).await;
    assert_eq!(first.data["verdict"], "unknown", "{}", first.data);
    assert_eq!(first.data["why"], "window_passed_without_verdict");
    // ...and the watcher, done with its sample a second later, writes nothing more.
    tokio::time::sleep(Duration::from_millis(1500)).await;
    let outcomes = h
        .records_of(&r.id)
        .iter()
        .filter(|t| **t == RecordType::Outcome)
        .count();
    assert_eq!(outcomes, 1, "one execution, one outcome");
    assert_eq!(verdict(&h.get(&r.id).await), Some(VerdictView::Unknown));
    // The hash chain is whole: `guard audit verify` passes on this log.
    h.verify().await;

    // `guard audit conform` agrees.
    let head = h.head();
    let report = guard_conform::check_path(&h.dir, head.as_ref()).expect("the log reads");
    assert!(report.conforms(), "{report}");
}
