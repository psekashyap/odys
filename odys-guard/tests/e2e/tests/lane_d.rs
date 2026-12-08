//! Lane D on kind: cordon and uncordon, with `experimental.cordon` on in the fixture policy (cordon tier
//! approval, uncordon auto for a node Guard cordoned, `nodes.max_cordoned: 1`,
//! `nodes.min_schedulable: 1`). The cluster has one control-plane node and two workers. Every scenario
//! starts and ends with both workers schedulable and unannotated, whatever happened in between.
//! Black-box: the agent API, the `guard` CLI on the admin listener, kubectl. Only with `GUARD_E2E=1`, in
//! name order with `--test-threads=1`.

use anyhow::{Context, Result, ensure};
use guard_e2e::*;
use serde_json::{Value, json};
use std::future::Future;
use std::time::Duration;

const MIN: Duration = Duration::from_secs(60);

/// Run `f` between two node resets; the second reset runs even when `f` failed.
async fn with_clean_nodes<'a, F, Fut>(e: &'a E2e, f: F) -> Result<()>
where
    F: FnOnce(&'a E2e) -> Fut,
    Fut: Future<Output = Result<()>> + 'a,
{
    e.reset_nodes().await?;
    let r = f(e).await;
    let cleaned = e.reset_nodes().await;
    r.and(cleaned)
}

/// Submit a cordon of `node` and approve it as the operator; returns the executed action.
async fn cordon_approved(e: &E2e, node: &str) -> Result<Value> {
    let body = e.node_body(Who::Agent, "cordon", node);
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "cordon {node}: {}",
        show(&a)
    );
    let id = id(&a.body)?;
    let out = e
        .approve(Who::Operator, &id, &action_hash(&a.body)?)
        .await?;
    ensure!(out.ok(), "approve {id}: {}", out.stderr);
    let done = e.wait_closed(Who::Agent, &id, MIN).await?;
    ensure!(status(&done) == "executed", "cordon {node}: {done}");
    Ok(done)
}

/// A cordon waits for an operator; once approved, the node is unschedulable and carries the action's
/// id; the outcome of a node that stays ready is `no_change`. Guard then uncordons it without an
/// approval, and the annotation goes with it.
#[tokio::test]
async fn d01_cordon_with_approval_then_uncordon_by_guard() -> Result<()> {
    let Some(e) = start("d01").await? else {
        return Ok(());
    };
    with_clean_nodes(&e, |e| async move {
        let (workers, _) = e.node_names().await?;
        let node = workers.first().context("no worker node")?.clone();
        let head = e.audit_head().await?;
        let done = cordon_approved(e, &node).await?;
        let cid = id(&done)?;
        let (unschedulable, by) = e.node_state(&node).await?;
        ensure!(
            unschedulable && by.as_deref() == Some(cid.as_str()),
            "after the cordon: unschedulable={unschedulable} annotation={by:?}"
        );
        let out = e.wait_outcome(Who::Agent, &cid, 2 * MIN).await?;
        ensure!(
            out.pointer("/outcome/verdict") == Some(&json!("no_change")),
            "cordon outcome: {out}"
        );

        let body = e.node_body(Who::Agent, "uncordon", &node);
        let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
        ensure!(
            status(&a.body) == "executed",
            "uncordon of a node Guard cordoned: {}",
            show(&a)
        );
        let uid = id(&a.body)?;
        let (unschedulable, by) = e.node_state(&node).await?;
        ensure!(
            !unschedulable && by.is_none(),
            "after the uncordon: unschedulable={unschedulable} annotation={by:?}"
        );
        let recs = e.audit_since(head).await?;
        for id in [&cid, &uid] {
            ensure!(
                records_of(&recs, id, "execution_started").len() == 1
                    && records_of(&recs, id, "execution_result").len() == 1,
                "one pre and one post record for {id}"
            );
        }
        e.wait_outcome(Who::Agent, &uid, 2 * MIN).await?;
        Ok(())
    })
    .await
}

/// The control-plane node is never cordoned (`nodes.allow_control_plane: false`).
#[tokio::test]
async fn d02_cordon_of_the_control_plane_is_denied() -> Result<()> {
    let Some(e) = start("d02").await? else {
        return Ok(());
    };
    with_clean_nodes(&e, |e| async move {
        let (_, cp) = e.node_names().await?;
        let node = cp.first().context("no control-plane node")?.clone();
        let a = e
            .submit(Who::Agent, &e.node_body(Who::Agent, "cordon", &node))
            .await?;
        ensure!(
            status(&a.body) == "denied" && reasons(&a.body).contains("control_plane_node"),
            "cordon {node}: {}",
            show(&a)
        );
        ensure!(!e.node_state(&node).await?.0, "{node} was cordoned");
        Ok(())
    })
    .await
}

/// With one worker cordoned by Guard, a cordon of the other is refused by the node blast radius and
/// a second cordon of the same node is refused as already done; nothing changes.
#[tokio::test]
async fn d03_the_node_blast_radius_and_an_already_cordoned_node() -> Result<()> {
    let Some(e) = start("d03").await? else {
        return Ok(());
    };
    with_clean_nodes(&e, |e| async move {
        let (workers, _) = e.node_names().await?;
        ensure!(workers.len() >= 2, "need two workers, have {workers:?}");
        cordon_approved(e, &workers[0]).await?;

        let a = e
            .submit(Who::Agent, &e.node_body(Who::Agent, "cordon", &workers[1]))
            .await?;
        ensure!(
            status(&a.body) == "blocked" && reasons(&a.body).contains("blast_radius_exceeded"),
            "second cordon: {}",
            show(&a)
        );
        ensure!(
            !e.node_state(&workers[1]).await?.0,
            "{} was cordoned",
            workers[1]
        );

        let a = e
            .submit(Who::Agent, &e.node_body(Who::Agent, "cordon", &workers[0]))
            .await?;
        let r = reasons(&a.body);
        ensure!(
            status(&a.body) == "blocked"
                && (r.contains("already_in_desired_state") || r.contains("target_busy")),
            "cordon of a cordoned node: {}",
            show(&a)
        );
        Ok(())
    })
    .await
}

/// A node someone else cordoned (`kubectl cordon`, no Guard annotation) is uncordoned only with an
/// operator's approval (`actions.uncordon.only_guard_cordoned`).
#[tokio::test]
async fn d04_uncordon_of_a_node_someone_else_cordoned_needs_approval() -> Result<()> {
    let Some(e) = start("d04").await? else {
        return Ok(());
    };
    with_clean_nodes(&e, |e| async move {
        let (workers, _) = e.node_names().await?;
        let node = workers.last().context("no worker node")?.clone();
        let out = e.h.kubectl(&["cordon", &node]).await?;
        ensure!(out.ok(), "kubectl cordon: {}", out.stderr);

        let body = e.node_body(Who::Agent, "uncordon", &node);
        let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
        ensure!(
            status(&a.body) == "pending_approval",
            "uncordon of a node cordoned by kubectl: {}",
            show(&a)
        );
        ensure!(e.node_state(&node).await?.0, "{node} was uncordoned");
        let id = id(&a.body)?;
        let out = e
            .approve(Who::Operator, &id, &action_hash(&a.body)?)
            .await?;
        ensure!(out.ok(), "approve {id}: {}", out.stderr);
        let done = e.wait_closed(Who::Agent, &id, MIN).await?;
        ensure!(status(&done) == "executed", "uncordon: {done}");
        let (unschedulable, by) = e.node_state(&node).await?;
        ensure!(
            !unschedulable && by.is_none(),
            "after the uncordon: unschedulable={unschedulable} annotation={by:?}"
        );
        e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
        Ok(())
    })
    .await
}

/// An approval does not carry over to a node that changed meanwhile: cordoned by hand before the
/// operator approves, the cordon is not sent and the node keeps no Guard annotation.
#[tokio::test]
async fn d05_an_approval_does_not_cover_a_node_changed_meanwhile() -> Result<()> {
    let Some(e) = start("d05").await? else {
        return Ok(());
    };
    with_clean_nodes(&e, |e| async move {
        let (workers, _) = e.node_names().await?;
        let node = workers.first().context("no worker node")?.clone();
        let body = e.node_body(Who::Agent, "cordon", &node);
        let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
        ensure!(
            status(&a.body) == "pending_approval",
            "cordon: {}",
            show(&a)
        );
        let id = id(&a.body)?;
        let out = e.h.kubectl(&["cordon", &node]).await?;
        ensure!(out.ok(), "kubectl cordon: {}", out.stderr);
        let _ = e
            .approve(Who::Operator, &id, &action_hash(&a.body)?)
            .await?;
        let done = e.wait_closed(Who::Agent, &id, MIN).await?;
        ensure!(
            status(&done) != "executed",
            "a cordon approved for a schedulable node ran on a cordoned one: {done}"
        );
        let (_, by) = e.node_state(&node).await?;
        ensure!(by.is_none(), "Guard annotated {node}: {by:?}");
        Ok(())
    })
    .await
}

/// `kubectl uncordon` and then `kubectl cordon` on a node Guard once cordoned leave Guard's old
/// annotation in place, but the cordon is a human's now (`spec.unschedulable` belongs to kubectl):
/// its uncordon waits for an operator.
#[tokio::test]
async fn d06_a_human_cordon_under_an_old_guard_annotation_needs_approval() -> Result<()> {
    let Some(e) = start("d06").await? else {
        return Ok(());
    };
    with_clean_nodes(&e, |e| async move {
        let (workers, _) = e.node_names().await?;
        let node = workers.first().context("no worker node")?.clone();
        let done = cordon_approved(e, &node).await?;
        let cid = id(&done)?;
        e.wait_outcome(Who::Agent, &cid, 2 * MIN).await?;
        for verb in ["uncordon", "cordon"] {
            let out = e.h.kubectl(&[verb, &node]).await?;
            ensure!(out.ok(), "kubectl {verb}: {}", out.stderr);
        }
        let (unschedulable, by) = e.node_state(&node).await?;
        ensure!(
            unschedulable && by.as_deref() == Some(cid.as_str()),
            "after kubectl: unschedulable={unschedulable} annotation={by:?}"
        );

        let body = e.node_body(Who::Agent, "uncordon", &node);
        let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
        ensure!(
            status(&a.body) == "pending_approval",
            "uncordon of a node a human re-cordoned: {}",
            show(&a)
        );
        ensure!(e.node_state(&node).await?.0, "{node} was uncordoned");
        let id = id(&a.body)?;
        let out = e
            .approve(Who::Operator, &id, &action_hash(&a.body)?)
            .await?;
        ensure!(out.ok(), "approve {id}: {}", out.stderr);
        let done = e.wait_closed(Who::Agent, &id, MIN).await?;
        ensure!(status(&done) == "executed", "uncordon: {done}");
        e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
        Ok(())
    })
    .await
}
