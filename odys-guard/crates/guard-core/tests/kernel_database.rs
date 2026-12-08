//! terminate_db_connections through the kernel: the measurement request, the approval floor, the
//! commit re-check (measurement, pins, registry) and the outcome baseline.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::UnixMillis;
use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::mutation::Mutation;
use guard_core::policy::{Database, DbTls, Policy};
use guard_core::reason::{ReasonCode as C, Status};
use guard_core::request::{DbSessionState, Params};
use guard_core::snapshot::*;

const POD: &str = "orders-postgres-0";

fn orders() -> Database {
    Database {
        name: "orders".into(),
        namespace: "shop".into(),
        pod: POD.into(),
        port: 5432,
        credentials: "orders".into(),
        tls: DbTls::Require,
        server_name: Some("orders-postgres.shop.svc".into()),
        saturation_percent: 80,
        max_terminate: 20,
        protected_users: vec![],
    }
}

fn db_policy() -> Policy {
    let mut p = policy();
    p.experimental.terminate_db_connections = true;
    p.databases = vec![orders()];
    p
}

fn target() -> Target {
    Target {
        namespace: Some("shop".into()),
        kind: TargetKind::Pod,
        name: POD.into(),
    }
}

fn terminate(now: i64) -> guard_core::request::ValidatedRequest {
    let mut r = request(
        agent(),
        ActionName::TerminateDbConnections,
        target(),
        Params::TerminateDbConnections {
            database: None,
            user: None,
            state: DbSessionState::IdleInTransaction,
            min_duration_seconds: 60,
            max_connections: 5,
        },
        now,
    );
    // The signal Guard can check against its own measurement.
    if let guard_core::request::EvidenceCheck::Valid { evidence } = &mut r.evidence {
        evidence.signals[0].ty = guard_core::request::SignalType::DbConnectionsSaturated;
        evidence.signals[0].value = None;
    }
    r
}

fn db_snap(uid: &str, connections: i64, now: i64) -> SnapshotResult {
    SnapshotResult::Complete {
        snapshot: Snapshot {
            read_at: UnixMillis(now),
            namespace: Some(NamespaceState::Active),
            target: TargetState::Pod(Box::new(PodFacts {
                namespace: "shop".into(),
                name: POD.into(),
                uid: uid.into(),
                ip: Some("10.0.0.9".into()),
                ready: true,
                problems: PodProblems::default(),
                owner: PodOwner::Unmanaged,
                owner_facts: None,
                pdbs: vec![],
                db: Some(DbRead::Measured {
                    connections,
                    max_connections: 100,
                }),
            })),
        },
    }
}

#[test]
fn the_snapshot_request_names_the_registered_database() {
    let mut s = Shell::new(db_policy());
    let id = s.new_id();
    let guard_core::kernel::Received::Record(b) = s.k.receive(&id, &terminate(T0), None, s.now)
    else {
        panic!()
    };
    s.write(*b);
    let sr = s.k.snapshot_request(&id).unwrap();
    assert_eq!(sr.target, target());
    assert_eq!(sr.database, Some(orders()));

    // Another action on the same pod measures nothing.
    let id = s.new_id();
    let del = request(
        agent(),
        ActionName::DeletePod,
        target(),
        Params::DeletePod {
            grace_period_seconds: None,
        },
        T0,
    );
    let guard_core::kernel::Received::Record(b) = s.k.receive(&id, &del, None, s.now) else {
        panic!()
    };
    s.write(*b);
    assert_eq!(s.k.snapshot_request(&id).unwrap().database, None);
}

#[test]
fn an_unregistered_pod_is_denied_before_anything_is_measured() {
    let mut p = db_policy();
    p.databases[0].pod = "other-0".into();
    let mut s = Shell::new(p);
    let id = s.new_id();
    let guard_core::kernel::Received::Record(b) = s.k.receive(&id, &terminate(T0), None, s.now)
    else {
        panic!()
    };
    s.write(*b);
    assert!(s.k.snapshot_request(&id).is_none());
}

#[test]
fn approved_and_committed_with_the_commit_pod_and_a_connection_baseline() {
    let mut s = Shell::new(db_policy());
    let id = s.submit(&terminate(T0), &db_snap("uid-pg", 90, T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    assert!(s.codes(&id).contains(&C::ApprovalRequired));
    s.advance(1_000);
    let now = s.now.0;
    assert_eq!(
        s.decide(&id, &operator(), true, &db_snap("uid-pg", 88, now)),
        Ok(true)
    );
    assert_eq!(s.status(&id), Some(Status::Executed));
    let Some(Mutation::TerminateDb {
        pod_uid,
        pod_ip,
        db,
        ..
    }) = s.k.started_mutation(&id)
    else {
        panic!("no TerminateDb mutation")
    };
    assert_eq!(pod_uid, "uid-pg");
    assert_eq!(pod_ip, "10.0.0.9");
    assert_eq!(db, orders());
    let plan = s.k.outcome_plan(&id).unwrap();
    assert_eq!(plan.target, target());
    assert_eq!(plan.before.db_connections, Some(88));
    assert_eq!(plan.before.db_max_connections, Some(100));
    assert_eq!(
        plan.before.db_threshold,
        Some(80),
        "saturation_percent of the recorded entry"
    );
    s.assert_replay_matches();
}

#[test]
fn the_commit_re_check_refuses_a_replaced_pod_a_calmer_database_and_a_removed_entry() {
    // The pod was replaced after the approval: the pinned UID differs.
    let mut s = Shell::new(db_policy());
    let id = s.submit(&terminate(T0), &db_snap("uid-pg", 90, T0));
    assert_eq!(
        s.decide(&id, &operator(), true, &db_snap("uid-pg-2", 90, T0)),
        Ok(false)
    );
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::TargetChanged]);

    // The connections fell below the threshold before the commit.
    let mut s = Shell::new(db_policy());
    let id = s.submit(&terminate(T0), &db_snap("uid-pg", 90, T0));
    assert_eq!(
        s.decide(&id, &operator(), true, &db_snap("uid-pg", 10, T0)),
        Ok(false)
    );
    assert_eq!(s.status(&id), Some(Status::Blocked));
    // The saturation signal is now contradicted as well.
    assert!(s.codes(&id).contains(&C::TargetHealthy));

    // The policy no longer registers the database at the commit.
    let mut s = Shell::new(db_policy());
    let id = s.submit(&terminate(T0), &db_snap("uid-pg", 90, T0));
    let mut p = db_policy();
    p.databases.clear();
    s.load(&p);
    assert_eq!(
        s.decide(&id, &operator(), true, &db_snap("uid-pg", 90, T0)),
        Ok(false)
    );
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert!(s.codes(&id).contains(&C::DatabaseNotRegistered));
    s.assert_replay_matches();
}

#[test]
fn a_dry_run_plans_the_termination_and_reports_only_the_count() {
    let mut s = Shell::new(db_policy());
    let mut req = terminate(T0);
    req.dry_run = true;
    let id = s.new_id();
    let guard_core::kernel::Received::Record(b) = s.k.receive(&id, &req, None, s.now) else {
        panic!()
    };
    s.write(*b);
    let snap = db_snap("uid-pg", 90, T0);
    let guard_core::kernel::Evaluated::DryRun { record, mutation } =
        s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx())
    else {
        panic!("not a dry run")
    };
    assert!(matches!(*mutation, Mutation::TerminateDb { .. }));
    s.write(*record);
    let answer = guard_core::mutation::DryRunAnswer {
        http_status: None,
        status_reason: None,
        causes: vec![],
        would_select: Some(3),
    };
    let b = s.k.finish_dry_run(&id, &answer, s.now);
    s.write(b);
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Blocked);
    let dry = r.reasons.iter().find(|x| x.code == C::DryRun).unwrap();
    assert_eq!(dry.detail.as_ref().unwrap()["would_select"], 3);
    assert!(
        dry.message.contains("terminated nothing"),
        "{}",
        dry.message
    );
    s.assert_replay_matches();
}
