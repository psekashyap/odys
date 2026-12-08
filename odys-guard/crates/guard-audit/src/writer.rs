//! The append-only writer: one `write` on an `O_APPEND` descriptor per record, then `fsync`, under an
//! exclusive lock on the state directory (a second writer refuses to start).

use crate::canonical::CanonicalError;
use crate::reader::LogContents;
use crate::record::{Record, RecordBody};
use std::path::{Path, PathBuf};

/// Files roll over to the next number once they reach this size.
pub const DEFAULT_MAX_FILE_BYTES: u64 = 64 * 1024 * 1024;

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
}

/// Owns the log of one state directory. Not `Clone`: there is one writer.
pub struct LogWriter {
    dir: PathBuf,
    max_file_bytes: u64,
    last: Option<Record>,
    poisoned: bool,
    // lane audit: the lock file handle and the open O_APPEND file go here.
}

impl LogWriter {
    /// Take the exclusive lock and open the directory for appending after `existing` (already read and
    /// verified by the caller). A torn final line in `existing` is moved aside to `<file>.torn-<n>`
    /// before anything is appended; the caller records that with a `recovered` record.
    pub fn open(
        dir: &Path,
        existing: &LogContents,
        max_file_bytes: u64,
    ) -> Result<Self, WriteError> {
        let _ = (existing, max_file_bytes);
        let _ = LogWriter {
            dir: dir.to_path_buf(),
            max_file_bytes,
            last: None,
            poisoned: false,
        };
        unimplemented!("lane audit: open writer")
    }

    /// Seal, write and fsync one record. On any failure the writer is poisoned and refuses further
    /// appends (Guard reports not ready).
    pub fn append(&mut self, body: RecordBody) -> Result<Record, WriteError> {
        let _ = body;
        unimplemented!("lane audit: append")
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

    /// Move every record after `keep` (exclusive count) aside to `<file>.lost-<n>`, kept, never deleted;
    /// used by `guard audit accept-loss`.
    pub fn truncate_after(
        &mut self,
        keep: usize,
        all: &[Record],
    ) -> Result<Vec<PathBuf>, WriteError> {
        let _ = (keep, all);
        unimplemented!("lane audit: truncate for accept-loss")
    }
}
