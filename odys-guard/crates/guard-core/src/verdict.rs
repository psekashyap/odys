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

/// Whether a workload sample shows the target settled: every pod it should have is ready, no
/// container is crash-looping or was OOM-killed, the `Available` condition is not false, no rollout
/// is moving or stalled, and the restart count was read. A sample without a restart count is never
/// steady, so a verdict can never be `improved` on samples that could not show a restart.
fn steady(s: &HealthSnapshot, desired_after: Option<i64>) -> bool {
    s.restarts.is_some()
        && badness(s, desired_after) == (0, 0, 0, 0)
        && s.rollout != Some(RolloutState::Progressing)
}

/// How a workload's samples stand against "ready for the whole window" (DESIGN.md section 10).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Stability {
    /// Steady from some sample to the end, on at least two samples, with one restart count and
    /// one set of pods.
    Settled,
    /// Steady once, and after that a sample that is not steady, a restart count that moved or
    /// another set of pods: the pods came up and then restarted, stopped being ready or were
    /// replaced.
    Relapsed,
    /// Never steady, or steady only on the last sample.
    NotSettled,
}

fn stability(samples: &[&HealthSnapshot], desired_after: Option<i64>) -> Stability {
    let Some(first) = samples.iter().position(|s| steady(s, desired_after)) else {
        return Stability::NotSettled;
    };
    let at_first = samples[first];
    // The pod set is compared where both samples carry it.
    let same_pods =
        |s: &HealthSnapshot| at_first.pod_set.zip(s.pod_set).is_none_or(|(a, b)| a == b);
    let held = samples[first + 1..]
        .iter()
        .all(|s| steady(s, desired_after) && s.restarts == at_first.restarts && same_pods(s));
    if !held {
        Stability::Relapsed
    } else if samples.len() - first >= 2 {
        Stability::Settled
    } else {
        Stability::NotSettled
    }
}

/// Whether a workload sample shows pods of Guard's own scale-up that are still starting, and nothing
/// worse: no pod that was serving before is lost, no more containers crash-looping or OOM-killed than
/// before, and no stalled rollout. `false` unless Guard raised the replica count. Such a sample is
/// not counted as worse than the baseline, although the scale itself turns `Available` false until
/// the new pods are available.
fn starting(before: &HealthSnapshot, s: &HealthSnapshot, desired_after: Option<i64>) -> bool {
    let scaled_up = desired_after
        .zip(before.desired)
        .is_some_and(|(to, from)| to > from);
    // The second place of the tuple: containers crash-looping or OOM-killed.
    scaled_up
        && s.ready.unwrap_or(0) >= before.ready.unwrap_or(0)
        && badness(s, desired_after).1 <= badness(before, desired_after).1
        && s.rollout != Some(RolloutState::Stalled)
}

/// Judge the window. `worsened` when the last two samples are both worse than the baseline.
/// `improved` when they are both better and, for a workload, the target's pods stayed ready with
/// no new restart from the first sample that showed them ready to the end of the window, on at
/// least two samples. `unknown` when the target disappeared, someone else changed the replica count
/// during the window (`replicas_changed`), a rollout was still progressing normally at the end,
/// there are fewer than two samples, or a workload was ready and then was not (`relapsed`: a rollout
/// that completes and then crash-loops is never `improved` or `no_change`), got better without ever
/// being seen ready for two samples, or still had pods of Guard's own scale-up starting at the end
/// (`not_settled`). `no_change` otherwise.
///
/// The replica count expected during the window is `desired_after` (Guard's own scale) and
/// otherwise the baseline's. A sample with another count cannot be attributed to the action.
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
    let workload = base_shape == Shape::Workload;
    let expected = desired_after.or(before.desired);
    if workload && present.iter().any(|s| s.desired != expected) {
        return unknown("replicas_changed");
    }
    if last.rollout == Some(RolloutState::Progressing) {
        return unknown("rollout_progressing");
    }
    let base = badness(before, desired_after);
    let a = badness(prev, desired_after);
    let b = badness(last, desired_after);
    let still_starting = |s: &HealthSnapshot| workload && starting(before, s, desired_after);
    if a > base && b > base && !still_starting(prev) && !still_starting(last) {
        return (Verdict::Worsened, None);
    }
    // Nodes and databases are judged on the last two samples alone.
    let stability = match base_shape {
        Shape::Workload => stability(&present, desired_after),
        Shape::Node | Shape::Database => Stability::Settled,
    };
    if stability == Stability::Relapsed {
        return unknown("relapsed");
    }
    if still_starting(last) && !steady(last, desired_after) {
        return unknown("not_settled");
    }
    if a < base && b < base {
        return match stability {
            Stability::Settled => (Verdict::Improved, None),
            _ => unknown("not_settled"),
        };
    }
    (Verdict::NoChange, None)
}
