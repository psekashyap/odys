//! The health judgement ("healthy now", DESIGN.md section 9) and the `HealthSnapshot` of API.md
//! section 16 used for outcomes and `status`.

use crate::action::TargetKind;
use crate::policy::Database;
use crate::resource::{GuardView, PdbView, StatusResult};
use crate::snapshot::{
    DbRead, GitopsOwner, NodeFacts, PdbFacts, PodFacts, PodProblems, RolloutState, TargetState,
    WorkloadFacts,
};
use serde::{Deserialize, Serialize};

/// Numbers, booleans and enumerations only (API.md section 16, `healthSnapshot`).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct HealthSnapshot {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub desired: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ready: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub available: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub updated: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub crashlooping: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub oom_killed: Option<i64>,
    /// Container restarts, summed over the target's pods that are not terminating. The outcome
    /// verdict compares it between samples: a count that moves after the target became ready is a
    /// new restart (or a replaced pod), and the outcome is then not `improved` (DESIGN.md section 10).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub restarts: Option<i64>,
    /// A number that stands for the set of the target's pods that are not terminating: a digest of
    /// their UIDs, not a count. A pod that is replaced changes it even when the restart sum stays
    /// the same, and the outcome verdict then is not `improved` (DESIGN.md section 10).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pod_set: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub available_condition: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rollout: Option<RolloutState>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub revision: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub node_ready: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub node_pressure: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unschedulable: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub db_connections: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub db_max_connections: Option<i64>,
    /// The saturation threshold the connection count is judged against:
    /// `ceil(db_max_connections * saturation_percent / 100)` with the registry entry recorded in the
    /// started mutation.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub db_threshold: Option<i64>,
}

/// "Healthy now" for a workload: the controller observed the current generation; ready, updated and
/// available equal desired; `Available` true (where the kind has it); no container crash-looping or
/// recently OOM-killed; no container restarted inside the last ten minutes.
///
/// A Deployment always has the `Available` condition, so an unknown one there is not healthy.
///
/// A StatefulSet's partition keeps the pods below it on the old revision while an update is pending
/// (a staged canary), so there `updated` needs to reach only `desired - partition`.
pub fn workload_healthy(w: &WorkloadFacts) -> bool {
    let condition_ok = match (w.kind, w.available_condition) {
        (_, Some(v)) => v,
        (TargetKind::Deployment, None) => false,
        (_, None) => true,
    };
    w.observed_generation == Some(w.generation)
        && w.ready == w.desired
        && updated_enough(w)
        && w.available == w.desired
        && condition_ok
        && no_container_problems(&w.problems)
}

fn updated_enough(w: &WorkloadFacts) -> bool {
    match w.kind {
        TargetKind::StatefulSet if w.partition > 0 => {
            let floor = w.desired.saturating_sub(w.partition).max(0);
            (floor..=w.desired).contains(&w.updated)
        }
        _ => w.updated == w.desired,
    }
}

/// "Healthy now" for a pod: ready, and no restart inside the last ten minutes (and so no container
/// crash-looping or recently OOM-killed either).
pub fn pod_healthy(p: &PodFacts) -> bool {
    p.ready && no_container_problems(&p.problems)
}

fn no_container_problems(p: &PodProblems) -> bool {
    p.crashlooping == 0 && p.oom_killed_recent == 0 && p.restarted_recent == 0
}

/// "Healthy now" for a node: ready and under no pressure.
pub fn node_healthy(n: &NodeFacts) -> bool {
    n.ready && !n.pressure
}

pub fn workload_snapshot(w: &WorkloadFacts) -> HealthSnapshot {
    HealthSnapshot {
        desired: Some(w.desired),
        ready: Some(w.ready),
        available: Some(w.available),
        updated: Some(w.updated),
        crashlooping: Some(w.problems.crashlooping),
        oom_killed: Some(w.problems.oom_killed_recent),
        restarts: Some(w.problems.restarts),
        pod_set: w.problems.pod_set,
        available_condition: w.available_condition,
        rollout: Some(w.rollout),
        revision: w.revision,
        ..HealthSnapshot::default()
    }
}

/// A pod counts as a workload of one.
/// The outcome baseline recorded in `execution_started`: the health of what the outcome watcher will
/// sample. For a managed pod that is its owning workload (the pod itself is gone after the delete).
///
/// `database` is the registry entry recorded in a `terminate_db_connections` mutation: its baseline is
/// the database's connection count against that entry's threshold (`None` without the entry).
pub fn outcome_baseline(t: &TargetState, database: Option<&Database>) -> Option<HealthSnapshot> {
    match t {
        // terminate_db_connections: the database's connection count (DESIGN.md section 10).
        TargetState::Pod(p) if p.db.is_some() => {
            db_snapshot(p.db.as_ref()?, database?.saturation_percent)
        }
        TargetState::Pod(p) => match (&p.owner, p.owner_facts.as_deref()) {
            (crate::snapshot::PodOwner::Workload { .. }, Some(o)) => Some(workload_snapshot(o)),
            _ => Some(pod_snapshot(p)),
        },
        other => snapshot_of(other),
    }
}

pub fn pod_snapshot(p: &PodFacts) -> HealthSnapshot {
    let ready = i64::from(p.ready);
    HealthSnapshot {
        desired: Some(1),
        ready: Some(ready),
        available: Some(ready),
        crashlooping: Some(p.problems.crashlooping),
        oom_killed: Some(p.problems.oom_killed_recent),
        restarts: Some(p.problems.restarts),
        ..HealthSnapshot::default()
    }
}

/// The health of a measured database against the threshold of `saturation_percent`; `None` when Guard
/// could not measure it.
pub fn db_snapshot(d: &DbRead, saturation_percent: i64) -> Option<HealthSnapshot> {
    match d {
        DbRead::Measured {
            connections,
            max_connections,
        } => Some(HealthSnapshot {
            db_connections: Some(*connections),
            db_max_connections: Some(*max_connections),
            db_threshold: Some(crate::preconditions::saturation_threshold(
                *max_connections,
                saturation_percent,
            )),
            ..HealthSnapshot::default()
        }),
        DbRead::Unmeasured { .. } => None,
    }
}

pub fn node_snapshot(n: &NodeFacts) -> HealthSnapshot {
    HealthSnapshot {
        node_ready: Some(n.ready),
        node_pressure: Some(n.pressure),
        unschedulable: Some(n.unschedulable),
        ..HealthSnapshot::default()
    }
}

/// The `result` of the `status` action (API.md section 16, `StatusResult`); `None` when the target is
/// missing. `guard` is the kernel's own view of the target.
pub fn status_result(t: &TargetState, guard: GuardView) -> Option<StatusResult> {
    let (health, healthy, paused, hpa, gitops, pdbs) = match t {
        TargetState::Missing => return None,
        TargetState::Workload(w) => (
            workload_snapshot(w),
            workload_healthy(w),
            Some(w.paused),
            Some(w.hpa),
            Some(gitops_name(w.gitops)),
            w.pdbs.as_slice(),
        ),
        TargetState::Pod(p) => (
            pod_snapshot(p),
            pod_healthy(p),
            None,
            None,
            None,
            p.pdbs.as_slice(),
        ),
        TargetState::Node(n) => (node_snapshot(n), node_healthy(n), None, None, None, &[][..]),
    };
    Some(StatusResult {
        health,
        healthy,
        paused,
        hpa,
        gitops: gitops.map(str::to_string),
        pdb: pdb_view(pdbs),
        guard,
    })
}

/// The `gitops` enumeration of `StatusResult`.
pub fn gitops_name(g: GitopsOwner) -> &'static str {
    match g {
        GitopsOwner::None => "none",
        GitopsOwner::Argocd => "argocd",
        GitopsOwner::Flux => "flux",
        GitopsOwner::Marker => "marker",
    }
}

/// Headroom over every matching budget: the smallest `disruptionsAllowed`, reliable only when every
/// budget's status is current. `None` when no budget matches.
fn pdb_view(pdbs: &[PdbFacts]) -> Option<PdbView> {
    let smallest = pdbs.iter().map(|b| b.disruptions_allowed).min()?;
    Some(PdbView {
        matching: i64::try_from(pdbs.len()).unwrap_or(i64::MAX),
        disruptions_allowed: smallest.max(0),
        reliable: pdbs.iter().all(PdbFacts::reliable),
    })
}

/// The health snapshot of whatever the target is (`None` when it is missing).
pub fn snapshot_of(t: &TargetState) -> Option<HealthSnapshot> {
    match t {
        TargetState::Missing => None,
        TargetState::Workload(w) => Some(workload_snapshot(w)),
        TargetState::Pod(p) => Some(pod_snapshot(p)),
        TargetState::Node(n) => Some(node_snapshot(n)),
    }
}
