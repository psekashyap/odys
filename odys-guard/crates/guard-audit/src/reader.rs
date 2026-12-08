//! Reading and verifying the log (`guard audit verify`).

use crate::record::{AnchorHead, Record};
use crate::time::UnixMillis;
use std::path::{Path, PathBuf};

/// What `verify` found wrong, with the first bad sequence number where there is one.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum VerifyError {
    #[error("i/o error reading {path}: {message}")]
    Io { path: String, message: String },
    #[error("seq {seq}: {problem}")]
    Bad { seq: u64, problem: String },
    #[error("line {line} of {path}: {problem}")]
    Unparseable {
        path: String,
        line: usize,
        problem: String,
    },
    #[error("log does not contain the anchored record {0}")]
    AnchorMissing(AnchorHead),
}

/// The result of reading a log directory.
#[derive(Debug, Clone, Default)]
pub struct LogContents {
    pub records: Vec<Record>,
    /// A final line cut short by a crash (no trailing newline, or not JSON), if any: its file and bytes.
    pub torn_tail: Option<(PathBuf, Vec<u8>)>,
}

/// The audit files of a state directory in order: `audit-000001.jsonl`, `audit-000002.jsonl`, ...
pub fn audit_files(state_dir: &Path) -> std::io::Result<Vec<PathBuf>> {
    let _ = state_dir;
    unimplemented!("lane audit: list files")
}

/// Read every record, tolerating only an incomplete final line (reported in `torn_tail`).
pub fn read_log(state_dir: &Path) -> Result<LogContents, VerifyError> {
    let _ = state_dir;
    unimplemented!("lane audit: read log")
}

/// Check a sequence of records: canonical lines, `seq` +1, `prev` matches, `hash` recomputes, timestamps
/// never decrease, the first record is `genesis` with the zero `prev`. Returns the head.
pub fn verify_records(records: &[Record]) -> Result<Option<AnchorHead>, VerifyError> {
    let _ = records;
    unimplemented!("lane audit: verify")
}

/// `guard audit verify [--anchor seq:hash]`: read and verify a state directory, and optionally check that
/// a published head is contained in it.
pub fn verify_dir(
    state_dir: &Path,
    anchor: Option<&AnchorHead>,
) -> Result<Option<AnchorHead>, VerifyError> {
    let _ = (state_dir, anchor);
    unimplemented!("lane audit: verify dir")
}

/// The longest prefix of `records` that verifies; used by `guard audit accept-loss`.
pub fn longest_valid_prefix(records: &[Record]) -> usize {
    let _ = records;
    unimplemented!("lane audit: prefix")
}

/// The newest timestamp in the log, for the start-up clock check.
pub fn newest_ts(records: &[Record]) -> Option<UnixMillis> {
    records.last().map(|r| r.ts)
}
