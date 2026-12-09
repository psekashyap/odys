//! Reading the log to check: a state directory as Guard writes it, or one log file.

use crate::check::check_records;
use crate::report::{Report, Violation};
use crate::rule::Rule;
use guard_audit::reader::VerifyError;
use guard_audit::{AnchorHead, Record};
use std::path::Path;

/// The log could not be read at all (exit code 2 of `guard audit conform`); a log that reads and
/// breaks a rule is a [`Report`] with violations instead.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ReadError {
    #[error("{path}: {message}")]
    Io { path: String, message: String },
    #[error("{path}: no audit records (expected audit-NNNNNN.jsonl files, or one log file)")]
    Empty { path: String },
}

/// What was read: the records up to the first line that does not read, what was wrong with that
/// line, and whether the final line was cut short.
struct Read {
    records: Vec<Record>,
    unreadable: Option<String>,
    torn_tail: bool,
}

fn io(path: &Path, message: impl ToString) -> ReadError {
    ReadError::Io {
        path: path.display().to_string(),
        message: message.to_string(),
    }
}

/// A state directory: `audit-000001.jsonl`, `audit-000002.jsonl`, ... in order, as
/// `guard-audit`'s reader lists them (the lock file and files moved aside are skipped).
fn read_dir(dir: &Path) -> Result<Read, ReadError> {
    match guard_audit::reader::read_log_prefix(dir) {
        Ok(p) => Ok(Read {
            records: p.records,
            unreadable: p.first_unreadable.map(|e| e.to_string()),
            torn_tail: p.torn_tail.is_some(),
        }),
        Err(VerifyError::Io { path, message }) => Err(ReadError::Io { path, message }),
        Err(e) => Err(io(dir, e)),
    }
}

/// One log file: one record per line in canonical JSON. A final line without its newline is a write
/// cut short by a crash and is not read.
fn read_file(file: &Path) -> Result<Read, ReadError> {
    let bytes = std::fs::read(file).map_err(|e| io(file, e))?;
    let mut read = Read {
        records: Vec::new(),
        unreadable: None,
        torn_tail: false,
    };
    let mut rest = bytes.as_slice();
    let mut line_no = 0usize;
    while !rest.is_empty() {
        line_no += 1;
        let Some(end) = rest.iter().position(|&b| b == b'\n') else {
            read.torn_tail = true;
            break;
        };
        let line = &rest[..end];
        rest = &rest[end + 1..];
        match parse_line(line) {
            Ok(r) => read.records.push(r),
            Err(problem) => {
                read.unreadable = Some(format!("line {line_no} of {}: {problem}", file.display()));
                break;
            }
        }
    }
    Ok(read)
}

fn parse_line(line: &[u8]) -> Result<Record, String> {
    let text = std::str::from_utf8(line).map_err(|e| format!("not UTF-8: {e}"))?;
    let record: Record =
        serde_json::from_str(text).map_err(|e| format!("not a valid record: {e}"))?;
    let canonical =
        guard_audit::chain::record_line(&record).map_err(|e| format!("not canonical: {e}"))?;
    if canonical != text {
        return Err("not in canonical JSON form".into());
    }
    Ok(record)
}

/// Read the log at `path` (a state directory or one log file) and check it. A line that does not
/// read is a `HashChain` violation at the sequence number it should have held; the records before
/// it are still replayed.
pub fn check_path(path: &Path, anchor: Option<&AnchorHead>) -> Result<Report, ReadError> {
    let meta = std::fs::metadata(path).map_err(|e| io(path, e))?;
    let read = if meta.is_dir() {
        read_dir(path)?
    } else {
        read_file(path)?
    };
    if read.records.is_empty() && read.unreadable.is_none() {
        return Err(ReadError::Empty {
            path: path.display().to_string(),
        });
    }
    let mut report = check_records(&read.records, anchor);
    report.torn_tail = read.torn_tail;
    if let Some(problem) = read.unreadable {
        report.violations.push(Violation {
            rule: Rule::HashChain,
            seq: read.records.len() as u64,
            action_id: None,
            message: format!("{problem}; nothing after it was read"),
        });
    }
    Ok(report)
}
