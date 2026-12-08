//! The append-only writer: one `write` on an `O_APPEND` descriptor per record, then `fsync`, under an
//! exclusive lock on the state directory (a second writer refuses to start).
//!
//! Files are `audit-000001.jsonl`, `audit-000002.jsonl`, ... (DESIGN.md section 7). A file is closed
//! and the next one begun when the next line would take it past `max_file_bytes` (a single record larger
//! than that still goes into one file of its own). The directory is fsynced whenever a file is created,
//! renamed or moved aside, so a record that was acknowledged is reachable after a crash.

use crate::canonical::CanonicalError;
use crate::chain::{record_line, seal};
use crate::reader::{LogContents, audit_files, file_name_for, file_number};
use crate::record::{Record, RecordBody, RecordType};
use std::fs::{File, OpenOptions};
use std::io::{Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};

/// Files roll over to the next number once they reach this size.
pub const DEFAULT_MAX_FILE_BYTES: u64 = 64 * 1024 * 1024;

/// The lock file inside the state directory. Held with an exclusive `flock` for the writer's lifetime.
pub const LOCK_FILE_NAME: &str = "audit.lock";

#[derive(Debug, thiserror::Error)]
pub enum WriteError {
    #[error("state directory {0} is locked by another guard process")]
    Locked(PathBuf),
    #[error("audit i/o error: {0}")]
    Io(#[from] std::io::Error),
    #[error(transparent)]
    Canonical(#[from] CanonicalError),
    #[error("the log is not writable after an earlier failure; guard is not ready")]
    Poisoned,
    /// The log on disk is not what the caller read: nothing was changed.
    #[error("the log on disk does not match what was read: {0}")]
    Inconsistent(String),
    /// The record was refused before anything was written (the log is unchanged and stays writable).
    #[error("record refused: {0}")]
    Refused(String),
}

/// Owns the log of one state directory. Not `Clone`: there is one writer.
pub struct LogWriter {
    dir: PathBuf,
    max_file_bytes: u64,
    last: Option<Record>,
    poisoned: bool,
    /// Holds the exclusive lock until the writer is dropped.
    _lock: File,
    /// The open `O_APPEND` descriptor of the current file, `None` before the first file exists.
    file: Option<File>,
    /// The number of the current (newest) file, 0 when there is none.
    file_no: u64,
    /// The length of the current file.
    file_len: u64,
    /// False for a writer opened with [`LogWriter::open_for_recovery`] until `truncate_after` ran.
    positioned: bool,
    torn_moved_to: Option<PathBuf>,
}

impl std::fmt::Debug for LogWriter {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("LogWriter")
            .field("dir", &self.dir)
            .field("file_no", &self.file_no)
            .field("file_len", &self.file_len)
            .field("last_seq", &self.last.as_ref().map(|r| r.seq))
            .field("poisoned", &self.poisoned)
            .field("positioned", &self.positioned)
            .finish()
    }
}

fn inconsistent(msg: impl Into<String>) -> WriteError {
    WriteError::Inconsistent(msg.into())
}

fn sync_dir(dir: &Path) -> std::io::Result<()> {
    File::open(dir)?.sync_all()
}

/// Create the directory if needed (fsyncing its parent when it was created) and take the lock.
fn lock_dir(dir: &Path) -> Result<File, WriteError> {
    if !dir.exists() {
        std::fs::create_dir_all(dir)?;
        if let Some(parent) = dir.parent().filter(|p| !p.as_os_str().is_empty()) {
            sync_dir(parent)?;
        }
    }
    let lock_path = dir.join(LOCK_FILE_NAME);
    let lock = OpenOptions::new()
        .read(true)
        .write(true)
        .create(true)
        .truncate(false)
        .open(&lock_path)?;
    if let Err(e) = fs2::FileExt::try_lock_exclusive(&lock) {
        let contended = fs2::lock_contended_error();
        if e.kind() == std::io::ErrorKind::WouldBlock
            || (e.raw_os_error().is_some() && e.raw_os_error() == contended.raw_os_error())
        {
            return Err(WriteError::Locked(dir.to_path_buf()));
        }
        return Err(WriteError::Io(e));
    }
    sync_dir(dir)?;
    Ok(lock)
}

/// Read the last `n` bytes of a file of length `len`.
fn read_suffix(path: &Path, len: u64, n: u64) -> std::io::Result<Vec<u8>> {
    let mut f = File::open(path)?;
    f.seek(SeekFrom::Start(len - n))?;
    let mut buf = vec![0u8; usize::try_from(n).map_err(std::io::Error::other)?];
    f.read_exact(&mut buf)?;
    Ok(buf)
}

/// A free name `<file>.<tag>-<n>` beside `file`, smallest `n` from 1.
fn aside_name(file: &Path, tag: &str) -> Result<PathBuf, WriteError> {
    let name = file
        .file_name()
        .and_then(|n| n.to_str())
        .ok_or_else(|| inconsistent("audit file without a name"))?;
    for n in 1u32..100_000 {
        let candidate = file.with_file_name(format!("{name}.{tag}-{n}"));
        if !candidate.exists() && std::fs::symlink_metadata(&candidate).is_err() {
            return Ok(candidate);
        }
    }
    Err(inconsistent(format!("no free {tag} name beside {name}")))
}

/// Copy `bytes` to a new file at `to`, fsynced.
fn write_new_file(to: &Path, bytes: &[u8]) -> std::io::Result<()> {
    let mut f = OpenOptions::new().write(true).create_new(true).open(to)?;
    f.write_all(bytes)?;
    f.sync_all()
}

fn open_append(path: &Path) -> std::io::Result<File> {
    OpenOptions::new().append(true).open(path)
}

fn number_of(path: &Path) -> Result<u64, WriteError> {
    path.file_name()
        .and_then(|n| n.to_str())
        .and_then(file_number)
        .ok_or_else(|| inconsistent(format!("{} is not an audit file", path.display())))
}

impl LogWriter {
    /// Take the exclusive lock and open the directory for appending after `existing` (already read and
    /// verified by the caller). A torn final line in `existing` is moved aside to `<file>.torn-<n>`
    /// before anything is appended; the caller records that with a `recovered` record (the path is
    /// [`LogWriter::torn_moved_to`]).
    ///
    /// After taking the lock the writer checks that the files still end where `existing` ends (its
    /// last record, then its torn tail); if not, nothing is changed and the result is
    /// [`WriteError::Inconsistent`].
    pub fn open(
        dir: &Path,
        existing: &LogContents,
        max_file_bytes: u64,
    ) -> Result<Self, WriteError> {
        let lock = lock_dir(dir)?;
        let files = audit_files(dir)?;
        let mut lens = Vec::with_capacity(files.len());
        for f in &files {
            lens.push(std::fs::metadata(f)?.len());
        }

        // The torn tail must be the end of the newest file.
        let mut torn: Option<(PathBuf, u64, Vec<u8>)> = None;
        if let Some((tp, tb)) = &existing.torn_tail {
            let (Some(last_file), Some(&len)) = (files.last(), lens.last()) else {
                return Err(inconsistent(
                    "a torn tail was read but there is no audit file",
                ));
            };
            if last_file.file_name() != tp.file_name() {
                return Err(inconsistent(format!(
                    "the torn tail was read from {} but the newest file is {}",
                    tp.display(),
                    last_file.display()
                )));
            }
            let n = tb.len() as u64;
            if n == 0 || n > len || read_suffix(last_file, len, n)? != *tb {
                return Err(inconsistent(format!(
                    "{} does not end with the torn tail that was read",
                    last_file.display()
                )));
            }
            if let Some(l) = lens.last_mut() {
                *l -= n;
            }
            torn = Some((last_file.clone(), len, tb.clone()));
        }

        // The newest non-empty file must end with the last record read; only the newest file may be
        // empty.
        let last_nonempty = lens.iter().rposition(|&l| l > 0);
        match (last_nonempty, existing.records.last()) {
            (None, None) => {}
            (None, Some(_)) => {
                return Err(inconsistent(
                    "records were read but the audit files are empty",
                ));
            }
            (Some(i), None) => {
                return Err(inconsistent(format!(
                    "no records were read but {} holds data",
                    files[i].display()
                )));
            }
            (Some(i), Some(last)) => {
                if i + 1 < files.len().saturating_sub(1) {
                    return Err(inconsistent(
                        "more than one empty file at the end of the log",
                    ));
                }
                let mut want = record_line(last)?.into_bytes();
                want.push(b'\n');
                let n = want.len() as u64;
                if n > lens[i] || read_suffix(&files[i], lens[i], n)? != want {
                    return Err(inconsistent(format!(
                        "{} does not end with record seq {}",
                        files[i].display(),
                        last.seq
                    )));
                }
            }
        }

        // Move the torn tail aside: copy it out (fsynced), then cut it off the file.
        let mut torn_moved_to = None;
        if let Some((path, len, bytes)) = torn {
            let aside = aside_name(&path, "torn")?;
            write_new_file(&aside, &bytes)?;
            sync_dir(dir)?;
            let f = OpenOptions::new().write(true).open(&path)?;
            f.set_len(len - bytes.len() as u64)?;
            f.sync_all()?;
            sync_dir(dir)?;
            torn_moved_to = Some(aside);
        }

        let (file, file_no, file_len) = match (files.last(), lens.last()) {
            (Some(path), Some(&len)) => (Some(open_append(path)?), number_of(path)?, len),
            _ => (None, 0, 0),
        };
        Ok(LogWriter {
            dir: dir.to_path_buf(),
            max_file_bytes,
            last: existing.records.last().cloned(),
            poisoned: false,
            _lock: lock,
            file,
            file_no,
            file_len,
            positioned: true,
            torn_moved_to,
        })
    }

    /// Take the lock on a log that may not verify or even read, for `guard audit accept-loss`. The writer
    /// refuses to append until [`LogWriter::truncate_after`] has cut the log back to a prefix that
    /// verifies.
    pub fn open_for_recovery(dir: &Path, max_file_bytes: u64) -> Result<Self, WriteError> {
        let lock = lock_dir(dir)?;
        Ok(LogWriter {
            dir: dir.to_path_buf(),
            max_file_bytes,
            last: None,
            poisoned: false,
            _lock: lock,
            file: None,
            file_no: 0,
            file_len: 0,
            positioned: false,
            torn_moved_to: None,
        })
    }

    /// Seal, write and fsync one record. On any I/O failure the writer is poisoned and refuses further
    /// appends (Guard reports not ready). A record refused before anything was written (a body that
    /// has no canonical form, a timestamp earlier than the last record's, a first record that is not
    /// `genesis` or a second `genesis`) returns an error and leaves the writer usable.
    pub fn append(&mut self, body: RecordBody) -> Result<Record, WriteError> {
        if self.poisoned {
            return Err(WriteError::Poisoned);
        }
        if !self.positioned {
            return Err(WriteError::Refused(
                "the writer was opened for recovery and the log has not been cut back yet".into(),
            ));
        }
        match &self.last {
            None if body.ty != RecordType::Genesis => {
                return Err(WriteError::Refused(format!(
                    "the first record of a log must be genesis, not {}",
                    body.ty.as_str()
                )));
            }
            Some(_) if body.ty == RecordType::Genesis => {
                return Err(WriteError::Refused("the log already has a genesis".into()));
            }
            Some(last) if body.ts < last.ts => {
                return Err(WriteError::Refused(format!(
                    "timestamp {} is earlier than {} of seq {}",
                    body.ts, last.ts, last.seq
                )));
            }
            _ => {}
        }
        if crate::time::UnixMillis::parse_rfc3339(&body.ts.to_rfc3339()) != Ok(body.ts) {
            return Err(WriteError::Refused(format!(
                "timestamp {} ms has no RFC 3339 form that reads back",
                body.ts.0
            )));
        }
        let record = seal(body, self.last.as_ref())?;
        let mut line = record_line(&record)?.into_bytes();
        line.push(b'\n');
        match self.write_line(&line) {
            Ok(()) => {
                self.last = Some(record.clone());
                Ok(record)
            }
            Err(e) => {
                self.poisoned = true;
                Err(WriteError::Io(e))
            }
        }
    }

    fn write_line(&mut self, line: &[u8]) -> std::io::Result<()> {
        let len = line.len() as u64;
        let rotate = self.file_len > 0 && self.file_len.saturating_add(len) > self.max_file_bytes;
        if self.file.is_none() || rotate {
            let next = self.file_no + 1;
            let path = self.dir.join(file_name_for(next));
            let f = OpenOptions::new()
                .append(true)
                .create_new(true)
                .open(&path)?;
            sync_dir(&self.dir)?;
            self.file = Some(f);
            self.file_no = next;
            self.file_len = 0;
        }
        let Some(f) = self.file.as_mut() else {
            return Err(std::io::Error::other("no open audit file"));
        };
        f.write_all(line)?;
        f.sync_data()?;
        self.file_len += len;
        Ok(())
    }

    pub fn last(&self) -> Option<&Record> {
        self.last.as_ref()
    }
    pub fn dir(&self) -> &Path {
        &self.dir
    }
    pub fn is_poisoned(&self) -> bool {
        self.poisoned
    }
    pub fn max_file_bytes(&self) -> u64 {
        self.max_file_bytes
    }
    /// Where [`LogWriter::open`] moved a torn final line, if it found one.
    pub fn torn_moved_to(&self) -> Option<&Path> {
        self.torn_moved_to.as_deref()
    }
    /// The file the next record goes to (unless it rolls over), `None` before the first file exists.
    pub fn current_file(&self) -> Option<PathBuf> {
        (self.file_no > 0).then(|| self.dir.join(file_name_for(self.file_no)))
    }

    /// Move every record after `keep` (exclusive count) aside to `<file>.lost-<n>`, kept, never deleted;
    /// used by `guard audit accept-loss`.
    ///
    /// `all` is what was read (for a damaged log, [`crate::reader::read_log_prefix`]); the first `keep`
    /// lines on disk must be exactly the canonical lines of `all[..keep]`, or nothing is changed.
    /// Everything after them (later records, unreadable lines, a torn tail, later files) is moved
    /// aside: the part of the file that holds the cut is copied to `<file>.lost-<n>` and cut off, later
    /// files are renamed to `<file>.lost-<n>`. Returns the paths moved aside. Afterwards the writer
    /// appends after `all[keep - 1]` (or starts a new log with genesis when `keep` is 0).
    pub fn truncate_after(
        &mut self,
        keep: usize,
        all: &[Record],
    ) -> Result<Vec<PathBuf>, WriteError> {
        if self.poisoned {
            return Err(WriteError::Poisoned);
        }
        if keep > all.len() {
            return Err(inconsistent(format!(
                "asked to keep {keep} records of {}",
                all.len()
            )));
        }
        let files = audit_files(&self.dir)?;

        // Find the file and byte offset where line `keep` begins, checking the kept lines on the way.
        let mut cut: Option<(usize, u64, u64)> = None; // (file index, offset, file length)
        let mut seen = 0usize;
        for (fi, path) in files.iter().enumerate() {
            let bytes = std::fs::read(path)?;
            let mut offset = 0usize;
            while seen < keep && offset < bytes.len() {
                let Some(rel) = bytes[offset..].iter().position(|&b| b == b'\n') else {
                    break;
                };
                let line = &bytes[offset..offset + rel];
                if record_line(&all[seen])?.as_bytes() != line {
                    return Err(inconsistent(format!(
                        "line for seq {} in {} is not the record that was read",
                        all[seen].seq,
                        path.display()
                    )));
                }
                seen += 1;
                offset += rel + 1;
            }
            if seen == keep {
                cut = Some((fi, offset as u64, bytes.len() as u64));
                break;
            }
            if offset < bytes.len() {
                return Err(inconsistent(format!(
                    "{} has an incomplete line before seq {}",
                    path.display(),
                    seen
                )));
            }
        }
        let (cut_index, cut_offset, cut_len) = match cut {
            Some(c) => c,
            None if keep == 0 => (0, 0, 0), // no files at all
            None => {
                return Err(inconsistent(format!(
                    "the files hold fewer than {keep} complete records"
                )));
            }
        };

        let mut moved = Vec::new();
        // Later files, newest first, renamed aside whole.
        for path in files.iter().skip(cut_index + 1).rev() {
            let aside = aside_name(path, "lost")?;
            std::fs::rename(path, &aside)?;
            sync_dir(&self.dir)?;
            moved.push(aside);
        }
        // The rest of the file that holds the cut.
        if let Some(path) = files.get(cut_index)
            && cut_offset < cut_len
        {
            let tail = read_suffix(path, cut_len, cut_len - cut_offset)?;
            let aside = aside_name(path, "lost")?;
            write_new_file(&aside, &tail)?;
            sync_dir(&self.dir)?;
            let f = OpenOptions::new().write(true).open(path)?;
            f.set_len(cut_offset)?;
            f.sync_all()?;
            sync_dir(&self.dir)?;
            moved.push(aside);
        }
        moved.reverse();

        // Reposition after the kept prefix.
        match files.get(cut_index) {
            Some(path) => {
                self.file = Some(open_append(path)?);
                self.file_no = number_of(path)?;
                self.file_len = cut_offset;
            }
            None => {
                self.file = None;
                self.file_no = 0;
                self.file_len = 0;
            }
        }
        self.last = keep.checked_sub(1).map(|i| all[i].clone());
        self.positioned = true;
        Ok(moved)
    }
}

#[cfg(test)]
mod tests {
    #![allow(clippy::unwrap_used)]
    use super::*;
    use crate::time::UnixMillis;
    use serde_json::json;

    fn genesis() -> RecordBody {
        RecordBody::new(
            RecordType::Genesis,
            UnixMillis(1_796_725_000_000),
            json!({"chain_id": "c", "cluster_uid": "u", "guard_version": "0.1.0"}),
        )
    }

    #[test]
    fn an_io_failure_poisons_the_writer() {
        let d = tempfile::tempdir().unwrap();
        let mut w = LogWriter::open(d.path(), &LogContents::default(), 1 << 20).unwrap();
        let g = w.append(genesis()).unwrap();
        // Swap the descriptor for a read-only one: the next write fails.
        let path = w.current_file().unwrap();
        w.file = Some(File::open(&path).unwrap());
        let body = RecordBody::new(RecordType::Startup, g.ts, json!({}));
        assert!(matches!(w.append(body.clone()), Err(WriteError::Io(_))));
        assert!(w.is_poisoned());
        assert!(matches!(w.append(body), Err(WriteError::Poisoned)));
        assert!(matches!(
            w.truncate_after(0, &[]),
            Err(WriteError::Poisoned)
        ));
        assert_eq!(w.last(), Some(&g));
    }

    #[test]
    fn a_refused_record_does_not_poison() {
        let d = tempfile::tempdir().unwrap();
        let mut w = LogWriter::open(d.path(), &LogContents::default(), 1 << 20).unwrap();
        let float = RecordBody::new(RecordType::Genesis, UnixMillis(0), json!({"x": 1.5}));
        assert!(matches!(w.append(float), Err(WriteError::Canonical(_))));
        assert!(!w.is_poisoned());
        assert!(w.current_file().is_none(), "nothing was written");
        let far = RecordBody {
            ts: UnixMillis(i64::MAX),
            ..genesis()
        };
        assert!(matches!(w.append(far), Err(WriteError::Refused(_))));
        assert!(!w.is_poisoned());
        w.append(genesis()).unwrap();
    }
}
