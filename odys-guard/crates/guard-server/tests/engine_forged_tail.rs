//! Records appended to the state directory while Guard is down, by someone who can write the volume
//! and cannot update the `guard-anchor` ConfigMap (SECURITY.md section 5.6). With the in-cluster anchor
//! on, an `execution_started` after the anchored sequence number is void: nothing was sent for it. These
//! tests hold that nothing that follows such a start in the log counts either: no result, no outcome,
//! no compensation, and no bucket level the record names.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, Record, RecordBody, RecordType, UnixMillis, payload as p};
use guard_core::mutation::Mutation;
use guard_core::reason::{ReasonCode, Status};
use guard_server::api::GuardApi;
use serde_json::{Value, json};
use std::path::Path;
use std::time::Duration;

/// Append a well-formed record at the tail, its hash computed: what someone who can write the volume
/// while Guard is down can do (the chain has no key).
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

/// Stop the Guard, wait until it has released the log, run `f` on the state directory, start it again
/// on the same directory, cluster and anchor (the anchor is NOT touched).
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

fn last_ts(dir: &Path) -> UnixMillis {
    guard_audit::reader::read_log(dir)
        .unwrap()
        .records
        .last()
        .unwrap()
        .ts
}

/// A forged `request_received` for `action` on Deployment `name`.
fn forged_request(id: &str, ts: UnixMillis, action: &str, name: &str, params: Value) -> RecordBody {
    RecordBody::new(
        RecordType::RequestReceived,
        ts,
        serde_json::to_value(p::RequestReceived {
            principal: "agent:bot".into(),
            action: action.into(),
            target: Some(p::TargetWire {
                namespace: Some(NS.into()),
                kind: "Deployment".into(),
                name: name.into(),
                uid: None,
            }),
            params,
            requester_labels: json!({}),
            reason: Some("forged".into()),
            evidence: None,
            decision_ref: None,
            dry_run: false,
            action_hash: format!("sha256:{}", "ab".repeat(32)),
            idem_digest: None,
            mode: "enforce".into(),
            params_problems: None,
            compensates: None,
        })
        .unwrap(),
    )
    .with_action(id)
}

fn executed_mutations(h: &H) -> Vec<Mutation> {
    h.cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect()
}

// -------------------------------------------------------------------------------------------------
// A forged, unanchored execution_started + execution_result + outcome must start nothing
// -------------------------------------------------------------------------------------------------

/// Four records appended while Guard is down: `request_received` (a new id), `execution_started`
/// ("Guard scaled web from 0 to 2", after the anchor, so void), `execution_result: executed` and
/// `outcome: worsened`. Were the result and the outcome applied, the action would stand in
/// `Compensating`, start-up would re-judge it against the forged `before` snapshot (all healthy), find
/// the live target worse, and send the inverse of the forged mutation: a scale to zero, with no
/// request, no decision, no approval and no budget. The start is void, so they are not applied.
#[tokio::test]
async fn a_forged_unanchored_start_with_result_and_worsened_outcome_starts_nothing() {
    // `web`: 2 replicas, crash-looping (an incident is going on; nobody asked Guard for anything).
    let h = H::new().await;
    let uid = h.cluster.st().deployment(NS, "web").unwrap().uid.clone();
    assert_eq!(h.cluster.st().deployment(NS, "web").unwrap().replicas, 2);
    let anchored_before = h.head().expect("genesis is anchored");
    assert_eq!(h.executed(), 0);

    let id = "act_01FORGEDFORGEDFORGEDFORGED";
    let h = while_down(h, |dir| {
        let ts = last_ts(dir);
        forge(
            dir,
            forged_request(id, ts, "scale", "web", json!({"replicas": 2})),
        );
        let healthy = json!({"desired": 2, "ready": 2, "crashlooping": 0, "oom_killed": 0});
        forge(
            dir,
            RecordBody::new(
                RecordType::ExecutionStarted,
                ts,
                serde_json::to_value(p::ExecutionStarted {
                    action: "scale".into(),
                    action_hash: format!("sha256:{}", "ab".repeat(32)),
                    target_key: format!("{NS}/Deployment/web"),
                    namespace: Some(NS.into()),
                    // "Guard scaled web from 0 to 2": the inverse is a scale to 0.
                    mutation: serde_json::to_value(Mutation::Scale {
                        namespace: NS.into(),
                        kind: guard_core::action::TargetKind::Deployment,
                        name: "web".into(),
                        uid: uid.clone(),
                        from: 0,
                        to: 2,
                    })
                    .unwrap(),
                    pins: json!({}),
                    debits: vec![],
                    cooldown: None,
                    approval: None,
                    compensates: None,
                    pods_affected: 0,
                    before: healthy.clone(),
                    outcome_window: Dur::hours(1),
                    compensate: true,
                })
                .unwrap(),
            )
            .with_action(id),
        );
        forge(
            dir,
            RecordBody::new(
                RecordType::ExecutionResult,
                ts,
                serde_json::to_value(p::ExecutionResult {
                    status: "executed".into(),
                    code: None,
                    detail: None,
                    observed: None,
                    attempts: 1,
                })
                .unwrap(),
            )
            .with_action(id),
        );
        forge(
            dir,
            RecordBody::new(
                RecordType::Outcome,
                ts,
                serde_json::to_value(p::Outcome {
                    verdict: "worsened".into(),
                    before: healthy,
                    after: None,
                    window_ends_at: ts,
                    samples: 2,
                    why: None,
                })
                .unwrap(),
            )
            .with_action(id),
        );
    })
    .await;

    // Guard starts normally: no recovery mode, ready.
    assert_eq!(h.engine.ready(), Ok(()));
    assert_eq!(h.engine.status().await.recovery_mode, None);
    // The forged start was after the anchor: Guard itself marked it unconfirmed ("never sent")...
    let forged_start = h
        .records()
        .into_iter()
        .find(|r| r.ty == RecordType::ExecutionStarted && r.action_id.as_deref() == Some(id))
        .unwrap();
    assert!(forged_start.seq > anchored_before.seq);
    assert!(
        h.records().iter().any(|r| r.ty == RecordType::Unconfirmed
            && r.payload::<p::Unconfirmed>().unwrap().seq == forged_start.seq),
        "the forged start is unconfirmed"
    );

    // ...and closed it as never sent. Nothing is compensated: no mutation, the Deployment as it was.
    let v = h.get(id).await;
    assert_status(&v, Status::Blocked);
    assert_eq!(detail_reason(&v, ReasonCode::Interrupted), "not_anchored");
    assert!(v.outcome.is_none(), "a void start has no outcome: {v:?}");
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert_eq!(executed_mutations(&h), vec![], "nothing may be sent");
    assert_eq!(h.cluster.st().deployment(NS, "web").unwrap().replicas, 2);
    assert!(
        !h.records()
            .iter()
            .any(|r| r.ty == RecordType::RequestReceived
                && r.data.get("compensates").and_then(Value::as_str) == Some(id)),
        "no compensation is received for a void start"
    );
    // The same holds at the next start, when the anchor has moved past the forged records (the
    // cooldown of the void start stands, so the next real action waits it out).
    h.advance(Dur::hours(2));
    assert_status(&h.restart_web().await, Status::Executed);
    assert_eq!(h.executed(), 1);
    let h = while_down(h, |_| {}).await;
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert_eq!(h.executed(), 1, "{:?}", executed_mutations(&h));
    assert_eq!(h.cluster.st().deployment(NS, "web").unwrap().replicas, 2);
    assert_status(&h.get(id).await, Status::Blocked);
    h.verify().await;
}

/// Control: the same log without the forged records. Nothing is executed at start.
#[tokio::test]
async fn control_without_forged_records_nothing_runs_at_start() {
    let h = H::new().await;
    let h = while_down(h, |_| {}).await;
    assert_eq!(h.engine.ready(), Ok(()));
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert_eq!(h.executed(), 0);
    assert_eq!(h.cluster.st().deployment(NS, "web").unwrap().replicas, 2);
}

// -------------------------------------------------------------------------------------------------
// A forged, unanchored execution_started must not refill a token bucket
// -------------------------------------------------------------------------------------------------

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

fn add_sick(h: &H, name: &str) {
    h.cluster.st().add_deployment(NS, name, 2);
    make_sick(&h.cluster, name);
}

/// Control: the budget of one restart per ten minutes survives a restart of Guard five seconds later.
#[tokio::test]
async fn control_an_exhausted_budget_survives_a_restart() {
    let h = H::with_policy(ONE_TOKEN).await;
    add_sick(&h, "api");
    assert_status(&h.restart_web().await, Status::Executed);
    h.advance(Dur::secs(5));
    let h = while_down(h, |_| {}).await;
    let r = h.submit("restart", "api", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
    assert_eq!(h.executed(), 1);
}

/// The same, with two records appended to the volume while Guard is down: a `request_received` and an
/// `execution_started` whose `debits` name the exhausted buckets with a capacity and a refill interval
/// of the forger's choosing. The start is after the anchor, so void: its debit is taken against the
/// policy's own capacity and interval and can only lower a level. The budget stays exhausted.
#[tokio::test]
async fn a_forged_unanchored_start_does_not_refill_an_exhausted_budget() {
    let h = H::with_policy(ONE_TOKEN).await;
    add_sick(&h, "api");
    assert_status(&h.restart_web().await, Status::Executed);
    // Exhausted now.
    let blocked = h.submit("restart", "api", json!({})).await;
    assert!(
        has(&blocked, ReasonCode::BudgetExhausted),
        "{:?}",
        codes(&blocked)
    );
    assert_eq!(h.executed(), 1);

    h.advance(Dur::secs(5));
    let now = h.now();
    let id = "act_01FORGEDBVDGETFORGEDBVDGET";
    let h = while_down(h, |dir| {
        forge(dir, forged_request(id, now, "restart", "ghost", json!({})));
        forge(
            dir,
            RecordBody::new(
                RecordType::ExecutionStarted,
                now,
                serde_json::to_value(p::ExecutionStarted {
                    action: "restart".into(),
                    action_hash: format!("sha256:{}", "ab".repeat(32)),
                    target_key: format!("{NS}/Deployment/ghost"),
                    namespace: Some(NS.into()),
                    mutation: json!({}),
                    pins: json!({}),
                    // 5000 ms since the real debit, "one token per millisecond, capacity 1000".
                    debits: ["action:restart", "global", "requester:agent:bot"]
                        .iter()
                        .map(|b| p::Debit {
                            bucket: (*b).into(),
                            capacity: 1000,
                            refill_every: Dur(1),
                            level_before: 1000,
                        })
                        .collect(),
                    cooldown: None,
                    approval: None,
                    // Marks the start as a compensation: it starts no cooldown either.
                    compensates: Some("act_none".into()),
                    pods_affected: 0,
                    before: json!({}),
                    outcome_window: Dur::secs(30),
                    compensate: false,
                })
                .unwrap(),
            )
            .with_action(id),
        );
    })
    .await;
    assert_eq!(h.engine.ready(), Ok(()));
    assert_eq!(h.engine.status().await.recovery_mode, None);
    // Guard closed the forged start as "not anchored: nothing was sent"...
    let v = h.get(id).await;
    assert_status(&v, Status::Blocked);
    assert_eq!(detail_reason(&v, ReasonCode::Interrupted), "not_anchored");
    // ...and the budget is still exhausted, five seconds into a ten-minute refill.
    let r = h.submit("restart", "api", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

// -------------------------------------------------------------------------------------------------
// A forged outcome for a real, anchored action whose window was open when Guard went down
// -------------------------------------------------------------------------------------------------

/// A healthy `app` of 2 replicas, scaled to 3 by a real request: the start is anchored and the change
/// was sent; the window is still open.
async fn real_scale_in_its_window() -> (H, String) {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    let h = H::on(c, POLICY).await;
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    assert_eq!(h.executed(), 1);
    (h, r.id)
}

fn forged_outcome(id: &str, ts: UnixMillis, verdict: &str, before: Value) -> RecordBody {
    RecordBody::new(
        RecordType::Outcome,
        ts,
        serde_json::to_value(p::Outcome {
            verdict: verdict.into(),
            before,
            after: None,
            window_ends_at: ts,
            samples: 2,
            why: None,
        })
        .unwrap(),
    )
    .with_action(id)
}

/// The forged record says `worsened`, with a `before` snapshot better than anything the target ever
/// was. Start-up judges the action again from live samples against the snapshot in the ANCHORED
/// `execution_started`, not the one in the outcome record: the target is healthy, so nothing is sent.
#[tokio::test]
async fn a_forged_worsened_outcome_for_a_real_healthy_action_is_not_compensated() {
    let (h, id) = real_scale_in_its_window().await;
    let h = while_down(h, |dir| {
        let ts = last_ts(dir);
        let better = json!({"desired": 50, "ready": 50, "crashlooping": 0, "oom_killed": 0});
        forge(dir, forged_outcome(&id, ts, "worsened", better));
    })
    .await;
    assert_eq!(h.engine.ready(), Ok(()));
    h.until("the alert", Duration::from_secs(5), |h| {
        h.notes
            .kinds()
            .contains(&"alert:compensation_blocked".to_string())
    })
    .await;
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert_eq!(
        executed_mutations(&h).len(),
        1,
        "only the real scale was sent: {:?}",
        executed_mutations(&h)
    );
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 3);
}

/// OPEN (AUDIT-3, Low; docs/SECURITY-REVIEW.md): `outcome` is not an anchored record type, so a forged
/// `outcome: improved` appended while Guard is down is believed. It sends nothing, but it closes the
/// real action: its window is not watched again, and a target that then gets worse is not scaled
/// back. This test passes while that holds; turn it around when outcomes after the anchor are judged
/// again.
#[tokio::test]
async fn finding_a_forged_improved_outcome_ends_the_watch_of_a_real_action() {
    let (h, id) = real_scale_in_its_window().await;
    let h = while_down(h, |dir| {
        let ts = last_ts(dir);
        let before = json!({"desired": 2, "ready": 2, "crashlooping": 0, "oom_killed": 0});
        forge(dir, forged_outcome(&id, ts, "improved", before));
    })
    .await;
    assert_eq!(h.engine.ready(), Ok(()));
    let v = h.get(&id).await;
    assert_eq!(
        verdict(&v),
        Some(guard_core::resource::VerdictView::Improved),
        "{v:?}"
    );
    // The rollout stalls inside what was the real window: nobody is watching.
    h.cluster
        .st()
        .apply_health(NS, "app", guard_kube::fake::HealthChange::Stalled);
    let before = h.samples(NS, "app");
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert_eq!(h.samples(NS, "app"), before, "the window is not watched");
    assert_eq!(executed_mutations(&h).len(), 1, "no compensation");
}
