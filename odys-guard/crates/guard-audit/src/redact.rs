//! Redaction of credential-shaped strings in agent free text (DESIGN.md section 7).
//!
//! Replaces bearer tokens, private-key blocks, cloud access-key patterns, JWT-shaped strings and Guard's
//! own `ogd_` tokens with `[REDACTED:<kind>]`. Pattern matching misses secrets that do not look like one;
//! the log is still sensitive (SECURITY.md section 5.6).

/// Redact one string. Returns the new text and whether anything was replaced.
pub fn redact_str(s: &str) -> (String, bool) {
    let _ = s;
    unimplemented!("lane audit: redaction")
}

/// Redact every string inside a JSON value (keys untouched). Returns whether anything was replaced.
pub fn redact_value(v: &mut serde_json::Value) -> bool {
    let _ = v;
    unimplemented!("lane audit: redaction")
}
