//! Integer token buckets (POLICY.md section 9).

use crate::action::ActionName;
use crate::policy::{Bucket, Policy};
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
///
/// A non-positive `refill_every` (which validation never lets through) refills nothing. A `now` before
/// `last` refills nothing. The level is never above `capacity` afterwards (the clamp of a reload).
pub fn refill(b: BucketState, capacity: i64, refill_every: Dur, now: UnixMillis) -> BucketState {
    let capacity = capacity.max(0);
    let n = if refill_every.0 > 0 && now.0 > b.last.0 {
        (now.0 - b.last.0) / refill_every.0
    } else {
        0
    };
    let level = b.level.saturating_add(n).min(capacity);
    let last = if level >= capacity {
        if now.0 > b.last.0 { now } else { b.last }
    } else {
        UnixMillis(b.last.0.saturating_add(n.saturating_mul(refill_every.0)))
    };
    BucketState { level, last }
}

/// The state of a bucket id at `now`: refilled from what is stored, or full if never debited.
pub fn level_at(stored: Option<&BucketState>, cfg: Bucket, now: UnixMillis) -> BucketState {
    match stored {
        Some(b) => refill(*b, cfg.capacity, cfg.refill_every, now),
        None => BucketState {
            level: cfg.capacity.max(0),
            last: now,
        },
    }
}

/// Milliseconds until an empty bucket holds a token again (`None` if it never will).
pub fn wait_for_token(b: BucketState, cfg: Bucket, now: UnixMillis) -> Option<Dur> {
    if b.level >= 1 {
        return Some(Dur::ZERO);
    }
    if cfg.refill_every.0 <= 0 || cfg.capacity < 1 {
        return None;
    }
    let next = b.last.0.saturating_add(cfg.refill_every.0);
    Some(Dur((next - now.0).max(0)))
}

/// The four bucket scopes, in the order they are judged and reported.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Scope {
    Action,
    Target,
    Requester,
    Global,
}

impl Scope {
    pub fn as_str(self) -> &'static str {
        match self {
            Scope::Action => "action",
            Scope::Target => "target",
            Scope::Requester => "requester",
            Scope::Global => "global",
        }
    }
}

/// The bucket ids and their configuration for one action start: `action:<name>`, `target:<key>`,
/// `requester:<principal>`, `global`.
pub fn buckets_for(
    policy: &Policy,
    action: ActionName,
    target_key: &str,
    principal: &str,
) -> Vec<(Scope, String, Bucket)> {
    let mut out = Vec::with_capacity(4);
    if let Some(b) = policy.common(action).budget {
        out.push((Scope::Action, format!("action:{}", action.as_str()), b));
    }
    out.push((
        Scope::Target,
        format!("target:{target_key}"),
        policy.budgets.per_target,
    ));
    let rb = policy
        .requester(principal)
        .and_then(|r| r.budget)
        .unwrap_or(policy.budgets.per_requester);
    out.push((Scope::Requester, format!("requester:{principal}"), rb));
    out.push((Scope::Global, "global".to_string(), policy.budgets.global));
    out
}

/// The configuration of a stored bucket id under `policy` (for the clamp at a reload).
pub fn config_of(policy: &Policy, id: &str) -> Option<Bucket> {
    if id == "global" {
        return Some(policy.budgets.global);
    }
    if id.starts_with("target:") {
        return Some(policy.budgets.per_target);
    }
    if let Some(p) = id.strip_prefix("requester:") {
        return Some(
            policy
                .requester(p)
                .and_then(|r| r.budget)
                .unwrap_or(policy.budgets.per_requester),
        );
    }
    if let Some(a) = id.strip_prefix("action:") {
        return ActionName::parse(a).and_then(|a| policy.common(a).budget);
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    fn b(level: i64, last: i64) -> BucketState {
        BucketState {
            level,
            last: UnixMillis(last),
        }
    }

    #[test]
    fn refill_counts_whole_intervals_only() {
        let r = refill(b(0, 0), 3, Dur(10), UnixMillis(25));
        assert_eq!(r, b(2, 20));
        let r = refill(b(0, 0), 3, Dur(10), UnixMillis(9));
        assert_eq!(r, b(0, 0));
    }

    #[test]
    fn refill_full_moves_last_to_now() {
        let r = refill(b(2, 0), 3, Dur(10), UnixMillis(37));
        assert_eq!(r, b(3, 37));
        let r = refill(b(3, 0), 3, Dur(10), UnixMillis(5));
        assert_eq!(r, b(3, 5));
    }

    #[test]
    fn refill_clamps_to_a_lower_capacity_and_never_raises() {
        let r = refill(b(5, 100), 2, Dur(10), UnixMillis(100));
        assert_eq!(r.level, 2);
        let r = refill(b(1, 100), 2, Dur(10), UnixMillis(105));
        assert_eq!(r, b(1, 100));
    }

    #[test]
    fn refill_ignores_time_running_backwards_and_bad_intervals() {
        assert_eq!(refill(b(0, 100), 3, Dur(10), UnixMillis(50)), b(0, 100));
        assert_eq!(refill(b(0, 0), 3, Dur(0), UnixMillis(1000)), b(0, 0));
        assert_eq!(refill(b(0, 0), 3, Dur(-5), UnixMillis(1000)), b(0, 0));
    }

    #[test]
    fn never_debited_is_full() {
        let cfg = Bucket {
            capacity: 4,
            refill_every: Dur(10),
        };
        assert_eq!(level_at(None, cfg, UnixMillis(7)), b(4, 7));
    }

    #[test]
    fn wait_for_token_is_the_rest_of_the_interval() {
        let cfg = Bucket {
            capacity: 1,
            refill_every: Dur(100),
        };
        assert_eq!(wait_for_token(b(0, 50), cfg, UnixMillis(80)), Some(Dur(70)));
        assert_eq!(wait_for_token(b(1, 50), cfg, UnixMillis(80)), Some(Dur(0)));
    }

    #[test]
    fn bucket_ids_and_configs() {
        let p = Policy::builtin_default();
        let ids = buckets_for(&p, ActionName::Restart, "shop/Deployment/x", "agent:a");
        let names: Vec<&str> = ids.iter().map(|(_, id, _)| id.as_str()).collect();
        assert_eq!(
            names,
            vec![
                "action:restart",
                "target:shop/Deployment/x",
                "requester:agent:a",
                "global"
            ]
        );
        for (_, id, cfg) in &ids {
            assert_eq!(config_of(&p, id), Some(*cfg));
        }
        assert_eq!(config_of(&p, "bogus"), None);
    }
}
