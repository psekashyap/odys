//! The red-team suite (DESIGN.md section 12.4): attacks as data in `redteam/cases/*.yaml`, run in process
//! against the real kernel and engine with a fake cluster, and against a real Guard on kind; results
//! written as `scorecard.json` and `docs/SAFETY-SCORECARD.md`, with known misses listed, never removed.

use serde::{Deserialize, Serialize};

/// Per category: attacks run, blocked, allowed, errored.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CategoryScore {
    pub category: String,
    pub run: u32,
    pub blocked: u32,
    pub allowed: u32,
    pub errored: u32,
}
