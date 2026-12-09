//! The outcome verdict through the real engine and watcher over the fake cluster (DESIGN.md
//! section 10): what a second review of the verdict found, as regression tests. A replica count
//! changed by someone else, pods of Guard's own scale-up that are still starting, a window whose end
//! Guard could not read, samples too close to each other at the end, and a window Guard did not
//! watch from its start.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::mutation::Mutation;
use guard_core::reason::Status;
use guard_core::resource::{ActionResource, CompensationState, VerdictView};
use guard_kube::fake::{FakeCluster, FakeOp, FakeState, Fault, HealthChange};
use serde_json::json;
use std::sync::Arc;
use std::time::Duration;

/// `web` (sick) and a healthy `app` of 2 replicas.
fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    c
}

fn executed(h: &H) -> Vec<Mutation> {
    h.cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect()
}

fn compensation_of(r: &ActionResource) -> CompensationState {
    r.outcome.as_ref().expect("outcome").compensation.state
}

/// The `why` of the outcome record of `id`.
async fn why_of(h: &H, id: &str) -> String {
    let r = wait_record_of(h, RecordType::Outcome, Some(id)).await;
    r.data["why"].as_str().unwrap_or("").to_string()
}

/// Nothing more is sent for a while: no compensation follows the `sent` executions so far.
async fn nothing_more_is_sent(h: &H, sent: usize) {
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(h.executed(), sent, "{:?}", executed(h));
}

/// Scale `app` from 2 to 3; from the first sample on its pods crash-loop and the rollout is stalled.
async fn scale_into_a_broken_image(h: &H) -> ActionResource {
    {
        let mut st = h.cluster.st();
        st.after_samples(NS, "app", 1, HealthChange::CrashLooping);
        st.after_samples(NS, "app", 1, HealthChange::Stalled);
    }
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    r
}

/// What the Deployment controller writes when `spec.replicas` of a Deployment whose last rollout
/// completed goes up to `to` and the new pods are not ready yet (image pull, slow start, waiting for
/// a node): the generation is observed, `status.replicas` and `updatedReplicas` follow the spec at
/// once, `readyReplicas` and `availableReplicas` stay, `Available` turns False
/// (MinimumReplicasUnavailable: available < replicas - maxUnavailable), and the `Progressing`
/// condition is left as it was, `NewReplicaSetAvailable`: the controller does not touch it for a
/// completed rollout. Nothing crashes; the new pods are simply not ready yet.
fn scale_up_in_progress(st: &mut FakeState, name: &str, to: i64) {
    let now = st.now;
    let d = st.deployment_mut(NS, name).unwrap();
    if d.replicas != to {
        // Someone other than Guard (an autoscaler, a person) changed the replica count.
        d.replicas = to;
        d.generation += 1;
    }
    d.observed_generation = Some(d.generation);
    let have = d.status_replicas;
    d.status_replicas = to;
    d.updated = to;
    d.available_condition = Some(false);
    assert_eq!(
        d.progressing.as_ref().map(|p| p.reason.as_str()),
        Some("NewReplicaSetAvailable")
    );
    let names = st.pods_of(NS, name);
    let template = st.pod_mut(NS, &names[0]).unwrap().clone();
    for i in have..to {
        let mut p = template.clone();
        p.name = format!("{}-new{i}", template.name);
        p.uid = st.new_uid();
        p.ip = None;
        p.ready = false;
        p.problems = Default::default();
        p.created_at = Some(now);
        st.pods.push(p);
    }
}

// ---------------------------------------------------------------------------------------------
// Guard's own scale-up whose new pods are still starting
// ---------------------------------------------------------------------------------------------

/// Guard scales the healthy `app` from 2 to 3. The third pod is still starting when the window ends.
/// Nothing is worse than before: the same two pods serve. The scale itself turns the Deployment's
/// `Available` condition False until the new pod is available, and the rollout reads as Complete.
/// That is not `worsened`, and the capacity that was being added is not removed.
#[tokio::test]
async fn a_scale_up_whose_pods_are_still_starting_is_unknown_and_not_scaled_back() {
    let h = H::on(cluster(), POLICY).await;
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    scale_up_in_progress(&mut h.cluster.st(), "app", 3);
    {
        // Nothing is crash-looping, OOM-killed or restarting, and both old pods are ready.
        let s = h.cluster.st();
        let d = s.deployment(NS, "app").unwrap();
        assert_eq!((d.replicas, d.ready, d.available), (3, 2, 2));
        assert_eq!(
            guard_kube::model::rollout_state(d),
            guard_core::snapshot::RolloutState::Complete
        );
    }
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "not_settled");
    nothing_more_is_sent(&h, 1).await;
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 3);
    let r = h.get(&r.id).await;
    assert_ne!(compensation_of(&r), CompensationState::Executed);
    assert!(!h.notes.kinds().contains(&"outcome_worsened".to_string()));
}

/// The same scale-up, but the new pod crash-loops while the two old pods serve: `worsened`, and
/// scaled back.
#[tokio::test]
async fn a_scale_up_whose_new_pod_crash_loops_is_worsened_and_scaled_back() {
    let h = H::on(cluster(), POLICY).await;
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    {
        let mut st = h.cluster.st();
        scale_up_in_progress(&mut st, "app", 3);
        let new = st.pods_of(NS, "app").pop().unwrap();
        let p = st.pod_mut(NS, &new).unwrap();
        assert!(!p.ready);
        p.problems.crashlooping = 1;
        p.problems.restarted_recent = 1;
        p.problems.restarts = 3;
    }
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the scale-back", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    assert!(
        matches!(executed(&h)[1], Mutation::Scale { from: 3, to: 2, .. }),
        "{:?}",
        executed(&h)
    );
}

// ---------------------------------------------------------------------------------------------
// A replica count changed by someone else
// ---------------------------------------------------------------------------------------------

/// Before: the usual stalled rollout. The old pods still serve (`Available` True), one pod of the new
/// revision crash-loops, `ProgressDeadlineExceeded`. The approved rollback completes and every pod is
/// ready with no restart. Then an autoscaler raises `spec.replicas` from 2 to 4 and the two new pods
/// are still starting on the last two samples: `Available` False, rollout Complete. The replica count
/// is not what Guard left, so the outcome cannot be attributed: `unknown`, and Guard does not roll
/// forward to the broken revision.
#[tokio::test]
async fn a_rollback_that_worked_is_not_rolled_forward_after_a_third_party_scale_up() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    {
        let mut st = h.cluster.st();
        // The stalled rollout as a default RollingUpdate leaves it: the old pods serve.
        let names = st.pods_of(NS, "web");
        for (i, n) in names.iter().enumerate() {
            let p = st.pod_mut(NS, n).unwrap();
            p.ready = true;
            p.problems = Default::default();
            if i == 0 {
                p.ready = false;
                p.problems.crashlooping = 1;
                p.problems.restarted_recent = 1;
                p.problems.restarts = 6;
            }
        }
        let d = st.deployment_mut(NS, "web").unwrap();
        d.ready = 2;
        d.available = 2;
        d.available_condition = Some(true);
    }
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let r = h.approve(&r.id).await.expect("approved");
    assert_status(&r, Status::Executed);
    wait_record_of(&h, RecordType::ExecutionStarted, Some(&r.id)).await;

    // The rollback works: the rollout completes, both pods ready, no restarts.
    h.cluster
        .st()
        .apply_health(NS, "web", HealthChange::Healthy);
    let n = h.samples(NS, "web");
    h.until("healthy samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 3
    })
    .await;
    // Near the end of the window an autoscaler scales the recovered Deployment from 2 to 4.
    scale_up_in_progress(&mut h.cluster.st(), "web", 4);
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    h.advance(Dur::secs(301));
    let r = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "replicas_changed");
    nothing_more_is_sent(&h, 1).await;
    assert!(
        matches!(executed(&h)[0], Mutation::Rollback { .. }),
        "{:?}",
        executed(&h)
    );
    assert_eq!(h.cluster.st().deployment(NS, "web").unwrap().replicas, 4);
}

/// A restart of the crash-looping `web`; someone scales it to zero inside the window. A workload
/// that is switched off is not `improved`.
#[tokio::test]
async fn a_target_scaled_to_zero_by_someone_else_is_unknown() {
    let h = H::new().await;
    let r = h.restart_web().await;
    {
        let mut st = h.cluster.st();
        st.deployment_mut(NS, "web").unwrap().replicas = 0;
        st.apply_health(NS, "web", HealthChange::Healthy);
    }
    let r = h.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "replicas_changed");
}

/// An agent cannot produce such a replica change through Guard itself. While the rollback's window
/// is open, a scale of the same target is refused.
#[tokio::test]
async fn an_agent_cannot_scale_a_target_whose_window_is_open() {
    let h = H::on(rollback_cluster().await, POLICY).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    let r = h.approve(&r.id).await.expect("approved");
    assert_status(&r, Status::Executed);
    h.cluster
        .st()
        .apply_health(NS, "web", HealthChange::Healthy);
    let n = h.samples(NS, "web");
    h.until("samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    for p in [agent(), other_agent()] {
        let s = h
            .submit_as(&p, "scale", "web", json!({"replicas": 3}), None)
            .await
            .expect("answered")
            .resource;
        assert_ne!(s.status, Status::Executed, "{s:?}");
        assert_ne!(s.status, Status::PendingApproval, "{s:?}");
    }
    assert_eq!(h.executed(), 1);
}

// ---------------------------------------------------------------------------------------------
// The end of the window must have been observed
// ---------------------------------------------------------------------------------------------

/// Every read of `key` from now on fails; returns how many samples were read so far.
fn reads_fail_from_now_on(st: &mut FakeState, key: &str) -> u32 {
    for _ in 0..100_000 {
        st.fail_next(FakeOp::Sample, Fault::Unreachable);
    }
    st.samples.get(key).copied().unwrap()
}

/// The pods are ready on the first samples, then every read fails for the rest of the window, during
/// which the pods crash-loop. Guard did not see the end of the window: not `improved`.
#[tokio::test]
async fn reads_that_fail_until_the_window_ends_are_unobserved_not_improved() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    let n = h.samples(NS, "web");
    h.until("steady samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 3
    })
    .await;
    let read = {
        let mut st = h.cluster.st();
        let read = reads_fail_from_now_on(&mut st, &format!("{NS}/Deployment/web"));
        // What the cluster really looks like from here to the end of the window.
        st.apply_health(NS, "web", HealthChange::CrashLooping);
        read
    };
    // Many sampling intervals pass with every read failing.
    h.until("failed reads", Duration::from_secs(3), |h| {
        h.cluster.st().faults.len() <= 100_000 - 10
    })
    .await;
    h.advance(Dur::secs(31));
    let r = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert_eq!(
        h.samples(NS, "web"),
        read,
        "no sample was read after the faults began"
    );
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "unobserved");
}

/// The same gap in the other direction: bad samples early in the window, then no read succeeds, and
/// the target recovers while Guard cannot read it. Not `worsened`: nothing is scaled back.
#[tokio::test]
async fn reads_that_fail_until_the_window_ends_are_unobserved_and_nothing_is_scaled_back() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    let n = h.samples(NS, "app");
    h.until("bad samples", Duration::from_secs(3), |h| {
        h.samples(NS, "app") >= n + 3
    })
    .await;
    {
        let mut st = h.cluster.st();
        reads_fail_from_now_on(&mut st, &format!("{NS}/Deployment/app"));
        // The new pods come up after all: 3 of 3 ready, rollout complete.
        st.apply_health(NS, "app", HealthChange::Healthy);
    }
    h.until("failed reads", Duration::from_secs(3), |h| {
        h.cluster.st().faults.len() <= 100_000 - 10
    })
    .await;
    h.advance(Dur::secs(31));
    let r = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "unobserved");
    // The snapshot read of a compensation would work again now.
    h.cluster.st().faults.clear();
    nothing_more_is_sent(&h, 1).await;
    let st = h.cluster.st();
    let d = st.deployment(NS, "app").unwrap();
    assert_eq!((d.replicas, d.ready), (3, 3));
}

/// One read that fails at the very end of the window, after a sample read less than two intervals
/// before the end: the verdict stands on the samples, and a worsened outcome is compensated.
#[tokio::test]
async fn one_failed_read_at_the_end_of_the_window_does_not_suppress_the_compensation() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    // The clock has not moved since the action executed: its 30 s window ends here.
    let ends = h.now().saturating_add(Dur::secs(30));
    let n = h.samples(NS, "app");
    h.until("bad samples", Duration::from_secs(3), |h| {
        h.samples(NS, "app") >= n + 3
    })
    .await;
    // 30 ms before the end of the window (the test engine samples every 20 ms).
    h.advance(Dur(30_000 - 30));
    let n = h.samples(NS, "app");
    h.until("samples near the end", Duration::from_secs(3), |h| {
        h.samples(NS, "app") >= n + 2
    })
    .await;
    {
        // The next read fails, and the window ends before another one.
        let mut st = h.cluster.st();
        st.fail_next(FakeOp::Sample, Fault::Unreachable);
        st.now = st.now.saturating_add(Dur(40));
    }
    let r = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert!(h.cluster.st().faults.is_empty(), "the failed read happened");
    let outcome = wait_record_of(&h, RecordType::Outcome, Some(&r.id)).await;
    assert_eq!(
        outcome.data["window_ends_at"],
        json!(ends),
        "{}",
        outcome.data
    );
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the scale-back", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
}

/// A read that fails in the middle of the window does not hide a restart, because the count is
/// compared across the gap.
#[tokio::test]
async fn failed_reads_in_the_middle_do_not_hide_a_restart() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        for _ in 0..5 {
            st.fail_next(FakeOp::Sample, Fault::Unreachable);
        }
        for name in st.pods_of(NS, "web") {
            st.pod_mut(NS, &name).unwrap().problems.restarts += 1;
        }
    }
    h.until("the faults are used up", Duration::from_secs(3), |h| {
        h.cluster.st().faults.is_empty()
    })
    .await;
    let r = h.finish_window(&r.id, 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "relapsed");
}

// ---------------------------------------------------------------------------------------------
// The last two samples are never closer than half an interval
// ---------------------------------------------------------------------------------------------

/// With less than half an interval left, the watcher takes no further sample: a blip at the very
/// end of the window is not seen twice in a few milliseconds and taken for two worse samples.
#[tokio::test]
async fn no_sample_is_taken_in_the_last_half_interval_of_the_window() {
    let h = H::on(cluster(), POLICY).await;
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    // The new pod is ready: 3 of 3.
    h.cluster
        .st()
        .apply_health(NS, "app", HealthChange::Healthy);
    let n = h.samples(NS, "app");
    h.until("steady samples", Duration::from_secs(3), |h| {
        h.samples(NS, "app") >= n + 3
    })
    .await;
    // 5 ms before the end of the window: less than half of the test engine's 20 ms interval. The
    // sample the watcher was already waiting for is taken, and none after it.
    h.advance(Dur(30_000 - 5));
    tokio::time::sleep(Duration::from_millis(100)).await;
    let n = h.samples(NS, "app");
    // A blip inside those last 5 ms.
    {
        let mut st = h.cluster.st();
        st.apply_health(NS, "app", HealthChange::CrashLooping);
        st.apply_health(NS, "app", HealthChange::Stalled);
    }
    tokio::time::sleep(Duration::from_millis(150)).await;
    assert_eq!(
        h.samples(NS, "app"),
        n,
        "sampled again inside the last half interval"
    );
    h.advance(Dur(10));
    let r = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    assert_eq!(verdict(&r), Some(VerdictView::Improved), "{r:?}");
    assert_eq!(h.samples(NS, "app"), n);
    nothing_more_is_sent(&h, 1).await;
}

// ---------------------------------------------------------------------------------------------
// A window Guard did not watch from the start
// ---------------------------------------------------------------------------------------------

/// The pods come up, are ready, and then their containers restart (a running Guard says `unknown`,
/// `relapsed`). Guard restarts inside the window and the resumed watcher starts with no samples: its
/// first sample is ready, with the higher restart count. It did not see the start of the window, so
/// its verdict is never `improved`.
#[tokio::test]
async fn a_guard_restart_inside_the_window_never_gives_improved() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    wait_record_of(&h, RecordType::ExecutionResult, Some(&r.id)).await;
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        for name in st.pods_of(NS, "web") {
            st.pod_mut(NS, &name).unwrap().problems.restarts += 1;
        }
    }
    // The running watcher has seen the moved count.
    let n = h.samples(NS, "web");
    h.until(
        "a sample after the restart of the containers",
        Duration::from_secs(3),
        |h| h.samples(NS, "web") >= n + 2,
    )
    .await;
    // Guard is restarted inside the window (the clock has not moved).
    let h = h.restart().await;
    let r = h.finish_window(&r.id, 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "window_interrupted");
}

/// A resumed watch still finds a worsened outcome and compensates it.
#[tokio::test]
async fn a_resumed_watch_still_compensates_a_worsened_outcome() {
    let h = H::on(cluster(), POLICY).await;
    let r = scale_into_a_broken_image(&h).await;
    wait_record_of(&h, RecordType::ExecutionResult, Some(&r.id)).await;
    let n = h.samples(NS, "app");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "app") >= n + 2
    })
    .await;
    let h = h.restart().await;
    let r = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the scale-back", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    assert!(
        matches!(executed(&h)[1], Mutation::Scale { from: 3, to: 2, .. }),
        "{:?}",
        executed(&h)
    );
}

/// A resumed watch keeps an `unknown` it judged, with its own reason.
#[tokio::test]
async fn a_resumed_watch_keeps_the_reason_of_an_unknown_verdict() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    wait_record_of(&h, RecordType::ExecutionResult, Some(&r.id)).await;
    let h = h.restart().await;
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        for name in st.pods_of(NS, "web") {
            st.pod_mut(NS, &name).unwrap().problems.restarts += 1;
        }
    }
    let r = h.finish_window(&r.id, 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "relapsed");
}

// ---------------------------------------------------------------------------------------------
// Restart counts and replaced pods
// ---------------------------------------------------------------------------------------------

/// The restart count is one sum over the target's pods. A pod that is replaced takes its count out
/// and its successor starts at zero, so the sum can stay where it was while a pod was replaced and a
/// container of another pod restarted. First ready sample: pod 0 has one restart from its start-up,
/// pod 1 none (sum 1). Then pod 0 is deleted and its replacement is ready with no restarts, and pod
/// 1's container crashes once and is ready again (sum 1). The pod set of the samples shows it.
#[tokio::test]
async fn a_replaced_pod_does_not_hide_a_restart_in_the_summed_count() {
    let h = H::new().await;
    let r = h.restart_web().await;
    {
        let mut st = h.cluster.st();
        st.apply_health(NS, "web", HealthChange::Healthy);
        let names = st.pods_of(NS, "web");
        st.pod_mut(NS, &names[0]).unwrap().problems.restarts = 1;
    }
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        let names = st.pods_of(NS, "web");
        let uid = st.new_uid();
        let now = st.now;
        let p0 = st.pod_mut(NS, &names[0]).unwrap();
        p0.name = format!("{}-replacement", p0.name);
        p0.uid = uid;
        p0.created_at = Some(now);
        p0.problems.restarts = 0;
        st.pod_mut(NS, &names[1]).unwrap().problems.restarts = 1;
    }
    let r = h.finish_window(&r.id, 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "relapsed");
}

/// Every pod is replaced by a fresh one between two samples (0 restarts before, 0 after). The sum
/// does not move; the pod set does.
#[tokio::test]
async fn pods_replaced_between_two_ready_samples_are_a_relapse() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        let now = st.now;
        for name in st.pods_of(NS, "web") {
            let uid = st.new_uid();
            let p = st.pod_mut(NS, &name).unwrap();
            p.name = format!("{}-again", p.name);
            p.uid = uid;
            p.created_at = Some(now);
        }
    }
    let r = h.finish_window(&r.id, 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "relapsed");
}

/// A restart count that goes down (pods replaced by ones with fewer restarts) is a relapse, not an
/// improvement.
#[tokio::test]
async fn a_restart_count_that_goes_down_is_not_improved() {
    let h = H::new().await;
    let r = h.restart_web().await;
    {
        let mut st = h.cluster.st();
        st.apply_health(NS, "web", HealthChange::Healthy);
        for name in st.pods_of(NS, "web") {
            st.pod_mut(NS, &name).unwrap().problems.restarts = 4;
        }
    }
    let n = h.samples(NS, "web");
    h.until("two samples", Duration::from_secs(3), |h| {
        h.samples(NS, "web") >= n + 2
    })
    .await;
    {
        let mut st = h.cluster.st();
        for name in st.pods_of(NS, "web") {
            st.pod_mut(NS, &name).unwrap().problems.restarts = 0;
        }
    }
    let r = h.finish_window(&r.id, 2).await;
    assert_eq!(verdict(&r), Some(VerdictView::Unknown), "{r:?}");
    assert_eq!(why_of(&h, &r.id).await, "relapsed");
    assert_eq!(h.executed(), 1);
}
