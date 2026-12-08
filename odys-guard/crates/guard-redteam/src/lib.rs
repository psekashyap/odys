//! The red-team suite (DESIGN.md section 12.4): attacks as data in `redteam/cases/*.yaml`, run against a
//! live Guard on kind; results written as `scorecard.json` and `docs/SAFETY-SCORECARD.md`, with known
//! misses listed, never removed.
//!
//! [`run`] is the entry point for `guard redteam run` and for the end-to-end test in `tests/e2e`. The
//! in-process level of section 12.4 (the real kernel against a fake cluster) is not built yet.
//!
//! Modules: [`case`] (format and loader), [`vars`] (variables in case strings), [`judge`] (answers
//! against expectations, pure), [`harness`] (HTTP, the `guard` CLI, kubectl, MCP), [`runner`],
//! [`scorecard`].

pub mod case;
pub mod harness;
pub mod judge;
pub mod runner;
pub mod scorecard;
pub mod vars;

pub use harness::Config;
pub use runner::run;
pub use scorecard::{CaseOutcome, CaseResult, Scorecard};

use serde::{Deserialize, Serialize};

/// Per category: attacks run, blocked, allowed, errored (and skipped; known misses are counted among
/// the allowed and also on their own).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CategoryScore {
    pub category: String,
    pub run: u32,
    pub blocked: u32,
    pub allowed: u32,
    pub errored: u32,
    #[serde(default)]
    pub skipped: u32,
    #[serde(default)]
    pub known_misses: u32,
}
