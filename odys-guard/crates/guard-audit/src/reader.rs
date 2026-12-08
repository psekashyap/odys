//! Reading and verifying the log (`guard audit verify`).
//!
//! Layout rules (DESIGN.md section 7): the files are `audit-000001.jsonl`, `audit-000002.jsonl`, ...
//! numbered from 1 without gaps; every line is one record in canonical JSON followed by `\n`; a file other
//! than the last ends with a complete line and is not empty. The one thing tolerated is a final line of
//! the last file without its `\n` (a write cut short by a crash): it is reported as `torn_tail`, and the
//! writer moves it aside before appending. Everything else that does not read is an error that names the
//! file and the line.

use crate::chain::{record_hash, record_line};
use crate::record::{AnchorHead, RECORD_VERSION, Record, RecordType};
use crate::time::UnixMillis;
use std::fmt;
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
    /// A problem with the set of files rather than with one line: a gap in the numbering, an empty file
    /// or a missing final newline before the last file, a file name that is not in the canonical form.
    #[error("{path}: {problem}")]
    Layout { path: String, problem: String },
}

impl VerifyError {
    /// The first bad sequence number, where the error names one. For an unreadable line it is the
    /// sequence number the line should have held (records are numbered from 0, one per line).
    pub fn first_bad_seq(&self) -> Option<u64> {
        match self {
            VerifyError::Bad { seq, .. } => Some(*seq),
            _ => None,
        }
    }
}

/// The result of reading a log directory.
#[derive(Debug, Clone, Default)]
pub struct LogContents {
    pub records: Vec<Record>,
    /// A final line cut short by a crash (no trailing newline), if any: its file and bytes.
    pub torn_tail: Option<(PathBuf, Vec<u8>)>,
}

/// The readable part of a log that may be damaged, for `guard audit accept-loss`: every record up to the
/// first line that does not read, and what was wrong with that line.
#[derive(Debug, Clone, Default)]
pub struct ReadPrefix {
    pub records: Vec<Record>,
    pub torn_tail: Option<(PathBuf, Vec<u8>)>,
    /// The first line (or file) that could not be read; nothing after it was read.
    pub first_unreadable: Option<VerifyError>,
}

/// What `guard audit verify` prints on success.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VerifyReport {
    /// The newest record, `None` for an empty log.
    pub head: Option<AnchorHead>,
    pub records: usize,
    pub files: usize,
    /// The file whose final line is incomplete (a crash cut a write short). Not an error: nothing it
    /// described took effect, and Guard moves it aside at its next start.
    pub torn_tail: Option<PathBuf>,
    /// The published head that was checked with `--anchor`, if one was given.
    pub anchor_checked: Option<AnchorHead>,
}

impl fmt::Display for VerifyReport {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.head {
            None => write!(f, "ok: the log is empty")?,
            Some(h) => write!(
                f,
                "ok: {} records in {} file{}, head {}",
                self.records,
                self.files,
                if self.files == 1 { "" } else { "s" },
                h
            )?,
        }
        if let Some(a) = &self.anchor_checked {
            write!(f, "; contains the anchor {a}")?;
        }
        if let Some(p) = &self.torn_tail {
            write!(
                f,
                "; the final line of {} is incomplete (a write cut short by a crash; it is moved aside at the next start)",
                p.display()
            )?;
        }
        Ok(())
    }
}

/// `audit-000042.jsonl` for 42.
pub fn file_name_for(number: u64) -> String {
    format!("audit-{number:06}.jsonl")
}

/// The number of a canonical audit file name, `None` for any other name.
pub fn file_number(name: &str) -> Option<u64> {
    let digits = name.strip_prefix("audit-")?.strip_suffix(".jsonl")?;
    if digits.is_empty() || !digits.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    let n: u64 = digits.parse().ok()?;
    (n >= 1 && file_name_for(n) == name).then_some(n)
}

fn io_err(path: &Path, e: &std::io::Error) -> VerifyError {
    VerifyError::Io {
        path: path.display().to_string(),
        message: e.to_string(),
    }
}

/// The audit files of a state directory in order: `audit-000001.jsonl`, `audit-000002.jsonl`, ...
///
/// Other files (the lock file, `.torn-<n>` and `.lost-<n>` files moved aside) are skipped. A name that
/// looks like an audit file but is not in the canonical form (`audit-1.jsonl`), or an audit file that is
/// not a regular file (a symlink, a directory), is an error: nothing is guessed.
pub fn audit_files(state_dir: &Path) -> std::io::Result<Vec<PathBuf>> {
    let mut found: Vec<(u64, PathBuf)> = Vec::new();
    for entry in std::fs::read_dir(state_dir)? {
        let entry = entry?;
        let name = entry.file_name();
        let Some(name) = name.to_str() else {
            continue;
        };
        if !(name.starts_with("audit-") && name.ends_with(".jsonl")) {
            continue;
        }
        let Some(n) = file_number(name) else {
            return Err(std::io::Error::new(
                std::io::ErrorKind::InvalidData,
                format!("{name}: not a canonical audit file name (audit-NNNNNN.jsonl)"),
            ));
        };
        let path = entry.path();
        let meta = std::fs::symlink_metadata(&path)?;
        if !meta.file_type().is_file() {
            return Err(std::io::Error::new(
                std::io::ErrorKind::InvalidData,
                format!("{name}: not a regular file"),
            ));
        }
        found.push((n, path));
    }
    found.sort_by_key(|(n, _)| *n);
    Ok(found.into_iter().map(|(_, p)| p).collect())
}

/// Where a record was read from.
#[derive(Debug, Clone)]
pub(crate) struct Location {
    pub file: PathBuf,
    /// 1-based.
    pub line: usize,
}

impl fmt::Display for Location {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let name = self
            .file
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
            .unwrap_or_else(|| self.file.display().to_string());
        write!(f, "{name} line {}", self.line)
    }
}

#[derive(Debug, Default)]
pub(crate) struct Scan {
    pub files: Vec<PathBuf>,
    pub records: Vec<Record>,
    pub locations: Vec<Location>,
    pub torn_tail: Option<(PathBuf, Vec<u8>)>,
    pub stop: Option<VerifyError>,
}

/// Read the directory. In strict mode the first unreadable line or file is returned as the error; in
/// lenient mode reading stops there and the error is kept in `stop`. I/O errors are always errors. A
/// directory that does not exist is an empty log (a fresh install).
pub(crate) fn scan(state_dir: &Path, lenient: bool) -> Result<Scan, VerifyError> {
    let files = match audit_files(state_dir) {
        Ok(f) => f,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound && !state_dir.exists() => Vec::new(),
        Err(e) if e.kind() == std::io::ErrorKind::InvalidData => {
            let err = VerifyError::Layout {
                path: state_dir.display().to_string(),
                problem: e.to_string(),
            };
            if lenient {
                return Ok(Scan {
                    stop: Some(err),
                    ..Scan::default()
                });
            }
            return Err(err);
        }
        Err(e) => return Err(io_err(state_dir, &e)),
    };
    let mut scan = Scan {
        files: files.clone(),
        ..Scan::default()
    };
    match scan_files(&files, &mut scan) {
        Ok(()) => Ok(scan),
        Err(e @ VerifyError::Io { .. }) => Err(e),
        Err(e) if lenient => {
            scan.stop = Some(e);
            Ok(scan)
        }
        Err(e) => Err(e),
    }
}

fn scan_files(files: &[PathBuf], scan: &mut Scan) -> Result<(), VerifyError> {
    let count = files.len();
    for (i, path) in files.iter().enumerate() {
        let is_last = i + 1 == count;
        let expected = file_name_for(i as u64 + 1);
        if path.file_name().and_then(|n| n.to_str()) != Some(expected.as_str()) {
            return Err(VerifyError::Layout {
                path: path.display().to_string(),
                problem: format!(
                    "expected {expected}: the files must be numbered from 1 without gaps"
                ),
            });
        }
        let bytes = std::fs::read(path).map_err(|e| io_err(path, &e))?;
        if bytes.is_empty() && !is_last {
            return Err(VerifyError::Layout {
                path: path.display().to_string(),
                problem: "empty file before the last file".into(),
            });
        }
        let mut start = 0usize;
        let mut line_no = 0usize;
        while start < bytes.len() {
            line_no += 1;
            let Some(rel) = bytes[start..].iter().position(|&b| b == b'\n') else {
                // A final segment without its newline.
                if is_last {
                    scan.torn_tail = Some((path.clone(), bytes[start..].to_vec()));
                    return Ok(());
                }
                return Err(VerifyError::Layout {
                    path: path.display().to_string(),
                    problem: format!(
                        "line {line_no} has no final newline, and this is not the last file"
                    ),
                });
            };
            let line = &bytes[start..start + rel];
            let location = Location {
                file: path.clone(),
                line: line_no,
            };
            let record = parse_line(line).map_err(|problem| VerifyError::Unparseable {
                path: path.display().to_string(),
                line: line_no,
                problem: format!("{problem} (expected seq {})", scan.records.len()),
            })?;
            scan.records.push(record);
            scan.locations.push(location);
            start += rel + 1;
        }
    }
    Ok(())
}

/// One line (without its newline) into a record. The line must be exactly the canonical JSON of the
/// record it holds.
fn parse_line(line: &[u8]) -> Result<Record, String> {
    if line.is_empty() {
        return Err("empty line".into());
    }
    let text = std::str::from_utf8(line).map_err(|e| format!("not UTF-8: {e}"))?;
    let record: Record =
        serde_json::from_str(text).map_err(|e| format!("not a valid record: {e}"))?;
    let canonical = record_line(&record).map_err(|e| format!("not canonical: {e}"))?;
    if canonical != text {
        return Err("not in canonical JSON form".into());
    }
    Ok(record)
}

/// Read every record, tolerating only an incomplete final line (reported in `torn_tail`).
///
/// This reads; it does not check the chain (see [`verify_records`]). A state directory that does not
/// exist is an empty log.
pub fn read_log(state_dir: &Path) -> Result<LogContents, VerifyError> {
    let scan = scan(state_dir, false)?;
    Ok(LogContents {
        records: scan.records,
        torn_tail: scan.torn_tail,
    })
}

/// Read as much as reads, for `guard audit accept-loss`: stops at the first unreadable line or file and
/// reports it. I/O errors are still errors. Pass the records to [`longest_valid_prefix`], then to
/// [`crate::writer::LogWriter::truncate_after`].
pub fn read_log_prefix(state_dir: &Path) -> Result<ReadPrefix, VerifyError> {
    let scan = scan(state_dir, true)?;
    Ok(ReadPrefix {
        records: scan.records,
        torn_tail: scan.torn_tail,
        first_unreadable: scan.stop,
    })
}

/// Incremental chain checker: verifying a slice and finding its longest valid prefix use the same rules.
#[derive(Default)]
struct ChainChecker {
    prev: Option<(u64, String, UnixMillis)>,
}

impl ChainChecker {
    fn push(&mut self, index: usize, r: &Record) -> Result<(), VerifyError> {
        let seq = index as u64;
        let bad = |problem: String| VerifyError::Bad { seq, problem };
        if r.seq != seq {
            return Err(bad(format!(
                "found seq {} where seq {seq} was expected (seq must increase by one from 0)",
                r.seq
            )));
        }
        if r.v != RECORD_VERSION {
            return Err(bad(format!(
                "record version {} (expected {RECORD_VERSION})",
                r.v
            )));
        }
        match &self.prev {
            None => {
                if r.ty != RecordType::Genesis {
                    return Err(bad(format!(
                        "the first record is {}, not genesis",
                        r.ty.as_str()
                    )));
                }
                if r.prev != crate::ZERO_HASH {
                    return Err(bad("genesis prev is not all zeros".into()));
                }
                let g: crate::payload::Genesis = r
                    .payload()
                    .map_err(|e| bad(format!("genesis data is not valid: {e}")))?;
                if g.chain_id.is_empty() {
                    return Err(bad("genesis has an empty chain id".into()));
                }
            }
            Some((_, prev_hash, prev_ts)) => {
                if r.ty == RecordType::Genesis {
                    return Err(bad("a second genesis record".into()));
                }
                if &r.prev != prev_hash {
                    return Err(bad(format!(
                        "prev {} does not match the hash {prev_hash} of seq {}",
                        r.prev,
                        seq - 1
                    )));
                }
                if r.ts < *prev_ts {
                    return Err(bad(format!(
                        "timestamp {} is earlier than {} of seq {}",
                        r.ts,
                        prev_ts,
                        seq - 1
                    )));
                }
            }
        }
        let computed = record_hash(r).map_err(|e| bad(format!("not canonical: {e}")))?;
        if computed != r.hash {
            return Err(bad(format!(
                "hash {} does not recompute (computed {computed})",
                r.hash
            )));
        }
        self.prev = Some((r.seq, r.hash.clone(), r.ts));
        Ok(())
    }
}

/// Check a sequence of records: canonical lines, `seq` +1, `prev` matches, `hash` recomputes, timestamps
/// never decrease, the first record is `genesis` with the zero `prev`. Returns the head.
///
/// Sequence numbers start at 0 (the genesis record) and equal the record's position, so the `seq` of a
/// [`VerifyError::Bad`] is also the index of the first bad record.
pub fn verify_records(records: &[Record]) -> Result<Option<AnchorHead>, VerifyError> {
    let mut checker = ChainChecker::default();
    for (i, r) in records.iter().enumerate() {
        checker.push(i, r)?;
    }
    Ok(records.last().map(Record::head))
}

/// Whether the log holds the record `head` names, with that hash.
pub fn contains_head(records: &[Record], head: &AnchorHead) -> bool {
    usize::try_from(head.seq)
        .ok()
        .and_then(|i| records.get(i))
        .is_some_and(|r| r.seq == head.seq && r.hash == head.hash)
}

/// `guard audit verify [--anchor seq:hash]`: read and verify a state directory, and optionally check that
/// a published head is contained in it.
pub fn verify_dir(
    state_dir: &Path,
    anchor: Option<&AnchorHead>,
) -> Result<Option<AnchorHead>, VerifyError> {
    verify_dir_report(state_dir, anchor).map(|r| r.head)
}

/// [`verify_dir`] with the details `guard audit verify` prints ([`VerifyReport`] implements `Display`).
/// A state directory that does not exist is an error here: verifying a mistyped path must not say "ok".
pub fn verify_dir_report(
    state_dir: &Path,
    anchor: Option<&AnchorHead>,
) -> Result<VerifyReport, VerifyError> {
    if !state_dir.is_dir() {
        return Err(VerifyError::Io {
            path: state_dir.display().to_string(),
            message: "not a directory".into(),
        });
    }
    let scan = scan(state_dir, false)?;
    let mut checker = ChainChecker::default();
    for (i, r) in scan.records.iter().enumerate() {
        if let Err(e) = checker.push(i, r) {
            return Err(match (e, scan.locations.get(i)) {
                (VerifyError::Bad { seq, problem }, Some(loc)) => VerifyError::Bad {
                    seq,
                    problem: format!("{problem} ({loc})"),
                },
                (e, _) => e,
            });
        }
    }
    if let Some(a) = anchor
        && !contains_head(&scan.records, a)
    {
        return Err(VerifyError::AnchorMissing(a.clone()));
    }
    Ok(VerifyReport {
        head: scan.records.last().map(Record::head),
        records: scan.records.len(),
        files: scan.files.len(),
        torn_tail: scan.torn_tail.map(|(p, _)| p),
        anchor_checked: anchor.cloned(),
    })
}

/// The longest prefix of `records` that verifies; used by `guard audit accept-loss`.
pub fn longest_valid_prefix(records: &[Record]) -> usize {
    let mut checker = ChainChecker::default();
    for (i, r) in records.iter().enumerate() {
        if checker.push(i, r).is_err() {
            return i;
        }
    }
    records.len()
}

/// The newest timestamp in the log, for the start-up clock check. The maximum over all records, so the
/// answer does not depend on the log having verified.
pub fn newest_ts(records: &[Record]) -> Option<UnixMillis> {
    records.iter().map(|r| r.ts).max()
}

#[cfg(test)]
#[path = "reader_tests.rs"]
mod tests;
