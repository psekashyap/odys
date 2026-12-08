//! Freeze windows (POLICY.md section 12): weekly windows in an IANA time zone (compiled-in tz data, no
//! I/O), absolute windows, and Guard's run-time freeze.

use crate::policy::Freeze;
use guard_audit::UnixMillis;

/// Whether `freeze` covers `now` for this namespace and action. Returns the end of the covering window
/// when known (for `detail.until` and `retry_after_seconds`).
pub fn freeze_covers(
    freeze: &Freeze,
    namespace: Option<&str>,
    action: &str,
    now: UnixMillis,
) -> Option<Option<UnixMillis>> {
    let _ = (freeze, namespace, action, now);
    unimplemented!("lane kernel: freeze windows")
}
