//! The outcome verdict (DESIGN.md section 10).

use crate::health::HealthSnapshot;
use crate::snapshot::RolloutState;
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Verdict {
    Improved,
    NoChange,
    Worsened,
    Unknown,
}

impl Verdict {
    pub fn as_str(self) -> &'static str {
        match self {
            Verdict::Improved => "improved",
            Verdict::NoChange => "no_change",
            Verdict::Worsened => "worsened",
            Verdict::Unknown => "unknown",
        }
    }
}

/// One sample taken by the watcher: `None` when the target was gone (or unreadable).
pub type Sample = Option<HealthSnapshot>;

/// The badness tuple, compared lexicographically: `Available` false; containers crash-looping or
/// OOM-killed; replica deficit (desired after the action minus ready); rollout stalled. For a node: not
/// ready, pressure. For a database: connections at or above the saturation threshold (`db_threshold`),
/// nothing else.
///
/// Absent fields count as zero here; [`judge`] refuses to compare snapshots that lack what their shape
/// needs, so a missing field can never make a verdict look better.
pub fn badness(s: &HealthSnapshot, desired_after: Option<i64>) -> (i64, i64, i64, i64) {
    match shape(s) {
        Some(Shape::Node) => (
            i64::from(s.node_ready == Some(false)),
            i64::from(s.node_pressure == Some(true)),
            0,
            0,
        ),
        // Only crossing the threshold counts: a purge that leaves the database saturated has not
        // improved it, and a calm database whose pool reconnects a few sessions has not worsened.
        Some(Shape::Database) => (
            i64::from(s.db_connections.unwrap_or(0) >= s.db_threshold.unwrap_or(0)),
            0,
            0,
            0,
        ),
        Some(Shape::Workload) | None => {
            let desired = desired_after.or(s.desired).unwrap_or(0);
            let ready = s.ready.unwrap_or(0);
            (
                i64::from(s.available_condition == Some(false)),
                s.crashlooping
                    .unwrap_or(0)
                    .max(0)
                    .saturating_add(s.oom_killed.unwrap_or(0).max(0)),
                desired.saturating_sub(ready).max(0),
                i64::from(s.rollout == Some(RolloutState::Stalled)),
            )
        }
    }
}

/// What kind of object a snapshot describes, by the fields it carries.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Shape {
    Workload,
    Node,
    Database,
}

/// The shape of a snapshot, `None` when it is ambiguous or lacks a field its shape needs.
fn shape(s: &HealthSnapshot) -> Option<Shape> {
    let workload = s.desired.is_some() || s.ready.is_some();
    let node = s.node_ready.is_some() || s.node_pressure.is_some();
    let db =
        s.db_connections.is_some() || s.db_max_connections.is_some() || s.db_threshold.is_some();
    match (workload, node, db) {
        (true, false, false)
            if s.desired.is_some()
                && s.ready.is_some()
                && s.crashlooping.is_some()
                && s.oom_killed.is_some() =>
        {
            Some(Shape::Workload)
        }
        (false, true, false) if s.node_ready.is_some() && s.node_pressure.is_some() => {
            Some(Shape::Node)
        }
        (false, false, true)
            if s.db_connections.is_some()
                && s.db_max_connections.is_some()
                && s.db_threshold.is_some() =>
        {
            Some(Shape::Database)
        }
        _ => None,
    }
}

/// Judge the window: `improved`/`worsened` only when the last two samples agree against the baseline;
/// `unknown` when the target disappeared, a rollout was still progressing normally at the end, or there
/// are fewer than two samples; `no_change` otherwise.
///
/// Fail-closed additions: a sample (or baseline) that lacks the fields its shape needs, or that
/// describes another kind of object than the baseline, is `unknown`. The second value says why, for an
/// `unknown` verdict.
pub fn judge(
    before: &HealthSnapshot,
    samples: &[Sample],
    desired_after: Option<i64>,
) -> (Verdict, Option<String>) {
    let unknown = |why: &str| (Verdict::Unknown, Some(why.to_string()));
    let Some(base_shape) = shape(before) else {
        return unknown("baseline_incomplete");
    };
    if samples.len() < 2 {
        return unknown("too_few_samples");
    }
    let mut present = Vec::with_capacity(samples.len());
    for s in samples {
        match s {
            None => return unknown("target_disappeared"),
            Some(s) if shape(s) != Some(base_shape) => return unknown("sample_inconsistent"),
            Some(s) => present.push(s),
        }
    }
    let [.., prev, last] = present.as_slice() else {
        return unknown("too_few_samples");
    };
    if last.rollout == Some(RolloutState::Progressing) {
        return unknown("rollout_progressing");
    }
    let base = badness(before, desired_after);
    let a = badness(prev, desired_after);
    let b = badness(last, desired_after);
    if a < base && b < base {
        (Verdict::Improved, None)
    } else if a > base && b > base {
        (Verdict::Worsened, None)
    } else {
        (Verdict::NoChange, None)
    }
}
