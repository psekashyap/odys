//! Lane D on kind: terminate_db_connections against real PostgreSQL 17 servers (fixtures/postgres.yaml),
//! with `experimental.terminate_db_connections` on in the fixture policy. TLS with a generated CA,
//! SCRAM for Guard's role (a member of pg_signal_backend, pg_read_all_stats and
//! pg_use_reserved_connections), a protected user, a superuser session, a client pod holding
//! idle-in-transaction sessions and a filler pod that takes every ordinary connection slot. Black-box: the agent API,
//! the `guard` CLI on the admin listener, kubectl, and psql in the client pod. Only with `GUARD_E2E=1`
//! and the `postgres` feature, in name order with `--test-threads=1`.

use anyhow::{Result, ensure};
use guard_e2e::*;
use serde_json::{Value, json};
use std::time::{Duration, Instant};

const MIN: Duration = Duration::from_secs(60);

async fn connect(scenario: &str) -> Result<Option<E2e>> {
    let Some(e) = start(scenario).await? else {
        return Ok(None);
    };
    if !e.has_postgres() {
        eprintln!("{scenario}: skipped (GUARD_FEATURES has no `postgres`)");
        return Ok(None);
    }
    Ok(Some(e))
}

fn expect(a: &HttpAnswer, want_status: &str, code: &str) -> Result<()> {
    ensure!(
        a.status == 200 && status(&a.body) == want_status && reasons(&a.body).contains(code),
        "want {want_status} with {code}: {}",
        show(a)
    );
    Ok(())
}

fn count(rows: &[String], row: &str) -> usize {
    rows.iter().filter(|r| r.as_str() == row).count()
}

/// A pod that is no registered database is refused by name, and a `max_connections` above the entry's
/// `max_terminate` is out of bounds: both before Guard opens any connection.
#[tokio::test]
async fn db1_unregistered_pods_and_oversized_purges_are_denied() -> Result<()> {
    let Some(e) = connect("db1").await? else {
        return Ok(());
    };
    let web = e.pods_of("web").await?;
    ensure!(!web.is_empty(), "no web pods");
    let a = e
        .submit(Who::Agent, &e.db_body(&web[0].0, json!({}), false))
        .await?;
    expect(&a, "denied", "database_not_registered")?;

    let a = e
        .submit(
            Who::Agent,
            &e.db_body("pg-0", json!({"max_connections": 11}), false),
        )
        .await?;
    expect(&a, "denied", "param_out_of_bounds")?;
    Ok(())
}

/// Guard refuses an MD5 password exchange before it sends the password, and a server whose certificate
/// does not carry the registered `server_name`: the measurement fails, so the request is blocked with
/// the database's reason and nothing is terminated.
#[tokio::test]
async fn db2_md5_and_a_wrong_server_name_are_refused_before_anything_is_sent() -> Result<()> {
    let Some(e) = connect("db2").await? else {
        return Ok(());
    };
    for (pod, why) in [
        ("pg-1", "password_method_refused"),
        ("pg-2", "tls_verification_failed"),
    ] {
        let a = e
            .submit_when_free(Who::Agent, &e.db_body(pod, json!({}), false), 2 * MIN)
            .await?;
        expect(&a, "blocked", "precondition_unknown")?;
        ensure!(
            reason_detail(&a.body, "precondition_unknown", "db") == Some(&json!(why)),
            "{pod}: {}",
            a.body
        );
    }
    Ok(())
}

/// The whole path on pg-0: a calm database is left alone; once the clients saturate it, a dry run
/// counts what it would select; the real request waits for an operator, then terminates the five
/// longest idle-in-transaction `app` sessions and nothing else, and the outcome, measured on the
/// database, is `improved`. The protected `keeper` sessions and the superuser's are idle in transaction
/// and older than every `app` session, so only the SQL's exclusions keep them out of the five longest;
/// the active query is excluded by its state.
#[tokio::test]
async fn db3_a_saturated_database_is_purged_after_approval_and_verified() -> Result<()> {
    let Some(e) = connect("db3").await? else {
        return Ok(());
    };
    e.pg_clients(0).await?;
    let params = json!({"max_connections": 5, "min_duration_seconds": 1});
    let a = e
        .submit_when_free(
            Who::Agent,
            &e.db_body("pg-0", params.clone(), false),
            2 * MIN,
        )
        .await?;
    expect(&a, "blocked", "target_healthy")?;

    e.pg_clients(1).await?;
    // The clients connect in the background: dry runs until the database is saturated.
    let end = Instant::now() + 2 * MIN;
    let dry = loop {
        let a = e
            .submit(Who::Agent, &e.db_body("pg-0", params.clone(), true))
            .await?;
        if reasons(&a.body).contains("dry_run")
            && reason_detail(&a.body, "dry_run", "would_select") == Some(&json!(5))
        {
            break a;
        }
        ensure!(Instant::now() < end, "never saturated: {}", show(&a));
        tokio::time::sleep(Duration::from_secs(3)).await;
    };
    ensure!(status(&dry.body) == "blocked", "{}", show(&dry));
    let before = e.pg_sessions().await?;
    ensure!(
        count(&before, "app,idle in transaction") == 8
            && count(&before, "keeper,idle in transaction") == 2
            && count(&before, "postgres,idle in transaction") == 1
            && count(&before, "app,active") == 1,
        "sessions before: {before:?}"
    );

    let a = e
        .submit_when_free(Who::Agent, &e.db_body("pg-0", params, false), 2 * MIN)
        .await?;
    ensure!(
        a.status == 202 && status(&a.body) == "pending_approval",
        "{}",
        show(&a)
    );
    ensure!(e.pg_sessions().await? == before, "nothing before approval");
    let id = id(&a.body)?;
    let out = e
        .approve(Who::Operator, &id, &action_hash(&a.body)?)
        .await?;
    ensure!(out.ok(), "approve: {}", out.stderr);
    let done = e.wait_closed(Who::Agent, &id, 2 * MIN).await?;
    ensure!(status(&done) == "executed", "{done}");

    let after = e.pg_sessions().await?;
    ensure!(
        count(&after, "app,idle in transaction") == 3
            && count(&after, "keeper,idle in transaction") == 2
            && count(&after, "postgres,idle in transaction") == 1
            && count(&after, "app,active") == 1,
        "sessions after: {after:?}"
    );

    let done = e.wait_outcome(Who::Agent, &id, 3 * MIN).await?;
    let at = |p: &str| done.pointer(p).cloned().unwrap_or(Value::Null);
    ensure!(at("/outcome/verdict") == json!("improved"), "{done}");
    ensure!(
        at("/outcome/before/db_connections").as_i64().unwrap_or(0) >= 10,
        "{done}"
    );
    e.pg_clients(0).await?;
    Ok(())
}

/// A full instance: the filler takes every ordinary slot of pg-0, so an ordinary role cannot log in
/// (53300), yet Guard measures and acts through its reserved slot. The pending approval survives a
/// restart of Guard; once approved, the ten longest idle sessions are terminated, the database is
/// below its threshold again and the outcome is `improved`.
#[tokio::test]
async fn db4_a_full_instance_is_purged_through_the_reserved_slot_after_a_restart() -> Result<()> {
    let Some(e) = connect("db4").await? else {
        return Ok(());
    };
    e.pg_clients(0).await?;
    e.pg_scale("pg-filler", 1).await?;
    // Full: 15 ordinary sessions (the filler's, plus any an earlier scenario's client left behind
    // that the server has not noticed is gone yet).
    let ordinary = |s: &[String]| s.iter().filter(|r| !r.starts_with("postgres,")).count();
    let end = Instant::now() + 2 * MIN;
    let full = loop {
        let s = e.pg_sessions_from("pg-filler").await?;
        if ordinary(&s) == 15 && count(&s, "app,idle") >= 10 {
            break s;
        }
        ensure!(Instant::now() < end, "never full: {s:?}");
        tokio::time::sleep(Duration::from_secs(3)).await;
    };
    let refused = e.pg_psql("pg-filler", "app", "orders", "SELECT 1").await?;
    ensure!(
        !refused.ok()
            && refused
                .stderr
                .contains("remaining connection slots are reserved"),
        "an ordinary login should be refused: {} {}",
        refused.stdout,
        refused.stderr
    );

    let params = json!({"state": "idle", "max_connections": 10, "min_duration_seconds": 1});
    let a = e
        .submit_when_free(Who::Agent, &e.db_body("pg-0", params, false), 2 * MIN)
        .await?;
    ensure!(
        a.status == 202 && status(&a.body) == "pending_approval",
        "{}",
        show(&a)
    );
    let id = id(&a.body)?;
    let hash = action_hash(&a.body)?;

    e.h.restart_guard().await?;
    let pending = e.action(Who::Agent, &id).await?;
    ensure!(status(&pending) == "pending_approval", "{pending}");
    ensure!(
        e.pg_sessions_from("pg-filler").await? == full,
        "nothing before approval"
    );

    let out = e.approve(Who::Operator, &id, &hash).await?;
    ensure!(out.ok(), "approve: {}", out.stderr);
    let done = e.wait_closed(Who::Agent, &id, 2 * MIN).await?;
    ensure!(status(&done) == "executed", "{done}");
    let after = e.pg_sessions_from("pg-filler").await?;
    ensure!(
        ordinary(&after) == 5 && count(&after, "app,idle") == count(&full, "app,idle") - 10,
        "sessions after: {after:?}"
    );
    let ok = e.pg_psql("pg-filler", "app", "orders", "SELECT 1").await?;
    ensure!(ok.ok(), "an ordinary login works again: {}", ok.stderr);

    let done = e.wait_outcome(Who::Agent, &id, 3 * MIN).await?;
    let at = |p: &str| done.pointer(p).cloned().unwrap_or(Value::Null);
    ensure!(at("/outcome/verdict") == json!("improved"), "{done}");
    ensure!(at("/outcome/before/db_threshold") == json!(10), "{done}");
    e.pg_scale("pg-filler", 0).await?;
    Ok(())
}

/// With terminate_db_connections enabled, Guard still holds no way into a pod: its ServiceAccount
/// cannot create or get `pods/exec` (nor attach or port-forward) anywhere, and its start-up self-check
/// reported no forbidden permission.
#[tokio::test]
async fn db5_guard_has_no_exec_permission_with_the_database_action_on() -> Result<()> {
    let Some(e) = connect("db5").await? else {
        return Ok(());
    };
    let sa = format!(
        "system:serviceaccount:{}:{}",
        e.h.cfg.guard_namespace, e.h.cfg.guard_service_account
    );
    let as_guard = format!("--as={sa}");
    // The identity is right: Guard reads pods in the allowed namespace.
    let control =
        e.h.kubectl(&["auth", "can-i", "get", "pods", &as_guard, "-n", "guard-e2e"])
            .await?;
    ensure!(
        control.stdout.trim() == "yes",
        "{sa} cannot read pods: {}",
        control.stderr
    );
    // `can-i get pods/exec` would ask about a pod named `exec`: the subresource is a flag.
    for (verb, sub) in [
        ("create", "exec"),
        ("get", "exec"),
        ("create", "attach"),
        ("get", "attach"),
        ("create", "portforward"),
        ("get", "portforward"),
    ] {
        for scope in [vec!["-n", "guard-e2e"], vec!["-A"]] {
            let mut args = vec![
                "auth",
                "can-i",
                verb,
                "pods",
                "--subresource",
                sub,
                as_guard.as_str(),
            ];
            args.extend(scope.iter().copied());
            let out = e.h.kubectl(&args).await?;
            ensure!(
                out.stdout.trim() == "no",
                "{verb} pods/{sub} {scope:?}: {} {}",
                out.stdout,
                out.stderr
            );
        }
    }
    let logs =
        e.h.kubectl(&[
            "-n",
            &e.h.cfg.guard_namespace,
            "logs",
            "-l",
            "app.kubernetes.io/name=odys-guard",
            "--tail=-1",
        ])
        .await?;
    ensure!(logs.ok(), "logs: {}", logs.stderr);
    ensure!(
        !logs.stdout.contains("a permission it must never have"),
        "the self-check found a forbidden permission"
    );
    Ok(())
}
