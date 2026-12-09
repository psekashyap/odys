//! Lane E on kind: the failure cases of DESIGN.md section 12.3, one scenario per row, on the workloads of
//! fixtures/workloads-lane-e.yaml (crash on demand through the ConfigMap e-switches). The fixture policy
//! has a 30 s outcome window and `outcome.compensate: auto`. Black-box: the agent API, the `guard` CLI on
//! the admin listener, kubectl. Only with `GUARD_E2E=1`, in name order with `--test-threads=1`.

use anyhow::{Context, Result, ensure};
use guard_e2e::*;
use serde_json::{Value, json};
use std::time::{Duration, Instant};

const MIN: Duration = Duration::from_secs(60);
/// The outcome window of the fixture policy (`outcome.window` and every per-action override in
/// fixtures/helm-values.yaml).
const WINDOW: Duration = Duration::from_secs(30);

fn verdict(v: &Value) -> &str {
    v.pointer("/outcome/verdict")
        .and_then(Value::as_str)
        .unwrap_or("")
}

fn compensation(v: &Value) -> (String, Option<String>) {
    (
        v.pointer("/outcome/compensation/state")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string(),
        v.pointer("/outcome/compensation/action_id")
            .and_then(Value::as_str)
            .map(str::to_string),
    )
}

/// Restart (auto) of `name`; returns the action once its outcome is final.
async fn restart_outcome(e: &E2e, name: &str) -> Result<Value> {
    let ns = e.ns();
    let body = e.restart_body(Who::Agent, &ns, name);
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        a.status == 200 && status(&a.body) == "executed",
        "restart {name}: {}",
        show(&a)
    );
    e.wait_outcome(Who::Agent, &id(&a.body)?, 2 * MIN).await
}

/// Scale `name` from 2 to 3 with its crash switch on: the third pod crash-loops. Returns the action
/// id. The switch stays on (a pod reads it when its container starts, after the scale returns); each
/// `e-*` workload belongs to one scenario, and the namespace is re-created for every run.
async fn scale_into_a_broken_image(e: &E2e, name: &str) -> Result<String> {
    ensure!(e.replicas(name).await? == 2, "{name} does not start at 2");
    e.set_crash(name, true).await?;
    let body = e.scale_body(Who::Agent, name, 3);
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        a.status == 200 && status(&a.body) == "executed",
        "scale {name} to 3: {}",
        show(&a)
    );
    id(&a.body)
}

/// The compensation was refused: blocked, its own action blocked with `code`, the alert's Kubernetes
/// Event `CompensationBlocked` in Guard's namespace, and nothing sent after the original.
async fn compensation_blocked(e: &E2e, id: &str, code: &str) -> Result<()> {
    let done = e.wait_compensation(Who::Agent, id, 2 * MIN).await?;
    let (state, comp) = compensation(&done);
    ensure!(state == "blocked", "compensation of {id}: {done}");
    let comp = comp.context("a blocked compensation names its action")?;
    let c = e.action(Who::Agent, &comp).await?;
    ensure!(
        status(&c) == "blocked" && reasons(&c).contains(code),
        "compensating action: {c}"
    );
    let events = e.guard_events("CompensationBlocked").await?;
    ensure!(
        events.iter().any(|ev| ev
            .get("message")
            .and_then(Value::as_str)
            .is_some_and(|m| m.contains(&comp) || m.contains(id))),
        "no CompensationBlocked Event for {id} or {comp}: {events:?}"
    );
    let recs = e.audit_since(0).await?;
    ensure!(
        records_of(&recs, &comp, "execution_started").is_empty(),
        "the blocked compensation {comp} was sent"
    );
    Ok(())
}

/// The `why` of the `outcome` record of `id`.
async fn outcome_why(e: &E2e, id: &str) -> Result<Option<String>> {
    let recs = e.audit_since(0).await?;
    Ok(records_of(&recs, id, "outcome")
        .first()
        .and_then(|r| r.pointer("/data/why"))
        .and_then(Value::as_str)
        .map(str::to_string))
}

/// No compensation follows the outcome of `id`: none is linked a while after the verdict, and the
/// log holds no request that compensates it.
async fn not_compensated(e: &E2e, id: &str) -> Result<()> {
    tokio::time::sleep(Duration::from_secs(5)).await;
    let now = e.action(Who::Agent, id).await?;
    let (state, comp) = compensation(&now);
    ensure!(
        state != "executed" && state != "blocked" && comp.is_none(),
        "{id} was compensated: {now}"
    );
    let recs = e.audit_since(0).await?;
    ensure!(
        !recs
            .iter()
            .any(|r| r.pointer("/data/compensates").and_then(Value::as_str) == Some(id)),
        "the log holds a compensation of {id}"
    );
    Ok(())
}

/// Row: a restart that clears a crash loop is `improved`.
#[tokio::test]
async fn e01_a_restart_that_clears_a_crash_loop_is_improved() -> Result<()> {
    let Some(e) = start("e01").await? else {
        return Ok(());
    };
    let done = restart_outcome(&e, "e-fixable").await?;
    ensure!(verdict(&done) == "improved", "outcome: {done}");
    Ok(())
}

/// Row: a rollout that completes and then crash-loops is `worsened` or `unknown`, never `improved`.
/// After the restart the pods of `e-relapse` are ready and the rollout is complete at the first
/// samples; each container exits 14 s after it started and the kubelet starts it again, so later
/// samples show pods that restarted, or that are not ready.
#[tokio::test]
async fn e09_a_rollout_that_completes_and_then_crash_loops_is_not_improved() -> Result<()> {
    let Some(e) = start("e09").await? else {
        return Ok(());
    };
    let done = restart_outcome(&e, "e-relapse").await?;
    let v = verdict(&done);
    ensure!(v == "unknown" || v == "worsened", "outcome: {done}");
    // The restart did take: the pods came up before they crashed, which is what makes this a
    // relapse and not `no_change`.
    let action = id(&done)?;
    let recs = e.audit_since(0).await?;
    let outcome = records_of(&recs, &action, "outcome");
    let why = outcome
        .first()
        .and_then(|r| r.pointer("/data/why"))
        .and_then(Value::as_str);
    ensure!(
        v == "worsened" || why == Some("relapsed"),
        "outcome record of {action}: {outcome:?}"
    );
    Ok(())
}

/// Row: a restart that changes nothing is `no_change`.
#[tokio::test]
async fn e02_a_restart_that_changes_nothing_is_no_change() -> Result<()> {
    let Some(e) = start("e02").await? else {
        return Ok(());
    };
    let done = restart_outcome(&e, "e-stuck").await?;
    ensure!(verdict(&done) == "no_change", "outcome: {done}");
    Ok(())
}

/// Row: a scale up into an image that cannot start is `worsened` and scaled back once.
#[tokio::test]
async fn e03_a_scale_up_into_a_broken_image_is_worsened_and_scaled_back() -> Result<()> {
    let Some(e) = start("e03").await? else {
        return Ok(());
    };
    let id = scale_into_a_broken_image(&e, "e-grow").await?;
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    ensure!(verdict(&done) == "worsened", "outcome: {done}");
    let done = e.wait_compensation(Who::Agent, &id, 2 * MIN).await?;
    let (state, comp) = compensation(&done);
    ensure!(state == "executed", "compensation: {done}");
    let c = e.action(Who::Agent, &comp.unwrap_or_default()).await?;
    ensure!(
        c.get("compensates") == Some(&json!(id)) && status(&c) == "executed",
        "compensating action: {c}"
    );
    ensure!(
        e.replicas("e-grow").await? == 2,
        "e-grow was not scaled back"
    );
    Ok(())
}

/// Row: an approved rollback to a broken revision is `worsened` and rolled forward.
#[tokio::test]
async fn e04_an_approved_rollback_to_a_broken_revision_is_rolled_forward() -> Result<()> {
    let Some(e) = start("e04").await? else {
        return Ok(());
    };
    ensure!(
        e.template_revision("e-roll").await? == "2",
        "e-roll does not start at revision 2"
    );
    let body = e.rollback_body(Who::Agent, "e-roll");
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "rollback: {}",
        show(&a)
    );
    let id = id(&a.body)?;
    let out = e
        .approve(Who::Operator, &id, &action_hash(&a.body)?)
        .await?;
    ensure!(out.ok(), "approve {id}: {}", out.stderr);
    let done = e.wait_closed(Who::Agent, &id, MIN).await?;
    ensure!(status(&done) == "executed", "rollback: {done}");
    ensure!(
        e.template_revision("e-roll").await? == "1",
        "the rollback did not reach revision 1"
    );
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    ensure!(verdict(&done) == "worsened", "outcome: {done}");
    let done = e.wait_compensation(Who::Agent, &id, 2 * MIN).await?;
    ensure!(compensation(&done).0 == "executed", "roll-forward: {done}");
    ensure!(
        e.template_revision("e-roll").await? == "2",
        "e-roll was not rolled forward to revision 2"
    );
    Ok(())
}

/// Row: a target deleted during the window is `unknown`, and there is nothing to compensate.
#[tokio::test]
async fn e05_a_target_deleted_during_the_window_is_unknown() -> Result<()> {
    let Some(e) = start("e05").await? else {
        return Ok(());
    };
    ensure!(
        e.replicas("e-gone").await? == 2,
        "e-gone does not start at 2"
    );
    let a = e
        .submit_when_free(Who::Agent, &e.scale_body(Who::Agent, "e-gone", 3), 2 * MIN)
        .await?;
    ensure!(status(&a.body) == "executed", "scale: {}", show(&a));
    let id = id(&a.body)?;
    tokio::time::sleep(Duration::from_secs(5)).await;
    let out = e
        .kubectl_exempt(&["delete", "deployment", "e-gone", "--wait=true"])
        .await?;
    ensure!(out.ok(), "delete e-gone: {}", out.stderr);
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    ensure!(verdict(&done) == "unknown", "outcome: {done}");
    let (state, _) = compensation(&done);
    ensure!(
        state != "executed" && state != "blocked",
        "a deleted target was compensated: {done}"
    );
    Ok(())
}

/// Row: STOP during the window leaves the compensation blocked and fires the alert.
#[tokio::test]
async fn e06_stop_during_the_window_blocks_the_compensation_and_alerts() -> Result<()> {
    let Some(e) = start("e06").await? else {
        return Ok(());
    };
    let id = scale_into_a_broken_image(&e, "e-stop").await?;
    let out = e.h.stop().await?;
    ensure!(out.ok(), "guard stop: {}", out.stderr);
    let checked = async {
        let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
        ensure!(verdict(&done) == "worsened", "outcome: {done}");
        compensation_blocked(&e, &id, "stop_engaged").await?;
        ensure!(
            e.replicas("e-stop").await? == 3,
            "e-stop was scaled back under STOP"
        );
        Ok(())
    }
    .await;
    let resumed = e.h.resume().await;
    checked?;
    let out = resumed?;
    ensure!(out.ok(), "guard resume: {}", out.stderr);
    Ok(())
}

/// Row: a third-party replica change during the window makes the outcome `unknown`
/// (`replicas_changed`): the samples no longer show what Guard left, so nothing is compensated and
/// Guard does not undo someone else's change.
#[tokio::test]
async fn e07_a_third_party_replica_change_is_unknown_and_not_compensated() -> Result<()> {
    let Some(e) = start("e07").await? else {
        return Ok(());
    };
    let id = scale_into_a_broken_image(&e, "e-third").await?;
    tokio::time::sleep(Duration::from_secs(5)).await;
    let out = e
        .kubectl_exempt(&[
            "patch",
            "deployment",
            "e-third",
            "--type",
            "merge",
            "-p",
            r#"{"spec":{"replicas":4}}"#,
        ])
        .await?;
    ensure!(out.ok(), "third-party scale: {}", out.stderr);
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    ensure!(verdict(&done) == "unknown", "outcome: {done}");
    ensure!(
        outcome_why(&e, &id).await?.as_deref() == Some("replicas_changed"),
        "outcome record of {id}"
    );
    not_compensated(&e, &id).await?;
    ensure!(
        e.replicas("e-third").await? == 4,
        "the third party's replicas were changed"
    );
    Ok(())
}

/// Row: a scale up whose new pod is not ready when the window ends is `unknown` and is not scaled
/// back. The third pod of `e-slow` runs and does not restart; its readiness probe fails for five
/// minutes. The two pods that served before still serve, so nothing is worse than before, although
/// the scale itself turns the Deployment's `Available` condition False.
#[tokio::test]
async fn e10_a_scale_up_whose_new_pod_is_still_starting_is_unknown_and_not_scaled_back()
-> Result<()> {
    let Some(e) = start("e10").await? else {
        return Ok(());
    };
    ensure!(
        e.replicas("e-slow").await? == 2,
        "e-slow does not start at 2"
    );
    e.set_switch("e-slow", true).await?;
    let body = e.scale_body(Who::Agent, "e-slow", 3);
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        a.status == 200 && status(&a.body) == "executed",
        "scale e-slow to 3: {}",
        show(&a)
    );
    let id = id(&a.body)?;
    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    ensure!(verdict(&done) == "unknown", "outcome: {done}");
    // `not_settled` while the Deployment reports its last rollout as complete, which is what the
    // controller does for a scale; `rollout_progressing` if it reports progress instead.
    let why = outcome_why(&e, &id).await?;
    ensure!(
        matches!(why.as_deref(), Some("not_settled" | "rollout_progressing")),
        "outcome record of {id}: why {why:?}"
    );
    not_compensated(&e, &id).await?;
    ensure!(e.replicas("e-slow").await? == 3, "e-slow was scaled back");
    Ok(())
}

/// Row: Guard killed during the window gives a verdict or `unknown` after its restart, never a second
/// action: the scale is sent once, and at most its scale-back follows.
#[tokio::test]
async fn e08_guard_killed_during_the_window_never_acts_twice() -> Result<()> {
    let Some(e) = start("e08").await? else {
        return Ok(());
    };
    let head = e.audit_head().await?;
    // Taken before the scale is sent, so the window (30 s in the fixture policy) starts after it.
    let t0 = Instant::now();
    let id = scale_into_a_broken_image(&e, "e-kill").await?;
    e.kill_guard().await?;
    // The scenario is a restart inside the window: had the new pod needed longer, this would test
    // the "window passed while down" path instead.
    let restarted = t0.elapsed();
    ensure!(
        restarted < WINDOW,
        "Guard was back after {restarted:?}, not inside the {WINDOW:?} outcome window"
    );
    let done = e.wait_outcome(Who::Agent, &id, 3 * MIN).await?;
    ensure!(
        matches!(verdict(&done), "worsened" | "unknown"),
        "outcome after the restart: {done}"
    );
    let recs = e.audit_since(head).await?;
    ensure!(
        records_of(&recs, &id, "execution_started").len() == 1,
        "the scale was started more than once"
    );
    let replicas = e.replicas("e-kill").await?;
    ensure!(
        replicas == 3 || replicas == 2,
        "e-kill has {replicas} replicas: only the scale and its scale-back may have run"
    );
    let audit = e.h.audit_verify().await?;
    ensure!(audit.ok(), "audit verify: {}", audit.stdout);
    Ok(())
}
