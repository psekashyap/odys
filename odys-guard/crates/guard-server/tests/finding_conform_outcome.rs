//! Found by `guard audit conform` on the logs the engine tests leave behind: one execution can get
//! two `outcome` records. The test here PASSES while asserting the behaviour the finding describes.
//!
//! The ticker writes `outcome: unknown` (`window_passed_without_verdict`) once the clock is 60 seconds
//! past the end of a window with no verdict (`Kernel::tick`, `OUTCOME_GRACE`). The outcome watcher of
//! the same action, when it finishes after that, writes its own `outcome` record all the same:
//! `Engine::finish_watch` does not look at whether the action is still being verified. The kernel
//! ignores the second record (its state keeps `unknown`), so the log and Guard's answers disagree
//! about the verdict. Read from the code and not shown here: when the second verdict is `worsened`,
//! `finish_watch` goes on to announce it, and no compensation follows, because the kernel never
//! entered the compensating step.
//!
//! It takes a watcher that is more than the grace late: a sample that hangs, a process that was
//! suspended, or a clock that jumped forward.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_conform::Rule;
use guard_core::reason::Status;
use guard_core::resource::VerdictView;
use guard_kube::fake::{FakeOp, Fault, HealthChange};
use std::time::Duration;

#[tokio::test]
async fn finding_conform_1_a_late_watcher_writes_a_second_outcome() {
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
    // ...and the watcher, done with its sample, writes a second outcome for the same execution.
    h.until("a second outcome", Duration::from_secs(4), |h| {
        h.records_of(&r.id)
            .iter()
            .filter(|t| **t == RecordType::Outcome)
            .count()
            == 2
    })
    .await;
    let second = wait_record_of(&h, RecordType::Outcome, Some(&r.id)).await;
    assert!(second.seq > first.seq);
    assert_eq!(second.data["verdict"], "improved", "{}", second.data);

    // Guard's own state keeps the first verdict; the log's last word is the second.
    assert_eq!(verdict(&h.get(&r.id).await), Some(VerdictView::Unknown));
    // The hash chain is whole: `guard audit verify` passes on this log.
    h.verify().await;

    // `guard audit conform` reports it, under the rule that an execution has one outcome.
    let head = h.head();
    let report = guard_conform::check_path(&h.dir, head.as_ref()).expect("the log reads");
    assert!(!report.conforms(), "{report}");
    let found: Vec<(Rule, u64)> = report.violations.iter().map(|v| (v.rule, v.seq)).collect();
    assert_eq!(found, vec![(Rule::EveryExecutionAudited, second.seq)]);
}
