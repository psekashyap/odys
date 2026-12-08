//! The health judgement ("healthy now", DESIGN.md section 9) and the `HealthSnapshot` of API.md
//! section 16 used for outcomes and `status`.

use crate::snapshot::{NodeFacts, PodFacts, RolloutState, TargetState, WorkloadFacts};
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
}

/// "Healthy now" for a workload: the controller observed the current generation; ready, updated and
/// available equal desired; `Available` true (where the kind has it); no container crash-looping or
/// recently OOM-killed; no container restarted inside the last ten minutes.
pub fn workload_healthy(w: &WorkloadFacts) -> bool {
    // TEMP stand-in (kernel lane).
    w.observed_generation == Some(w.generation)
        && w.ready == w.desired
        && w.updated == w.desired
        && w.available == w.desired
        && w.available_condition != Some(false)
        && w.problems.crashlooping == 0
        && w.problems.oom_killed_recent == 0
        && w.problems.restarted_recent == 0
}

/// "Healthy now" for a pod: ready, and no restart inside the last ten minutes.
pub fn pod_healthy(p: &PodFacts) -> bool {
    // TEMP stand-in (kernel lane).
    p.ready && p.problems.restarted_recent == 0
}

pub fn workload_snapshot(w: &WorkloadFacts) -> HealthSnapshot {
    // TEMP stand-in (kernel lane).
    HealthSnapshot {
        desired: Some(w.desired),
        ready: Some(w.ready),
        available: Some(w.available),
        updated: Some(w.updated),
        crashlooping: Some(w.problems.crashlooping),
        oom_killed: Some(w.problems.oom_killed_recent),
        available_condition: w.available_condition,
        rollout: Some(w.rollout),
        revision: w.revision,
        ..HealthSnapshot::default()
    }
}

pub fn pod_snapshot(p: &PodFacts) -> HealthSnapshot {
    // TEMP stand-in (kernel lane).
    HealthSnapshot {
        ready: Some(i64::from(p.ready)),
        crashlooping: Some(p.problems.crashlooping),
        ..HealthSnapshot::default()
    }
}

pub fn node_snapshot(n: &NodeFacts) -> HealthSnapshot {
    // TEMP stand-in (kernel lane).
    HealthSnapshot {
        node_ready: Some(n.ready),
        node_pressure: Some(n.pressure),
        unschedulable: Some(n.unschedulable),
        ..HealthSnapshot::default()
    }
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
