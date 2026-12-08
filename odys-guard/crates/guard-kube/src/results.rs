//! How an API server answer maps to `ExecResult` (DESIGN.md section 8, "Results"). Shared by the real
//! executor and the fake so the two cannot drift.

use guard_core::mutation::{DryRunAnswer, ExecResult};

/// The Status reason recorded for a mutation this build does not execute (Phase 2 actions).
pub const UNSUPPORTED: &str = "NotSupported";

pub fn error(
    reason: &str,
    http_status: Option<u16>,
    status_reason: Option<&str>,
    causes: &[&str],
) -> ExecResult {
    ExecResult::Error {
        reason: reason.to_string(),
        http_status,
        status_reason: status_reason.map(str::to_string),
        causes: causes.iter().map(|c| c.to_string()).collect(),
        attempts: 1,
    }
}

/// Map an error status. `test_failed` says that a 422 was verified to be a failed JSON Patch `test`
/// (the pins no longer hold); any other 422 is `rejected`.
pub fn from_status(
    code: u16,
    status_reason: Option<&str>,
    causes: &[&str],
    test_failed: bool,
) -> ExecResult {
    match code {
        403 => ExecResult::Forbidden {
            status_reason: status_reason.map(str::to_string),
            attempts: 1,
        },
        409 => error("conflict", Some(code), status_reason, causes),
        422 if test_failed => error("conflict", Some(code), status_reason, causes),
        429 if causes.contains(&"DisruptionBudget") => {
            error("pdb_refused", Some(code), status_reason, causes)
        }
        429 => error("rate_limited", Some(code), status_reason, causes),
        500..=599 => ExecResult::Indeterminate {
            detail: match status_reason {
                Some(r) => format!("HTTP {code} {r}"),
                None => format!("HTTP {code}"),
            },
            attempts: 1,
        },
        // Anything else that is not a success, including 1xx and 3xx: nothing was applied.
        _ => error("rejected", Some(code), status_reason, causes),
    }
}

/// The result with its attempt count set (a write re-sent after a 409).
pub fn with_attempts(mut r: ExecResult, n: u32) -> ExecResult {
    match &mut r {
        ExecResult::Ok { attempts }
        | ExecResult::Error { attempts, .. }
        | ExecResult::Forbidden { attempts, .. }
        | ExecResult::Timeout { attempts }
        | ExecResult::Indeterminate { attempts, .. } => *attempts = n,
    }
    r
}

pub fn unreachable() -> ExecResult {
    error("unreachable", None, None, &[])
}

pub fn unsupported() -> ExecResult {
    error("rejected", None, Some(UNSUPPORTED), &[])
}

pub fn dry_run_failed(reason: &str) -> DryRunAnswer {
    DryRunAnswer {
        http_status: None,
        status_reason: Some(reason.to_string()),
        causes: vec![],
        would_select: None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn reason(r: &ExecResult) -> &str {
        match r {
            ExecResult::Error { reason, .. } => reason,
            ExecResult::Forbidden { .. } => "forbidden",
            ExecResult::Indeterminate { .. } => "indeterminate",
            ExecResult::Timeout { .. } => "timeout",
            ExecResult::Ok { .. } => "ok",
        }
    }

    #[test]
    fn result_table() {
        assert_eq!(
            reason(&from_status(403, Some("Forbidden"), &[], false)),
            "forbidden"
        );
        assert_eq!(
            reason(&from_status(409, Some("Conflict"), &[], false)),
            "conflict"
        );
        assert_eq!(
            reason(&from_status(422, Some("Invalid"), &[], true)),
            "conflict"
        );
        assert_eq!(
            reason(&from_status(422, Some("Invalid"), &[], false)),
            "rejected"
        );
        assert_eq!(
            reason(&from_status(
                429,
                Some("TooManyRequests"),
                &["DisruptionBudget"],
                false
            )),
            "pdb_refused"
        );
        assert_eq!(reason(&from_status(429, None, &[], false)), "rate_limited");
        assert_eq!(
            reason(&from_status(404, Some("NotFound"), &[], false)),
            "rejected"
        );
        assert_eq!(reason(&from_status(400, None, &[], false)), "rejected");
        assert_eq!(reason(&from_status(500, None, &[], false)), "indeterminate");
        assert_eq!(reason(&from_status(503, None, &[], false)), "indeterminate");
        assert_eq!(reason(&unreachable()), "unreachable");
        assert_eq!(reason(&unsupported()), "rejected");
    }
}
