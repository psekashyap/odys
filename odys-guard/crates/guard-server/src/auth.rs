//! Authentication (API.md section 2): Guard tokens (`ogd_agent_…`, `ogd_op_…`; only their SHA-256 is
//! stored), ServiceAccount tokens through TokenReview, class separation per listener, the failed
//! authentication limit per source address and the request rate limit per principal.
//!
//! Tokens files: one principal per line, `<principal> sha256:<hex>`; `#` starts a comment.

use guard_core::principal::Principal;

/// Generate a new token of a class (`agent` or `op`): `ogd_<class>_` and 256 random bits, base32.
pub fn new_token(class: &str) -> String {
    let _ = class;
    unimplemented!("lane interfaces: token generation")
}

/// The line for the tokens file.
pub fn token_line(principal: &Principal, token: &str) -> String {
    let _ = (principal, token);
    unimplemented!("lane interfaces: token line")
}
