//! RFC 8785 (JCS) canonical JSON for values that contain no floating-point numbers.
//!
//! Guard's records and hashed objects hold strings, integers, booleans, null, arrays and objects only, so
//! JCS reduces to: object members sorted by the UTF-16 code units of their names, no insignificant
//! whitespace, integers in shortest decimal form, and the JSON.stringify string escaping. A float is an
//! error, never a silent conversion. This module is written out by hand so that no feature of
//! `serde_json` elsewhere in the dependency tree (such as `preserve_order`) can change the bytes.

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum CanonicalError {
    #[error("floating-point number at {0}: canonical form needs integers only")]
    Float(String),
}

/// Canonical JSON text of `v`.
pub fn to_canonical_string(v: &serde_json::Value) -> Result<String, CanonicalError> {
    let _ = v;
    unimplemented!("lane audit: canonical JSON")
}

/// Canonical JSON of any serialisable value.
pub fn to_canonical<T: serde::Serialize>(v: &T) -> Result<String, CanonicalError> {
    let value = serde_json::to_value(v).map_err(|e| CanonicalError::Float(e.to_string()))?;
    to_canonical_string(&value)
}

/// `sha256:<hex>` of the canonical JSON of `v`.
pub fn canonical_sha256<T: serde::Serialize>(v: &T) -> Result<String, CanonicalError> {
    Ok(crate::sha256_tagged(to_canonical(v)?.as_bytes()))
}
