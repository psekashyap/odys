//! The fake cluster's PostgreSQL instances (lane D): the measurement a snapshot asks for, the pinned
//! termination with the same selection the real SQL makes, the dry-run count and outcome samples.
#![allow(clippy::unwrap_used, clippy::expect_used)]

use guard_core::action::{Target, TargetKind};
use guard_core::mutation::{ExecResult, Mutation};
use guard_core::policy::{Database, DbTls};
use guard_core::request::{DbSessionState, Params};
use guard_core::snapshot::{
    DbRead, GitopsDetect, PodFacts, SnapshotRequest, SnapshotResult, TargetState,
};
use guard_kube::fake::{FakeCluster, FakeOp, Fault};
use guard_kube::postgres::{Backend, DbFailure};
use guard_kube::{Cluster, ExecCtx};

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
        protected_users: vec!["replicator".into()],
    }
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

/// `shop/orders-postgres` with one pod and these sessions, `max_connections` 10.
fn cluster() -> FakeCluster {
    let c = FakeCluster::new();
    {
        let mut st = c.st();
        let pod = st.add_database("shop", "orders-postgres", 10);
        assert_eq!(pod, POD);
        let db = st.database_mut("shop", POD).unwrap();
        db.backends = vec![
            backend(101, "app", "idle in transaction", 600),
            backend(102, "app", "idle in transaction", 300),
            backend(103, "app", "idle in transaction", 30),
            backend(104, "replicator", "idle in transaction", 900),
            backend(105, "app", "active", 900),
            backend(106, "app", "idle in transaction", 120),
        ];
    }
    c
}

fn target() -> Target {
    Target {
        namespace: Some("shop".into()),
        kind: TargetKind::Pod,
        name: POD.into(),
    }
}

async fn pod(c: &FakeCluster, database: Option<Database>) -> PodFacts {
    let req = SnapshotRequest {
        target: target(),
        with_history: false,
        gitops: GitopsDetect::default(),
        database,
    };
    match c.snapshot(&req).await {
        SnapshotResult::Complete { snapshot } => match snapshot.target {
            TargetState::Pod(p) => *p,
            other => panic!("not a pod: {other:?}"),
        },
        SnapshotResult::Incomplete { what } => panic!("incomplete: {what}"),
    }
}

fn terminate(p: &PodFacts, max: i64) -> Mutation {
    Mutation::TerminateDb {
        namespace: "shop".into(),
        pod: POD.into(),
        pod_uid: p.uid.clone(),
        pod_ip: p.ip.clone().unwrap(),
        db: orders(),
        params: Params::TerminateDbConnections {
            database: None,
            user: None,
            state: DbSessionState::IdleInTransaction,
            min_duration_seconds: 60,
            max_connections: max,
        },
    }
}

fn pids(c: &FakeCluster) -> Vec<i32> {
    c.st()
        .database_mut("shop", POD)
        .unwrap()
        .backends
        .iter()
        .map(|b| b.pid)
        .collect()
}

#[tokio::test]
async fn a_snapshot_measures_only_when_asked() {
    let c = cluster();
    assert_eq!(pod(&c, None).await.db, None);
    assert_eq!(
        pod(&c, Some(orders())).await.db,
        Some(DbRead::Measured {
            connections: 6,
            max_connections: 10
        })
    );
    // A server that cannot be reached or authenticated is recorded by Guard's own code.
    c.st().database_mut("shop", POD).unwrap().refuse = Some(DbFailure::PasswordMethodRefused);
    assert_eq!(
        pod(&c, Some(orders())).await.db,
        Some(DbRead::Unmeasured {
            reason: "password_method_refused".into()
        })
    );
    // A pod that runs no database.
    c.st().add_deployment("shop", "web", 1);
    let web = c.st().pods_of("shop", "web")[0].clone();
    let req = SnapshotRequest {
        target: Target {
            namespace: Some("shop".into()),
            kind: TargetKind::Pod,
            name: web,
        },
        with_history: false,
        gitops: GitopsDetect::default(),
        database: Some(orders()),
    };
    let SnapshotResult::Complete { snapshot } = c.snapshot(&req).await else {
        panic!()
    };
    let TargetState::Pod(p) = snapshot.target else {
        panic!()
    };
    assert_eq!(
        p.db,
        Some(DbRead::Unmeasured {
            reason: "unreachable".into()
        })
    );
}

#[tokio::test]
async fn terminate_kills_the_selection_longest_first_and_spares_the_rest() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    let r = c.execute(&terminate(&p, 2), &ExecCtx::default()).await;
    assert_eq!(r, ExecResult::Ok { attempts: 1 });
    // 101 (600 s) and 102 (300 s) go; 106 (120 s) stays because of max_connections; 103 is too young,
    // 104 is protected, 105 is active.
    assert_eq!(pids(&c), vec![103, 104, 105, 106]);
}

#[tokio::test]
async fn a_dry_run_counts_and_kills_nothing() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    let a = c.dry_run(&terminate(&p, 20), &ExecCtx::default()).await;
    assert_eq!(a.would_select, Some(3));
    assert_eq!(a.http_status, None);
    assert_eq!(pids(&c).len(), 6);
}

#[tokio::test]
async fn a_replaced_pod_is_a_conflict_and_nothing_is_sent() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    let mut m = terminate(&p, 20);
    if let Mutation::TerminateDb { pod_uid, .. } = &mut m {
        *pod_uid = "another-uid".into();
    }
    let r = c.execute(&m, &ExecCtx::default()).await;
    let ExecResult::Error {
        reason,
        status_reason,
        ..
    } = r
    else {
        panic!("{r:?}")
    };
    assert_eq!(reason, "conflict");
    assert_eq!(status_reason.as_deref(), Some("PodChanged"));
    assert_eq!(pids(&c).len(), 6);
    // The IP is pinned too.
    let mut m = terminate(&p, 20);
    if let Mutation::TerminateDb { pod_ip, .. } = &mut m {
        *pod_ip = "10.9.9.9".into();
    }
    assert!(matches!(
        c.execute(&m, &ExecCtx::default()).await,
        ExecResult::Error { .. }
    ));
    assert_eq!(pids(&c).len(), 6);
}

#[tokio::test]
async fn a_refused_connection_sends_nothing() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    c.st().database_mut("shop", POD).unwrap().refuse = Some(DbFailure::TlsVerificationFailed);
    let r = c.execute(&terminate(&p, 20), &ExecCtx::default()).await;
    assert_eq!(r, DbFailure::TlsVerificationFailed.exec_result());
    assert_eq!(pids(&c).len(), 6);
}

#[tokio::test]
async fn scripted_faults_keep_their_meaning() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    c.st().fail_next(FakeOp::Execute, Fault::Unreachable);
    assert!(matches!(
        c.execute(&terminate(&p, 20), &ExecCtx::default()).await,
        ExecResult::Error { ref reason, .. } if reason == "unreachable"
    ));
    assert_eq!(pids(&c).len(), 6);
    // The connection broke after the statement went out, and it ran.
    c.st().fail_next(FakeOp::Execute, Fault::ServerErrorLanded);
    assert!(matches!(
        c.execute(&terminate(&p, 20), &ExecCtx::default()).await,
        ExecResult::Indeterminate { .. }
    ));
    assert_eq!(pids(&c), vec![103, 104, 105]);
}

#[tokio::test]
async fn samples_count_connections_until_the_pod_is_replaced() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    let m = terminate(&p, 20);
    let s = c.sample_database(&m).await.unwrap().unwrap();
    assert_eq!(s.db_connections, Some(6));
    assert_eq!(s.db_max_connections, Some(10));
    // saturation_percent 80 of the entry in the mutation, against max_connections 10.
    assert_eq!(s.db_threshold, Some(8));
    c.execute(&m, &ExecCtx::default()).await;
    let s = c.sample_database(&m).await.unwrap().unwrap();
    assert_eq!(s.db_connections, Some(3));
    // Another pod now: the database Guard acted on is gone.
    c.st().pod_mut("shop", POD).unwrap().uid = "replaced".into();
    assert_eq!(c.sample_database(&m).await.unwrap(), None);
    // Not a database mutation.
    assert!(
        c.sample_database(&Mutation::EvictPod {
            namespace: "shop".into(),
            name: POD.into(),
            uid: "x".into(),
            grace_period_seconds: None,
            evict: true,
        })
        .await
        .is_err()
    );
}

#[tokio::test]
async fn an_interrupted_termination_cannot_be_observed() {
    let c = cluster();
    let p = pod(&c, Some(orders())).await;
    let v = c.observe_interrupted(&terminate(&p, 20)).await.unwrap();
    assert_eq!(v["target"], "database");
    assert_eq!(v["observable"], false);
}
