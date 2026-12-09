//! Integer token buckets, replayed (POLICY.md section 9).
//!
//! Written from the rule in POLICY.md, not from the kernel: a bucket holds a level and the time of
//! its last refill step; at `now`, `n = floor((now - last) / refill_every)`,
//! `level = min(capacity, level + n)`, and `last = last + n × refill_every`, or `now` when the
//! bucket is then full. A bucket never debited is full.

use guard_audit::{Dur, UnixMillis};

/// A bucket as the replay knows it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Bucket {
    pub level: i64,
    pub last: UnixMillis,
}

/// `capacity` tokens, one more every `refill_every`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Config {
    pub capacity: i64,
    pub refill_every: Dur,
}

impl Bucket {
    /// A bucket nothing was taken from yet.
    pub fn full(cfg: Config, now: UnixMillis) -> Bucket {
        Bucket {
            level: cfg.capacity.max(0),
            last: now,
        }
    }

    /// The bucket at `now`. Time that runs backwards refills nothing, and neither does an interval
    /// that is not positive.
    pub fn at(self, cfg: Config, now: UnixMillis) -> Bucket {
        let capacity = cfg.capacity.max(0);
        let elapsed = now.0.saturating_sub(self.last.0);
        let whole = if cfg.refill_every.0 > 0 && elapsed > 0 {
            elapsed / cfg.refill_every.0
        } else {
            0
        };
        let level = self.level.saturating_add(whole).min(capacity);
        let last = if level >= capacity {
            self.last.max(now)
        } else {
            UnixMillis(
                self.last
                    .0
                    .saturating_add(whole.saturating_mul(cfg.refill_every.0)),
            )
        };
        Bucket { level, last }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn cfg(capacity: i64, every: i64) -> Config {
        Config {
            capacity,
            refill_every: Dur(every),
        }
    }
    fn b(level: i64, last: i64) -> Bucket {
        Bucket {
            level,
            last: UnixMillis(last),
        }
    }

    #[test]
    fn whole_intervals_only() {
        assert_eq!(b(0, 0).at(cfg(3, 10), UnixMillis(9)), b(0, 0));
        assert_eq!(b(0, 0).at(cfg(3, 10), UnixMillis(10)), b(1, 10));
        // The part of an interval that has passed is kept for the next token.
        assert_eq!(b(0, 0).at(cfg(3, 10), UnixMillis(25)), b(2, 20));
    }

    #[test]
    fn a_full_bucket_keeps_no_credit() {
        assert_eq!(b(2, 0).at(cfg(3, 10), UnixMillis(37)), b(3, 37));
        assert_eq!(b(3, 0).at(cfg(3, 10), UnixMillis(5)), b(3, 5));
        assert_eq!(Bucket::full(cfg(4, 10), UnixMillis(7)), b(4, 7));
    }

    #[test]
    fn a_lower_capacity_clamps_and_time_backwards_refills_nothing() {
        assert_eq!(b(5, 100).at(cfg(2, 10), UnixMillis(100)).level, 2);
        assert_eq!(b(0, 100).at(cfg(3, 10), UnixMillis(50)), b(0, 100));
        assert_eq!(b(0, 0).at(cfg(3, 0), UnixMillis(1_000)), b(0, 0));
    }
}
