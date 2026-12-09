//! The policy values of a `policy_loaded` record that the rules need.
//!
//! A `policy_loaded` record carries the effective policy in full (DESIGN.md section 7). The checker
//! reads from it, as plain JSON: the bucket configurations (`budgets.*`, `requesters[].budget`,
//! `actions.<name>.budget`), the cooldowns (`actions.<name>.cooldown`, `cooldowns.namespace`,
//! `cooldowns.global`) and the freezes. Every answer says whether the policy gives the value, does
//! not have one, or cannot be read there, so a rule never guesses.

use crate::bucket::Config;
use guard_audit::{Dur, UnixMillis};
use serde_json::Value;

/// One value looked up in the policy.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Lookup<T> {
    Known(T),
    /// The policy has no such setting (an action it does not list, a bucket id of no known scope).
    Absent,
    /// The setting should be there and cannot be read.
    Unreadable,
}

/// What one policy freeze says about a start.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum FreezeSays {
    /// A blocking freeze covers the start; the freeze's name.
    Covers(String),
    /// No blocking freeze with a window the checker can compute covers it.
    Clear,
    /// A blocking freeze with a weekly window could cover it: weekly windows (a time zone, daylight
    /// saving) are not computed here. Or the freezes cannot be read.
    Unknown(String),
}

#[derive(Clone, Debug)]
pub struct PolicyView {
    json: Value,
}

fn dur(v: Option<&Value>) -> Option<Dur> {
    Dur::parse(v?.as_str()?).ok()
}

fn config(v: &Value) -> Option<Config> {
    Some(Config {
        capacity: v.get("capacity")?.as_i64()?,
        refill_every: dur(v.get("refill_every"))?,
    })
}

fn lookup<T>(v: Option<T>) -> Lookup<T> {
    v.map_or(Lookup::Unreadable, Lookup::Known)
}

/// `["*"]` or a list of names.
fn selector_matches(sel: Option<&Value>, item: &str) -> Option<bool> {
    let list = sel?.as_array()?;
    let mut any = false;
    for s in list {
        let s = s.as_str()?;
        any |= s == "*" || s == item;
    }
    Some(any)
}

fn selector_is_all(sel: Option<&Value>) -> Option<bool> {
    selector_matches(sel, "*")
}

impl PolicyView {
    pub fn new(json: Value) -> PolicyView {
        PolicyView { json }
    }

    /// The configuration of a bucket id: `global`, `target:<key>`, `requester:<principal>` or
    /// `action:<name>` (POLICY.md section 9).
    pub fn bucket(&self, id: &str) -> Lookup<Config> {
        let budgets = self.json.get("budgets");
        if id == "global" {
            return lookup(budgets.and_then(|b| b.get("global")).and_then(config));
        }
        if id.starts_with("target:") {
            return lookup(budgets.and_then(|b| b.get("per_target")).and_then(config));
        }
        if let Some(principal) = id.strip_prefix("requester:") {
            let Some(requesters) = self.json.get("requesters").and_then(Value::as_array) else {
                return Lookup::Unreadable;
            };
            let own = requesters
                .iter()
                .find(|r| r.get("id").and_then(Value::as_str) == Some(principal))
                .and_then(|r| r.get("budget"))
                .filter(|b| !b.is_null());
            return match own {
                Some(b) => lookup(config(b)),
                None => lookup(
                    budgets
                        .and_then(|b| b.get("per_requester"))
                        .and_then(config),
                ),
            };
        }
        if let Some(action) = id.strip_prefix("action:") {
            let Some(actions) = self.json.get("actions").and_then(Value::as_object) else {
                return Lookup::Unreadable;
            };
            return match actions.get(action).and_then(|a| a.get("budget")) {
                Some(b) if !b.is_null() => lookup(config(b)),
                _ => Lookup::Absent,
            };
        }
        Lookup::Absent
    }

    /// `actions.<action>.cooldown`: the target cooldown a start of `action` begins.
    pub fn action_cooldown(&self, action: &str) -> Lookup<Dur> {
        let Some(actions) = self.json.get("actions").and_then(Value::as_object) else {
            return Lookup::Unreadable;
        };
        match actions.get(action) {
            None => Lookup::Absent,
            Some(a) => lookup(dur(a.get("cooldown"))),
        }
    }

    /// `cooldowns.namespace` or `cooldowns.global`.
    pub fn cooldown(&self, scope: &str) -> Lookup<Dur> {
        lookup(dur(self.json.get("cooldowns").and_then(|c| c.get(scope))))
    }

    /// The longest cooldown this policy can impose, `None` when one of them cannot be read.
    pub fn longest_cooldown(&self) -> Option<Dur> {
        let mut longest = Dur::ZERO;
        for scope in ["namespace", "global"] {
            match self.cooldown(scope) {
                Lookup::Known(d) => longest = longest.max(d),
                _ => return None,
            }
        }
        for (_, a) in self.json.get("actions")?.as_object()? {
            match a.get("cooldown") {
                Some(c) => longest = longest.max(dur(Some(c))?),
                // An action with a budget is one that starts: it has a cooldown, unread here.
                None if a.get("budget").is_some() => return None,
                // A read (`status`, `list_pending`) starts nothing.
                None => {}
            }
        }
        Some(longest)
    }

    /// Whether a policy freeze with `during: block` covers a start of `action` in `namespace` at
    /// `now` (POLICY.md section 12). Only absolute windows (`from`, `to`) are computed.
    pub fn freeze(&self, namespace: Option<&str>, action: &str, now: UnixMillis) -> FreezeSays {
        let Some(freezes) = self.json.get("freezes").and_then(Value::as_array) else {
            return FreezeSays::Unknown("the policy's freezes cannot be read".into());
        };
        let mut unknown = None;
        for f in freezes {
            let name = f.get("name").and_then(Value::as_str).unwrap_or("?");
            match freeze_covers(f, namespace, action, now) {
                Some(Cover::Yes) => return FreezeSays::Covers(name.to_string()),
                Some(Cover::No) => {}
                Some(Cover::Weekly) => {
                    unknown.get_or_insert(format!(
                        "policy freeze {name:?} has a weekly window, which is not computed"
                    ));
                }
                None => {
                    unknown.get_or_insert(format!("policy freeze {name:?} cannot be read"));
                }
            }
        }
        unknown.map_or(FreezeSays::Clear, FreezeSays::Unknown)
    }
}

enum Cover {
    Yes,
    No,
    /// Not covered by an absolute window; a weekly window is set.
    Weekly,
}

fn time(v: Option<&Value>) -> Option<Option<UnixMillis>> {
    match v {
        None | Some(Value::Null) => Some(None),
        Some(v) => Some(Some(UnixMillis::parse_rfc3339(v.as_str()?).ok()?)),
    }
}

/// `None` when the freeze cannot be read.
fn freeze_covers(
    f: &Value,
    namespace: Option<&str>,
    action: &str,
    now: UnixMillis,
) -> Option<Cover> {
    if f.get("during")?.as_str()? != "block" {
        return Some(Cover::No);
    }
    if !selector_matches(f.get("actions"), action)? {
        return Some(Cover::No);
    }
    // A Node action has no namespace: only a freeze over every namespace covers it.
    let ns_ok = match namespace {
        Some(ns) => selector_matches(f.get("namespaces"), ns)?,
        None => selector_is_all(f.get("namespaces"))?,
    };
    if !ns_ok {
        return Some(Cover::No);
    }
    let from = time(f.get("from"))?;
    let to = time(f.get("to"))?;
    let weekly = f.get("weekly").is_some_and(|w| !w.is_null());
    let absolute = from.is_some() || to.is_some();
    if !absolute && !weekly {
        // A freeze with no window at all is in force always.
        return Some(Cover::Yes);
    }
    if absolute && from.is_none_or(|t| now >= t) && to.is_none_or(|t| now < t) {
        return Some(Cover::Yes);
    }
    Some(if weekly { Cover::Weekly } else { Cover::No })
}

#[cfg(test)]
mod tests {
    #![allow(clippy::unwrap_used)]
    use super::*;
    use serde_json::json;

    fn view() -> PolicyView {
        PolicyView::new(json!({
            "budgets": {
                "global": {"capacity": 10, "refill_every": "6m"},
                "per_requester": {"capacity": 5, "refill_every": "12m"},
                "per_target": {"capacity": 2, "refill_every": "30m"}
            },
            "cooldowns": {"global": "0s", "namespace": "1m"},
            "requesters": [
                {"id": "agent:bot", "budget": null},
                {"id": "agent:big", "budget": {"capacity": 50, "refill_every": "1m"}}
            ],
            "actions": {
                "restart": {"cooldown": "5m", "budget": {"capacity": 6, "refill_every": "10m"}},
                "status": {"tier": "auto"}
            },
            "freezes": []
        }))
    }

    fn cfg(capacity: i64, refill: &str) -> Lookup<Config> {
        Lookup::Known(Config {
            capacity,
            refill_every: Dur::parse(refill).unwrap(),
        })
    }

    #[test]
    fn bucket_configurations_by_id() {
        let p = view();
        assert_eq!(p.bucket("global"), cfg(10, "6m"));
        assert_eq!(p.bucket("target:shop/Deployment/web"), cfg(2, "30m"));
        assert_eq!(p.bucket("requester:agent:bot"), cfg(5, "12m"));
        assert_eq!(p.bucket("requester:agent:unlisted"), cfg(5, "12m"));
        assert_eq!(p.bucket("requester:agent:big"), cfg(50, "1m"));
        assert_eq!(p.bucket("action:restart"), cfg(6, "10m"));
        assert_eq!(p.bucket("action:status"), Lookup::Absent);
        assert_eq!(p.bucket("action:unheard-of"), Lookup::Absent);
        assert_eq!(p.bucket("bogus"), Lookup::Absent);
        assert_eq!(
            PolicyView::new(json!({})).bucket("global"),
            Lookup::Unreadable
        );
    }

    #[test]
    fn cooldowns() {
        let p = view();
        assert_eq!(p.action_cooldown("restart"), Lookup::Known(Dur::mins(5)));
        assert_eq!(p.action_cooldown("status"), Lookup::Unreadable);
        assert_eq!(p.action_cooldown("unheard-of"), Lookup::Absent);
        assert_eq!(p.cooldown("namespace"), Lookup::Known(Dur::mins(1)));
        assert_eq!(p.longest_cooldown(), Some(Dur::mins(5)));
        assert_eq!(PolicyView::new(json!({})).longest_cooldown(), None);
    }

    #[test]
    fn a_freeze_without_any_window_always_covers() {
        let p = PolicyView::new(json!({"freezes": [
            {"name": "always", "namespaces": ["*"], "actions": ["*"], "during": "block"}
        ]}));
        assert_eq!(
            p.freeze(None, "cordon", UnixMillis(0)),
            FreezeSays::Covers("always".into())
        );
    }

    #[test]
    fn a_node_action_is_covered_only_by_a_freeze_over_every_namespace() {
        let p = PolicyView::new(json!({"freezes": [
            {"name": "shop", "namespaces": ["shop"], "actions": ["*"], "during": "block"}
        ]}));
        assert_eq!(p.freeze(None, "cordon", UnixMillis(0)), FreezeSays::Clear);
        assert_eq!(
            p.freeze(Some("shop"), "restart", UnixMillis(0)),
            FreezeSays::Covers("shop".into())
        );
    }
}
