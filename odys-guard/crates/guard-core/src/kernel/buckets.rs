//! Integer token buckets (POLICY.md section 9).

use guard_audit::{Dur, UnixMillis};
use serde::{Deserialize, Serialize};

/// A bucket's level and the time of its last refill step. A bucket never debited is full.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BucketState {
    pub level: i64,
    pub last: UnixMillis,
}

/// The exact refill rule: `n = floor((now - last) / refill_every)`, `level = min(capacity, level + n)`,
/// `last = last + n × refill_every`, or `now` when the bucket is then full.
pub fn refill(b: BucketState, capacity: i64, refill_every: Dur, now: UnixMillis) -> BucketState {
    let _ = (b, capacity, refill_every, now);
    unimplemented!("lane kernel: refill")
}
