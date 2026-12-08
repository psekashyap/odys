//! ODYS Guard audit log (DESIGN.md section 7).
//!
//! This crate owns the on-disk format of the log and nothing else: record types and their payloads,
//! RFC 8785 canonical JSON, the SHA-256 hash chain, the append-only writer, verification and the
//! redaction of agent free text. It does no Kubernetes or network I/O. `guard-core` (the kernel) uses
//! only its types, canonical JSON and hashing; the file writer and verifier are used by the server and
//! the CLI.

pub mod canonical;
pub mod chain;
pub mod payload;
pub mod reader;
pub mod record;
pub mod redact;
pub mod time;
pub mod writer;

pub use record::{AnchorHead, Record, RecordBody, RecordType};
pub use time::{Dur, UnixMillis};

/// `sha256:` followed by 64 lowercase hex digits.
pub fn sha256_tagged(bytes: &[u8]) -> String {
    use sha2::{Digest, Sha256};
    format!("sha256:{}", hex::encode(Sha256::digest(bytes)))
}

/// The all-zero `prev` of the genesis record.
pub const ZERO_HASH: &str =
    "sha256:0000000000000000000000000000000000000000000000000000000000000000";
