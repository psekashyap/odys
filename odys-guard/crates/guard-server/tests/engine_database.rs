//! terminate_db_connections through the real engine on the fake cluster (Phase 2, lane D): the
//! switch, the approval floor, the pinned termination, the dry run, failures that send nothing, an
//! interrupted execution that is never retried, and the outcome measured on the database.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::mutation::Mutation;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::{ActionResource, VerdictView};
use guard_kube::fake::{FakeCluster, FakeOp, Fault};
use guard_kube::postgres::{Backend, DbFailure};
use guard_server::api::GuardApi;
use serde_json::{Value, json};
use std::sync::Arc;
use std::time::Duration;

const POD: &str = "orders-postgres-0";

const DATABASES: &str = r#"databases:
  - name: orders
    namespace: shop
    pod: orders-postgres-0
    port: 5432
    credentials: orders
    tls: require
    server_name: orders-postgres.shop.svc
    saturation_percent: 80
    max_terminate: 5
    protected_users: [replicator]
actions:
  terminate_db_connections:
    outcome:
      window: 30s
"#;

/// The engine tests' policy with `orders` registered and the switch off.
fn off() -> String {
    format!("{POLICY}{DATABASES}")
}

/// The same with the switch on.
fn on() -> String {
    format!("{}experimental:\n  terminate_db_connections: true\n", off())
}

fn backend(pid: i32, user: &str, state: &str, secs: i64) -> Backend {
    Backend {
        pid,
        user: user.into(),
        database: "orders".into(),
        state: state.into(),
        in_state_seconds: secs,
        superuser: false,
        client: true,
    }
}

/// The usual sick `web`, plus `shop/orders-postgres` (`max_connections` 10, threshold 8) holding nine
/// client sessions: five old idle-in-transaction `app` sessions, a young one, a protected
/// `replicator`, a superuser and an active query.
fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    {
        let mut st = c.st();
        assert_eq!(st.add_database(NS, "orders-postgres", 10), POD);
        let mut admin = backend(108, "postgres", "idle in transaction", 900);
        admin.superuser = true;
        st.database_mut(NS, POD).unwrap().backends = vec![
            backend(101, "app", "idle in transaction", 600),
            backend(102, "app", "idle in transaction", 500),
            backend(103, "app", "idle in transaction", 400),
            backend(104, "app", "idle in transaction", 300),
            backend(105, "app", "idle in transaction", 200),
            backend(106, "app", "idle in transaction", 30),
            backend(107, "replicator", "idle in transaction", 900),
            admin,
            backend(109, "app", "active", 900),
        ];
    }
    c
}

fn pids(h: &H) -> Vec<i32> {
    let st = h.cluster.st();
    let mut p: Vec<i32> = st
        .databases
        .iter()
        .find(|d| d.pod == POD)
        .unwrap()
        .backends
        .iter()
        .map(|b| b.pid)
        .collect();
    p.sort_unstable();
    p
}

fn body(h: &H, params: Value, dry_run: bool) -> Value {
    let mut b = h.body(&agent(), "terminate_db_connections", POD, params);
    b["target"]["kind"] = json!("Pod");
    if dry_run {
        b["options"] = json!({"dry_run": true});
    }
    b
}

async fn submit(h: &H, params: Value) -> ActionResource {
    let r = h.req(&agent(), body(h, params, false));
    h.engine.submit(r, None).await.expect("submit").resource
}

fn db_samples(h: &H) -> u32 {
    h.cluster
        .st()
        .samples
        .get(&format!("{NS}/Pod/{POD}"))
        .copied()
        .unwrap_or(0)
}

/// Let the watcher take `n` more samples of the database, then end the window.
async fn finish(h: &H, id: &str, n: u32) -> ActionResource {
    let start = db_samples(h);
    h.until("database samples", Duration::from_secs(3), |h| {
        db_samples(h) >= start + n
    })
    .await;
    h.advance(Dur::secs(31));
    h.engine
        .wait_outcome(id, Duration::from_secs(3))
        .await
        .expect("resource")
}

fn reason_detail(r: &ActionResource, c: ReasonCode) -> Value {
    r.reasons
        .iter()
        .find(|x| x.code == c)
        .and_then(|x| x.detail.clone())
        .unwrap_or_default()
}

fn result_record(h: &H, id: &str) -> Value {
    h.records()
        .into_iter()
        .rev()
        .find(|x| x.ty == RecordType::ExecutionResult && x.action_id.as_deref() == Some(id))
        .expect("execution_result")
        .data
}

fn three() -> Value {
    json!({"max_connections": 3})
}

#[tokio::test]
async fn the_switch_off_refuses_at_submit_and_nothing_is_measured() {
    let h = H::on(cluster(), &off()).await;
    let r = submit(&h, three()).await;
    assert_status(&r, Status::Denied);
    assert_eq!(
        detail_reason(&r, ReasonCode::ActionNotPermitted),
        "not_implemented"
    );
    assert_eq!(pids(&h).len(), 9);
    assert_eq!(h.executed(), 0);
    assert_eq!(
        h.cluster.st().db_measurements,
        0,
        "Guard never connected to the database"
    );
    h.verify().await;
}

#[tokio::test]
async fn an_approved_purge_terminates_the_oldest_matching_sessions_and_is_verified_on_the_database()
{
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, three()).await;
    assert_status(&r, Status::PendingApproval);
    assert_eq!(h.cluster.st().db_measurements, 1, "measured at submit");
    assert_eq!(pids(&h).len(), 9, "nothing before the approval");

    let done = h.approve(&r.id).await.expect("approve");
    assert_status(&done, Status::Executed);
    // The three longest idle-in-transaction `app` sessions; never the young one, the protected
    // user, the superuser or the active query.
    assert_eq!(pids(&h), vec![104, 105, 106, 107, 108, 109]);
    let m = h.cluster.st().executed.last().unwrap().0.clone();
    assert!(
        matches!(&m, Mutation::TerminateDb { pod, db, .. } if pod == POD && db.name == "orders"),
        "{m:?}"
    );
    let started = h
        .records()
        .into_iter()
        .find(|x| x.ty == RecordType::ExecutionStarted && x.action_id.as_deref() == Some(&r.id))
        .unwrap();
    assert_eq!(
        started.data["before"]["db_connections"],
        json!(9),
        "{}",
        started.data
    );

    let out = finish(&h, &r.id, 2).await;
    assert_eq!(verdict(&out), Some(VerdictView::Improved));
    h.verify().await;
}

#[tokio::test]
async fn a_database_that_does_not_recover_is_reported_without_compensation() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, three()).await;
    h.approve(&r.id).await.expect("approve");
    // Clients reconnect at once: the database is fuller than before, but it was saturated already
    // (it has to be, for Guard to act), so it is still on the same side of the threshold.
    {
        let mut st = h.cluster.st();
        let db = st.database_mut(NS, POD).unwrap();
        for pid in 201..205 {
            db.backends.push(backend(pid, "app", "active", 1));
        }
    }
    let out = finish(&h, &r.id, 2).await;
    assert_eq!(verdict(&out), Some(VerdictView::NoChange));
    assert_eq!(
        h.executed(),
        1,
        "terminate_db_connections has no compensation"
    );
    h.verify().await;
}

#[tokio::test]
async fn a_dry_run_counts_what_it_would_terminate_and_terminates_nothing() {
    let h = H::on(cluster(), &on()).await;
    let req = h.req(&agent(), body(&h, three(), true));
    let r = h.engine.submit(req, None).await.unwrap().resource;
    assert_status(&r, Status::Blocked);
    assert_eq!(
        reason_detail(&r, ReasonCode::DryRun)["would_select"],
        json!(3),
        "{:?}",
        r.reasons
    );
    assert!(
        r.reasons
            .iter()
            .any(|x| x.message.contains("terminated nothing")),
        "{:?}",
        r.reasons
    );
    assert_eq!(pids(&h).len(), 9);
    assert_eq!(h.executed(), 0);
    h.verify().await;
}

#[tokio::test]
async fn a_connection_refused_at_the_commit_re_check_blocks_and_terminates_nothing() {
    for (failure, reason) in [
        (DbFailure::TlsVerificationFailed, "tls_verification_failed"),
        (DbFailure::PasswordMethodRefused, "password_method_refused"),
    ] {
        let h = H::on(cluster(), &on()).await;
        let r = submit(&h, three()).await;
        assert_status(&r, Status::PendingApproval);
        h.cluster.st().database_mut(NS, POD).unwrap().refuse = Some(failure);
        let done = h.approve(&r.id).await.expect("approve");
        assert_status(&done, Status::Blocked);
        let d = reason_detail(&done, ReasonCode::PreconditionUnknown);
        assert_eq!(d["reason"], json!("db_unreadable"), "{d}");
        assert_eq!(d["db"], json!(reason), "{d}");
        assert_eq!(pids(&h).len(), 9, "{reason}");
        assert_eq!(h.executed(), 0);
        h.verify().await;
    }
}

#[tokio::test]
async fn a_failure_at_execution_fails_the_action_with_its_reason() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, three()).await;
    h.cluster.st().fail_next(FakeOp::Execute, Fault::Forbidden);
    let done = h.approve(&r.id).await.expect("approve");
    assert_status(&done, Status::Failed);
    assert_eq!(pids(&h).len(), 9);
    h.verify().await;
}

#[tokio::test]
async fn a_calm_database_is_blocked_at_submit_without_an_approval() {
    let c = cluster();
    c.st().database_mut(NS, POD).unwrap().backends.truncate(3);
    let h = H::on(c, &on()).await;
    let r = submit(&h, three()).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::TargetHealthy), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_measurement_that_cannot_connect_blocks_before_any_approval() {
    let c = cluster();
    c.st().database_mut(NS, POD).unwrap().refuse = Some(DbFailure::TlsRefused);
    let h = H::on(c, &on()).await;
    let r = submit(&h, three()).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::PreconditionUnknown), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn an_interrupted_purge_is_never_retried_and_recovery_records_it_unobservable() {
    let a = H::on(cluster(), &on()).await;
    let r = submit(&a, three()).await;
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let hash = r.action_hash.clone();
    let id = r.id.clone();
    let _inflight =
        tokio::spawn(async move { engine.decide(&operator(), &id, true, &hash, None).await });
    wait_record(&a, RecordType::ExecutionStarted).await;

    let b = a.crash_copy(a.head(), cluster(), Dur(0)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let got = b.get(&r.id).await;
    assert_status(&got, Status::Failed);
    assert!(
        has(&got, ReasonCode::ExecutionIndeterminate),
        "{:?}",
        codes(&got)
    );
    let data = result_record(&b, &r.id);
    assert_eq!(data["observed"]["observable"], json!(false), "{data}");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0, "never retried");
    b.verify().await;
}

#[tokio::test]
async fn stop_holds_an_approved_purge() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, three()).await;
    h.cluster.st().stop_configmaps.insert("guard-stop".into());
    let done = h.approve(&r.id).await;
    let after = h.get(&r.id).await;
    assert_ne!(after.status, Status::Executed, "{done:?}");
    assert!(has(&after, ReasonCode::StopEngaged), "{:?}", codes(&after));
    assert_eq!(pids(&h).len(), 9);
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn the_database_pod_is_read_without_its_owner() {
    // terminate_db_connections acts on sessions, not on the pod's controller: a pod whose owner
    // cannot be read (an operator's custom kind, or an owner gone) is still measured and acted on.
    let c = cluster();
    c.st()
        .statefulsets
        .retain(|s| s.meta.name != "orders-postgres");
    let h = H::on(c, &on()).await;
    let r = submit(&h, three()).await;
    assert_status(&r, Status::PendingApproval);
    let done = h.approve(&r.id).await.expect("approve");
    assert_status(&done, Status::Executed);
    assert_eq!(pids(&h), vec![104, 105, 106, 107, 108, 109]);
    h.verify().await;
}
