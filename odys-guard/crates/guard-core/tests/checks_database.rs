//! terminate_db_connections (Phase 2, lane D), behind `experimental.terminate_db_connections`: the
//! registry and `max_terminate` at stage 2, the measured saturation at stage 4, the mutation built
//! from the commit snapshot and the registry entry, and the outcome baseline.

mod checks_support;

use checks_support::*;
use guard_core::action::{ActionName, TargetKey};
use guard_core::health::outcome_baseline;
use guard_core::mutation::Mutation;
use guard_core::policy::{Database, DbTls, Policy};
use guard_core::preconditions::{Findings, live_checks, plan_mutation, static_checks};
use guard_core::reason::ReasonCode;
use guard_core::request::{DbSessionState, Params, SignalType};
use guard_core::snapshot::{
    DbRead, OwnerKind, PodFacts, PodOwner, PodProblems, Snapshot, SnapshotRequest, TargetState,
};

const ID: &str = "act_01JFQ0000000000000000000DB";
const TDC: ActionName = ActionName::TerminateDbConnections;
const DB_POD: &str = "orders-postgres-0";

fn orders() -> Database {
    Database {
        name: "orders".into(),
        namespace: NS.into(),
        pod: DB_POD.into(),
        port: 5432,
        credentials: "orders".into(),
        tls: DbTls::Require,
        server_name: Some("orders-postgres.shop.svc".into()),
        saturation_percent: 80,
        max_terminate: 20,
        protected_users: vec!["replicator".into()],
    }
}

/// The switch on and `orders` registered.
fn on() -> Policy {
    let mut p = policy();
    p.experimental.terminate_db_connections = true;
    p.databases = vec![orders()];
    p
}

fn params(max: i64) -> Params {
    Params::TerminateDbConnections {
        database: Some("orders".into()),
        user: Some("app".into()),
        state: DbSessionState::IdleInTransaction,
        min_duration_seconds: 60,
        max_connections: max,
    }
}

/// The healthy PostgreSQL pod of a StatefulSet, measured at `connections` of 100.
fn db_pod(connections: i64) -> PodFacts {
    PodFacts {
        namespace: NS.into(),
        name: DB_POD.into(),
        uid: "uid-pg".into(),
        ip: Some("10.0.0.9".into()),
        ready: true,
        problems: PodProblems::default(),
        owner: PodOwner::Workload {
            kind: OwnerKind::StatefulSet,
            name: "orders-postgres".into(),
            uid: "uid-sts".into(),
        },
        owner_facts: None,
        pdbs: vec![],
        db: Some(DbRead::Measured {
            connections,
            max_connections: 100,
        }),
    }
}

fn live(p: &Policy, params: &Params, s: &Snapshot) -> Findings {
    live_checks(p, TDC, params, None, s, NOW).0
}

fn only(f: &Findings) -> Vec<ReasonCode> {
    codes(f)
        .into_iter()
        .filter(|c| *c != ReasonCode::ApprovalRequired)
        .collect()
}

fn detail_reason(f: &Findings, code: ReasonCode) -> Option<String> {
    f.deny
        .iter()
        .chain(f.block.iter())
        .find(|r| r.code == code)
        .and_then(|r| r.detail.as_ref())
        .and_then(|d| d.get("reason"))
        .and_then(|v| v.as_str())
        .map(str::to_string)
}

#[test]
fn the_switch_off_refuses_at_every_stage() {
    let mut p = on();
    p.experimental.terminate_db_connections = false;
    let f = live(&p, &params(5), &pod(db_pod(90)));
    assert_eq!(only(&f), vec![ReasonCode::ActionNotPermitted]);
    let req = request(TDC, Some(pod_target(DB_POD)), params(5));
    assert!(
        static_checks(&p, &req, GUARD_NS)
            .deny
            .iter()
            .any(|r| r.code == ReasonCode::ActionNotPermitted)
    );
    assert!(plan_mutation(&p, TDC, &params(5), &pod(db_pod(90)), NOW, ID).is_err());
}

#[test]
fn a_saturated_registered_database_passes_and_keys_on_the_pod() {
    let (f, facts) = live_checks(&on(), TDC, &params(5), None, &pod(db_pod(80)), NOW);
    assert!(f.is_clear(), "{f:#?}");
    assert_eq!(
        facts.target_key,
        Some(TargetKey::of(Some(NS), "Pod", DB_POD))
    );
    assert_eq!(facts.pins.uid.as_deref(), Some("uid-pg"));
    assert_eq!(facts.pods_affected, 0);
}

#[test]
fn below_the_threshold_is_target_healthy() {
    // 79 of 100 at 80 %: the threshold is 80.
    let f = live(&on(), &params(5), &pod(db_pod(79)));
    assert_eq!(only(&f), vec![ReasonCode::TargetHealthy]);
    let r = &f.block[0];
    assert_eq!(r.rule.as_deref(), Some("databases[0].saturation_percent"));
    let d = r.detail.as_ref().expect("detail");
    assert_eq!(d["connections"], 79);
    assert_eq!(d["threshold"], 80);
    assert_eq!(d["max_connections"], 100);
}

#[test]
fn the_threshold_rounds_up() {
    let mut p = on();
    p.databases[0].saturation_percent = 33;
    // ceil(100 * 33 / 100) = 33; ceil(10 * 33 / 100) = 4.
    let mut s = db_pod(3);
    s.db = Some(DbRead::Measured {
        connections: 3,
        max_connections: 10,
    });
    assert_eq!(
        only(&live(&p, &params(5), &pod(s.clone()))),
        vec![ReasonCode::TargetHealthy]
    );
    s.db = Some(DbRead::Measured {
        connections: 4,
        max_connections: 10,
    });
    assert!(only(&live(&p, &params(5), &pod(s))).is_empty());
}

#[test]
fn an_unregistered_pod_is_denied_at_both_stages() {
    let mut p = on();
    p.databases[0].pod = "other-0".into();
    let f = live(&p, &params(5), &pod(db_pod(90)));
    assert_eq!(only(&f), vec![ReasonCode::DatabaseNotRegistered]);
    let req = request(TDC, Some(pod_target(DB_POD)), params(5));
    let s2 = static_checks(&p, &req, GUARD_NS);
    assert_eq!(
        s2.deny.iter().map(|r| r.code).collect::<Vec<_>>(),
        vec![ReasonCode::DatabaseNotRegistered]
    );
    assert!(plan_mutation(&p, TDC, &params(5), &pod(db_pod(90)), NOW, ID).is_err());
}

#[test]
fn max_connections_above_max_terminate_is_out_of_bounds_at_both_stages() {
    let p = on();
    let f = live(&p, &params(21), &pod(db_pod(90)));
    assert_eq!(only(&f), vec![ReasonCode::ParamOutOfBounds]);
    assert_eq!(
        f.deny[0].rule.as_deref(),
        Some("databases[0].max_terminate")
    );
    let req = request(TDC, Some(pod_target(DB_POD)), params(21));
    let s2 = static_checks(&p, &req, GUARD_NS);
    assert_eq!(
        s2.deny.iter().map(|r| r.code).collect::<Vec<_>>(),
        vec![ReasonCode::ParamOutOfBounds]
    );
    assert_eq!(
        s2.deny[0].rule.as_deref(),
        Some("databases[0].max_terminate")
    );
    // At the bound it passes.
    let req = request(TDC, Some(pod_target(DB_POD)), params(20));
    assert!(static_checks(&p, &req, GUARD_NS).deny.is_empty());
    assert!(only(&live(&p, &params(20), &pod(db_pod(90)))).is_empty());
}

#[test]
fn a_database_guard_could_not_measure_is_precondition_unknown() {
    let mut s = db_pod(90);
    s.db = None;
    let f = live(&on(), &params(5), &pod(s.clone()));
    assert_eq!(only(&f), vec![ReasonCode::PreconditionUnknown]);
    assert_eq!(
        detail_reason(&f, ReasonCode::PreconditionUnknown).as_deref(),
        Some("db_unmeasured")
    );

    s.db = Some(DbRead::Unmeasured {
        reason: "tls_verification_failed".into(),
    });
    let f = live(&on(), &params(5), &pod(s.clone()));
    assert_eq!(only(&f), vec![ReasonCode::PreconditionUnknown]);
    assert_eq!(
        detail_reason(&f, ReasonCode::PreconditionUnknown).as_deref(),
        Some("db_unreadable")
    );
    assert_eq!(
        f.block[0].detail.as_ref().expect("detail")["db"],
        "tls_verification_failed"
    );

    // Counts that make no sense are not relied on.
    s.db = Some(DbRead::Measured {
        connections: 5,
        max_connections: 0,
    });
    assert_eq!(
        only(&live(&on(), &params(5), &pod(s))),
        vec![ReasonCode::PreconditionUnknown]
    );
}

#[test]
fn a_pod_without_an_ip_is_precondition_unknown() {
    let mut s = db_pod(90);
    s.ip = None;
    let f = live(&on(), &params(5), &pod(s));
    assert_eq!(only(&f), vec![ReasonCode::PreconditionUnknown]);
    assert_eq!(
        detail_reason(&f, ReasonCode::PreconditionUnknown).as_deref(),
        Some("pod_ip_unknown")
    );
}

#[test]
fn a_saturation_signal_is_checked_against_the_measurement() {
    let claim = evidence(vec![signal(SignalType::DbConnectionsSaturated, Some(1))]);
    let (f, _) = live_checks(&on(), TDC, &params(5), Some(&claim), &pod(db_pod(90)), NOW);
    assert!(f.is_clear(), "{f:#?}");
    let mut p = on();
    // Saturated only from 95: the claim contradicts the measurement.
    p.databases[0].saturation_percent = 95;
    let (f, _) = live_checks(&p, TDC, &params(5), Some(&claim), &pod(db_pod(90)), NOW);
    assert!(
        f.block
            .iter()
            .any(|r| r.code == ReasonCode::EvidenceContradicted),
        "{f:#?}"
    );
}

#[test]
fn the_plan_carries_the_commit_pod_and_the_registry_entry() {
    let m = plan_mutation(&on(), TDC, &params(5), &pod(db_pod(90)), NOW, ID).expect("plan");
    assert_eq!(
        m,
        Mutation::TerminateDb {
            namespace: NS.into(),
            pod: DB_POD.into(),
            pod_uid: "uid-pg".into(),
            pod_ip: "10.0.0.9".into(),
            db: orders(),
            params: params(5),
        }
    );
    assert_eq!(m.namespace(), Some(NS));
    assert!(!guard_core::preconditions::has_compensation(&m));
}

#[test]
fn the_plan_refuses_a_pod_without_an_ip() {
    let mut s = db_pod(90);
    s.ip = None;
    let r = plan_mutation(&on(), TDC, &params(5), &pod(s), NOW, ID).expect_err("refused");
    assert_eq!(r.code, ReasonCode::PreconditionUnknown);
}

#[test]
fn the_outcome_baseline_of_a_database_is_its_connection_count() {
    let t = TargetState::Pod(Box::new(db_pod(90)));
    let h = outcome_baseline(&t, Some(&orders())).expect("baseline");
    assert_eq!(h.db_connections, Some(90));
    assert_eq!(h.db_max_connections, Some(100));
    // saturation_percent 80 of max_connections 100: the verdict compares against 80.
    assert_eq!(h.db_threshold, Some(80));
    assert_eq!(h.desired, None);
    // Without the registry entry recorded in the mutation there is no threshold, so no baseline.
    assert_eq!(outcome_baseline(&t, None), None);
}

#[test]
fn snapshot_facts_round_trip_and_old_snapshots_still_read() {
    let s = pod(db_pod(42));
    let v = serde_json::to_value(&s).expect("json");
    assert_eq!(
        v["target"]["db"],
        serde_json::json!({"state": "measured", "connections": 42, "max_connections": 100})
    );
    let back: Snapshot = serde_json::from_value(v.clone()).expect("read");
    assert_eq!(back, s);
    // A pod snapshot of another action carries no `db` and reads as `None`.
    let mut plain = v;
    plain["target"]
        .as_object_mut()
        .expect("object")
        .remove("db");
    let back: Snapshot = serde_json::from_value(plain).expect("read");
    let TargetState::Pod(p) = back.target else {
        panic!("pod")
    };
    assert_eq!(p.db, None);

    let req = SnapshotRequest {
        target: pod_target(DB_POD),
        with_history: false,
        gitops: Default::default(),
        database: Some(orders()),
    };
    let v = serde_json::to_value(&req).expect("json");
    let back: SnapshotRequest = serde_json::from_value(v).expect("read");
    assert_eq!(back, req);
}
