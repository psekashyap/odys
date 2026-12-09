//! Round two of the forged-tail review (docs/SECURITY-REVIEW.md, AUDIT-1 and AUDIT-2): what someone who
//! can write the state volume while Guard is down, and cannot update `guard-anchor`, must not gain
//! from records of types the anchor does not cover (`policy_loaded`, `unconfirmed`) or from a second
//! `execution_started` for a real action.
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

fn last(dir: &Path) -> Record {
    guard_audit::reader::read_log(dir)
        .unwrap()
        .records
        .last()
        .unwrap()
        .clone()
}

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

fn forged_unconfirmed(ts: UnixMillis, seq: u64) -> RecordBody {
    RecordBody::new(
        RecordType::Unconfirmed,
        ts,
        serde_json::to_value(p::Unconfirmed {
            seq,
            record_type: "execution_started".into(),
            why: "anchor_write_failed".into(),
        })
        .unwrap(),
    )
}

fn executed_mutations(h: &H) -> Vec<Mutation> {
    h.cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect()
}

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

/// Every bucket in a policy document: one more token of capacity, one token per millisecond.
fn loosen_buckets(v: &mut Value) {
    match v {
        Value::Object(m) => {
            if m.contains_key("capacity") && m.contains_key("refill_every") {
                let cap = m["capacity"].as_i64().unwrap();
                m.insert("capacity".into(), json!(cap + 1));
                m.insert("refill_every".into(), serde_json::to_value(Dur(1)).unwrap());
            }
            for x in m.values_mut() {
                loosen_buckets(x);
            }
        }
        Value::Array(a) => a.iter_mut().for_each(loosen_buckets),
        _ => {}
    }
}

// -------------------------------------------------------------------------------------------------
// A forged policy_loaded does not let a void start refill a budget
// -------------------------------------------------------------------------------------------------

/// Three records appended while Guard is down: a `policy_loaded` whose buckets refill once a
/// millisecond, a `request_received` and a void `execution_started` that names the exhausted bucket.
/// A void start takes one token from the level as it stands and never refills, so the forged policy's
/// numbers are not used: the budget that was exhausted five seconds ago is still exhausted.
#[tokio::test]
async fn a_forged_policy_loaded_does_not_let_a_void_start_refill_an_exhausted_budget() {
    let h = H::with_policy(ONE_TOKEN).await;
    add_sick(&h, "api");
    assert_status(&h.restart_web().await, Status::Executed);
    let blocked = h.submit("restart", "api", json!({})).await;
    assert!(
        has(&blocked, ReasonCode::BudgetExhausted),
        "{:?}",
        codes(&blocked)
    );
    assert_eq!(h.executed(), 1);

    h.advance(Dur::secs(5));
    let now = h.now();
    let id = "act_01FORGEDP0L1CYFORGEDP0L1CY";
    let h = while_down(h, |dir| {
        let real = guard_audit::reader::read_log(dir)
            .unwrap()
            .records
            .into_iter()
            .rev()
            .find(|r| r.ty == RecordType::PolicyLoaded)
            .unwrap();
        let mut pl: p::PolicyLoaded = real.payload().unwrap();
        loosen_buckets(&mut pl.policy);
        forge(
            dir,
            RecordBody::new(
                RecordType::PolicyLoaded,
                now,
                serde_json::to_value(&pl).unwrap(),
            ),
        );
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
                    debits: vec![p::Debit {
                        bucket: "action:restart".into(),
                        capacity: 1,
                        refill_every: Dur::mins(10),
                        level_before: 1,
                    }],
                    cooldown: None,
                    approval: None,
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
    let r = h.submit("restart", "api", json!({})).await;
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
    assert_eq!(h.executed(), 1, "{:?}", executed_mutations(&h));
    h.verify().await;
}

// -------------------------------------------------------------------------------------------------
// A forged `unconfirmed` cannot take back a start the anchor covers
// -------------------------------------------------------------------------------------------------

async fn real_scale_in_its_window() -> (H, String) {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    let h = H::on(c, POLICY).await;
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    assert_eq!(h.executed(), 1);
    (h, r.id)
}

/// The real scale is still executed and still watched after start-up: a stall inside its window is
/// sampled and scaled back.
async fn assert_still_executed_and_watched(h: &H, id: &str) {
    assert_eq!(h.engine.ready(), Ok(()));
    assert_eq!(h.engine.status().await.recovery_mode, None);
    let v = h.get(id).await;
    assert_status(&v, Status::Executed);
    assert_eq!(h.cluster.st().deployment(NS, "app").unwrap().replicas, 3);
    h.cluster
        .st()
        .apply_health(NS, "app", guard_kube::fake::HealthChange::Stalled);
    let before = h.samples(NS, "app");
    h.until("the window is watched", Duration::from_secs(3), |h| {
        h.samples(NS, "app") >= before + 2
    })
    .await;
    h.advance(Dur::secs(31));
    h.until("the compensation", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    assert!(matches!(
        executed_mutations(h)[1],
        Mutation::Scale { from: 3, to: 2, .. }
    ));
}

/// One record appended while Guard is down: `unconfirmed` naming the sequence number of the real,
/// anchored `execution_started`. Guard writes such a marker only for a start the anchor does not
/// cover, so a marker after the anchored record cannot name a start at or before it: it is ignored.
#[tokio::test]
async fn a_forged_unconfirmed_does_not_take_back_a_start_the_anchor_covers() {
    let (h, id) = real_scale_in_its_window().await;
    let start = h
        .records()
        .into_iter()
        .find(|r| r.ty == RecordType::ExecutionStarted && r.action_id.as_deref() == Some(&id))
        .unwrap();
    assert!(h.head().unwrap().seq >= start.seq);
    let h = while_down(h, |dir| {
        let ts = last(dir).ts;
        forge(dir, forged_unconfirmed(ts, start.seq));
    })
    .await;
    assert_still_executed_and_watched(&h, &id).await;
    h.verify().await;
}

// -------------------------------------------------------------------------------------------------
// Forged `unconfirmed` records cannot name records that do not exist yet
// -------------------------------------------------------------------------------------------------

/// `unconfirmed` records appended while Guard is down name the sequence numbers Guard will write
/// after its next start. A marker counts only when it names an earlier record of a type the anchor
/// covers, so these name nothing: a real restart is executed, answered and watched, and `guard
/// resume` clears STOP.
#[tokio::test]
async fn forged_unconfirmed_records_for_future_seqs_void_nothing() {
    let h = H::new().await;
    const N: u64 = 150;
    let h = while_down(h, |dir| {
        let l = last(dir);
        for i in 1..=N {
            forge(dir, forged_unconfirmed(l.ts, l.seq + N + i));
        }
    })
    .await;
    assert_eq!(h.engine.ready(), Ok(()));
    assert_eq!(h.engine.status().await.recovery_mode, None);

    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    assert_eq!(h.executed(), 1);
    let before = h.samples(NS, "web");
    h.until("the change is watched", Duration::from_secs(3), |h| {
        h.samples(NS, "web") > before
    })
    .await;

    let st = h.engine.stop(&operator(), None).await.unwrap();
    assert!(st.stop);
    let resumed = h.engine.resume(&operator()).await.unwrap();
    assert!(!resumed.stop, "resume clears STOP");

    let h = while_down(h, |_| {}).await;
    assert_eq!(h.engine.ready(), Ok(()));
    assert_status(&h.get(&r.id).await, Status::Executed);
    assert!(!h.engine.status().await.stop);
    h.verify().await;
}

/// A marker that names itself, a later record, a record of a type the anchor does not cover, or a
/// restriction, changes nothing either.
#[tokio::test]
async fn a_forged_unconfirmed_naming_a_request_or_itself_voids_nothing() {
    let (h, id) = real_scale_in_its_window().await;
    let request = h
        .records()
        .into_iter()
        .find(|r| r.ty == RecordType::RequestReceived && r.action_id.as_deref() == Some(&id))
        .unwrap();
    let h = while_down(h, |dir| {
        let l = last(dir);
        forge(dir, forged_unconfirmed(l.ts, request.seq));
        forge(dir, forged_unconfirmed(l.ts, l.seq + 2));
    })
    .await;
    assert_still_executed_and_watched(&h, &id).await;
}

// -------------------------------------------------------------------------------------------------
// A forged second `execution_started` for a real action does not replace its execution
// -------------------------------------------------------------------------------------------------

/// One record appended while Guard is down: an `execution_started` carrying the id of a real action
/// that is being watched. A void start for an action that already has an execution leaves the action
/// as it is.
#[tokio::test]
async fn a_forged_second_start_does_not_replace_the_execution_of_a_real_action() {
    let (h, id) = real_scale_in_its_window().await;
    let h = while_down(h, |dir| {
        let ts = last(dir).ts;
        forge(
            dir,
            RecordBody::new(
                RecordType::ExecutionStarted,
                ts,
                serde_json::to_value(p::ExecutionStarted {
                    action: "scale".into(),
                    action_hash: format!("sha256:{}", "ab".repeat(32)),
                    target_key: format!("{NS}/Deployment/app"),
                    namespace: Some(NS.into()),
                    mutation: json!({}),
                    pins: json!({}),
                    debits: vec![],
                    cooldown: None,
                    approval: None,
                    compensates: None,
                    pods_affected: 0,
                    before: json!({}),
                    outcome_window: Dur::secs(30),
                    compensate: false,
                })
                .unwrap(),
            )
            .with_action(&id),
        );
    })
    .await;
    assert_still_executed_and_watched(&h, &id).await;
}
