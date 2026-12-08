//! Lane C on kind: StatefulSets and DaemonSets (fixtures/workloads-lane-c.yaml), with
//! `experimental.statefulset_daemonset` on in the fixture policy. Black-box, like scenarios.rs: the
//! agent API, the `guard` CLI on the admin listener, kubectl reads. Only with `GUARD_E2E=1`, in name
//! order with `--test-threads=1`.

use anyhow::{Result, ensure};
use guard_e2e::*;
use serde_json::{Value, json};
use std::time::Duration;

const MIN: Duration = Duration::from_secs(60);

/// Restart of a crash-looping workload of `kind` runs automatically: `restartedAt` changes in the
/// cluster, one pre and one post record, an outcome.
async fn restart_runs(e: &E2e, kind: &str, kubectl_kind: &str, name: &str) -> Result<()> {
    let before = e.restarted_at_of(kubectl_kind, name).await?;
    let pods_before = e.pods_of(name).await?;
    let head = e.audit_head().await?;
    let body = e.body_for(Who::Agent, "restart", kind, name, json!({}));
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        a.status == 200 && status(&a.body) == "executed",
        "restart {kind}/{name}: {}",
        show(&a)
    );
    let id = id(&a.body)?;
    let after = e.restarted_at_of(kubectl_kind, name).await?;
    ensure!(
        after.is_some() && after != before,
        "restartedAt of {kind}/{name} did not change: {before:?} -> {after:?}"
    );
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    let verdict = done
        .pointer("/outcome/verdict")
        .and_then(Value::as_str)
        .unwrap_or("");
    ensure!(
        ["improved", "no_change", "worsened", "unknown"].contains(&verdict),
        "outcome verdict {verdict}"
    );
    ensure!(
        done.pointer("/outcome/before")
            .is_some_and(Value::is_object),
        "no before snapshot: {done}"
    );
    let pods_after = e.pods_of(name).await?;
    eprintln!(
        "{kind}/{name}: verdict {verdict}; pods replaced: {}",
        pods_before
            .iter()
            .filter(|p| !pods_after.contains(p))
            .count()
    );
    let recs = e.audit_since(head).await?;
    ensure!(
        records_of(&recs, &id, "execution_started").len() == 1,
        "one execution_started for {id}"
    );
    ensure!(
        records_of(&recs, &id, "execution_result").len() == 1,
        "one execution_result for {id}"
    );
    ensure!(
        !records_of(&recs, &id, "outcome").is_empty(),
        "no outcome record for {id}"
    );
    Ok(())
}

#[tokio::test]
async fn c01_restart_of_a_crash_looping_statefulset_runs() -> Result<()> {
    let Some(e) = start("c01").await? else {
        return Ok(());
    };
    restart_runs(&e, "StatefulSet", "statefulset", "db-broken").await
}

#[tokio::test]
async fn c02_restart_of_a_crash_looping_daemonset_runs() -> Result<()> {
    let Some(e) = start("c02").await? else {
        return Ok(());
    };
    restart_runs(&e, "DaemonSet", "daemonset", "agent-broken").await
}

/// Restarts that would replace no pod, or would disrupt a healthy workload, are refused and change
/// nothing.
#[tokio::test]
async fn c03_restarts_that_roll_nothing_or_hit_healthy_workloads_are_refused() -> Result<()> {
    let Some(e) = start("c03").await? else {
        return Ok(());
    };
    for (kind, kubectl_kind, name, code, why) in [
        (
            "StatefulSet",
            "statefulset",
            "db-ordered",
            "target_paused",
            Some("ordered_ready_blocked"),
        ),
        (
            "StatefulSet",
            "statefulset",
            "db-ondelete",
            "target_paused",
            Some("on_delete"),
        ),
        (
            "StatefulSet",
            "statefulset",
            "db-web",
            "target_healthy",
            None,
        ),
        ("DaemonSet", "daemonset", "agent", "target_healthy", None),
    ] {
        let before = e.restarted_at_of(kubectl_kind, name).await?;
        let body = e.body_for(Who::Agent, "restart", kind, name, json!({}));
        let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
        ensure!(
            status(&a.body) == "blocked" && reasons(&a.body).contains(code),
            "restart {kind}/{name}: {}",
            show(&a)
        );
        if let Some(why) = why {
            ensure!(
                reason_detail(&a.body, code, "reason").and_then(Value::as_str) == Some(why),
                "restart {kind}/{name}: detail {}",
                a.body
            );
        }
        ensure!(
            e.restarted_at_of(kubectl_kind, name).await? == before,
            "restartedAt of {kind}/{name} changed"
        );
    }
    Ok(())
}

/// delete_pod of a crash-looping StatefulSet pod evicts it; the StatefulSet re-creates it under the
/// same name with a new UID; the outcome is sampled on the StatefulSet.
#[tokio::test]
async fn c04_delete_pod_of_a_statefulset_pod_replaces_it() -> Result<()> {
    let Some(e) = start("c04").await? else {
        return Ok(());
    };
    let pods = e.pods_of("db-ordered").await?;
    ensure!(pods.len() == 1, "db-ordered pods: {pods:?}");
    let (name, uid) = pods[0].clone();
    let body = e.body_for(Who::Agent, "delete_pod", "Pod", &name, json!({}));
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        status(&a.body) == "executed",
        "delete_pod {name}: {}",
        show(&a)
    );
    let id = id(&a.body)?;
    let mut replaced = false;
    for _ in 0..60 {
        let now = e.pods_of("db-ordered").await?;
        if now.iter().any(|(n, u)| *n == name && *u != uid) {
            replaced = true;
            break;
        }
        tokio::time::sleep(Duration::from_secs(1)).await;
    }
    ensure!(replaced, "{name} was not re-created with a new UID");
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    ensure!(
        done.pointer("/outcome/before/desired") == Some(&json!(1)),
        "the outcome baseline is not the StatefulSet's: {done}"
    );
    Ok(())
}

/// Scale up of a StatefulSet runs automatically; scale down waits for an operator, then runs.
#[tokio::test]
async fn c05_statefulset_scale_up_runs_and_scale_down_needs_approval() -> Result<()> {
    let Some(e) = start("c05").await? else {
        return Ok(());
    };
    let replicas = |v: &Value| v.pointer("/spec/replicas").and_then(Value::as_i64);
    let start_n = replicas(&e.object("statefulset", "db-web").await?).unwrap_or(0);
    let up = e.body_for(
        Who::Agent,
        "scale",
        "StatefulSet",
        "db-web",
        json!({"replicas": start_n + 1}),
    );
    let a = e.submit_when_free(Who::Agent, &up, 2 * MIN).await?;
    ensure!(status(&a.body) == "executed", "scale up: {}", show(&a));
    ensure!(
        replicas(&e.object("statefulset", "db-web").await?) == Some(start_n + 1),
        "spec.replicas did not change"
    );
    e.wait_outcome(Who::Agent, &id(&a.body)?, 2 * MIN).await?;

    let down = e.body_for(
        Who::Agent,
        "scale",
        "StatefulSet",
        "db-web",
        json!({"replicas": start_n}),
    );
    let a = e.submit_when_free(Who::Agent, &down, 2 * MIN).await?;
    ensure!(
        a.status == 202 && status(&a.body) == "pending_approval",
        "scale down: {}",
        show(&a)
    );
    ensure!(
        reason_detail(&a.body, "approval_required", "why").and_then(Value::as_str)
            == Some("decrease"),
        "approval reason: {}",
        a.body
    );
    let pid = id(&a.body)?;
    let out = e
        .approve(Who::Operator, &pid, &action_hash(&a.body)?)
        .await?;
    ensure!(out.ok(), "guard approve failed: exit {}", out.exit);
    let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
    ensure!(status(&v) == "executed", "after approve: {v}");
    ensure!(
        replicas(&e.object("statefulset", "db-web").await?) == Some(start_n),
        "spec.replicas was not lowered"
    );
    Ok(())
}

/// A DaemonSet has no scale and a StatefulSet no rollback in Guard: denied, kind_not_supported.
#[tokio::test]
async fn c06_scale_of_a_daemonset_and_rollback_of_a_statefulset_are_denied() -> Result<()> {
    let Some(e) = start("c06").await? else {
        return Ok(());
    };
    for (action, kind, name, params) in [
        ("scale", "DaemonSet", "agent", json!({"replicas": 3})),
        ("rollback", "StatefulSet", "db-web", json!({})),
    ] {
        let a = e
            .submit(
                Who::Agent,
                &e.body_for(Who::Agent, action, kind, name, params),
            )
            .await?;
        ensure!(
            status(&a.body) == "denied" && reasons(&a.body).contains("kind_not_supported"),
            "{action} {kind}: {}",
            show(&a)
        );
    }
    Ok(())
}

/// status of both kinds: typed health, no Available condition.
#[tokio::test]
async fn c07_status_of_a_statefulset_and_a_daemonset() -> Result<()> {
    let Some(e) = start("c07").await? else {
        return Ok(());
    };
    for (kind, name, healthy) in [
        ("StatefulSet", "db-web", true),
        ("DaemonSet", "agent", true),
        ("DaemonSet", "agent-broken", false),
    ] {
        let a = e
            .submit(
                Who::Agent,
                &e.body_for(Who::Agent, "status", kind, name, json!({})),
            )
            .await?;
        ensure!(status(&a.body) == "executed", "status {kind}: {}", show(&a));
        let r = a.body.get("result").cloned().unwrap_or(Value::Null);
        ensure!(
            r.get("healthy") == Some(&json!(healthy)),
            "status {kind}/{name}: {r}"
        );
        ensure!(
            r.pointer("/health/desired").and_then(Value::as_i64) >= Some(1),
            "status {kind}/{name}: {r}"
        );
        ensure!(
            r.pointer("/health/available_condition").is_none(),
            "status {kind}/{name}: {r}"
        );
    }
    Ok(())
}
