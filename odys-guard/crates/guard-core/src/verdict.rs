//! The outcome verdict (DESIGN.md section 10).

use crate::health::HealthSnapshot;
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
/// ready, pressure. For a database: connections at or above the threshold.
pub fn badness(s: &HealthSnapshot, desired_after: Option<i64>) -> (i64, i64, i64, i64) {
    let _ = (s, desired_after);
    unimplemented!("lane checks: badness")
}

/// Judge the window: `improved`/`worsened` only when the last two samples agree against the baseline;
/// `unknown` when the target disappeared, a rollout was still progressing normally at the end, or there
/// are fewer than two samples; `no_change` otherwise.
pub fn judge(
    before: &HealthSnapshot,
    samples: &[Sample],
    desired_after: Option<i64>,
) -> (Verdict, Option<String>) {
    let _ = (before, samples, desired_after);
    unimplemented!("lane checks: verdict")
}
