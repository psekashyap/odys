//! The hash chain: computing a record's hash and sealing a body into a record.

use crate::canonical::CanonicalError;
use crate::record::{RECORD_VERSION, Record, RecordBody};

/// `sha256:` of the canonical JSON of `record` without its `hash` field.
pub fn record_hash(record: &Record) -> Result<String, CanonicalError> {
    // TEMP stand-in (kernel lane).
    let mut v = serde_json::to_value(record).map_err(|e| CanonicalError::Float(e.to_string()))?;
    if let Some(m) = v.as_object_mut() {
        m.remove("hash");
    }
    Ok(crate::sha256_tagged(
        crate::canonical::to_canonical_string(&v)?.as_bytes(),
    ))
}

/// Turn a body into the next record after `prev` (`None` for the first record of a new log).
pub fn seal(body: RecordBody, prev: Option<&Record>) -> Result<Record, CanonicalError> {
    let (seq, prev_hash) = match prev {
        Some(p) => (p.seq + 1, p.hash.clone()),
        None => (0, crate::ZERO_HASH.to_string()),
    };
    let mut r = Record {
        v: RECORD_VERSION,
        seq,
        ts: body.ts,
        ty: body.ty,
        action_id: body.action_id,
        policy_sha256: body.policy_sha256,
        redacted: body.redacted,
        data: body.data,
        prev: prev_hash,
        hash: String::new(),
    };
    r.hash = record_hash(&r)?;
    Ok(r)
}

/// The canonical line for a record (no trailing newline).
pub fn record_line(record: &Record) -> Result<String, CanonicalError> {
    crate::canonical::to_canonical(record)
}
