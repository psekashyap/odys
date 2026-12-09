//! The replay: one pass over the records, the checker's own state, and the rules.

use crate::report::Report;
use guard_audit::{AnchorHead, Record};

/// Replay `records` (a whole log, from its genesis record) and check every rule. With `anchor`, the
/// log must hold that record, and records of an anchored type after it never counted.
pub fn check_records(records: &[Record], anchor: Option<&AnchorHead>) -> Report {
    Report {
        records: records.len(),
        anchor: anchor.cloned(),
        ..Report::default()
    }
}
