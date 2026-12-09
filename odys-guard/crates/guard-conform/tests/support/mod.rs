//! Hand-built audit logs for the rule tests: records sealed with `guard-audit`, so every chain is
//! valid unless a test breaks it on purpose.
//!
//! The policy of these logs: every bucket refills once an hour (the logs span minutes, so levels only
//! fall unless a test says otherwise), `restart`, `scale` and `rollback` have a 5 minute target
//! cooldown, and there is no namespace or global cooldown.
#![allow(dead_code, clippy::unwrap_used, clippy::expect_used, clippy::panic)]

use guard_audit::chain::{record_hash, seal};
use guard_audit::{AnchorHead, Record, RecordBody, RecordType, UnixMillis};
use guard_conform::{Report, Rule, check_records};
use serde_json::{Value, json};
use std::collections::BTreeMap;

pub const BOT: &str = "agent:bot";
pub const ALICE: &str = "operator:alice";
pub const COMPENSATION: &str = "guard:compensation";

/// 2026-12-08T10:00:00Z.
pub fn t0() -> i64 {
    UnixMillis::parse_rfc3339("2026-12-08T10:00:00Z").unwrap().0
}

pub fn ts(secs: i64) -> String {
    UnixMillis(t0() + secs * 1000).to_rfc3339()
}

pub fn hash_of(id: &str) -> String {
    guard_audit::sha256_tagged(id.as_bytes())
}

pub fn policy() -> Value {
    let bucket = |capacity: i64| json!({"capacity": capacity, "refill_every": "1h"});
    let action = || json!({"tier": "auto", "cooldown": "5m", "budget": bucket(5)});
    json!({
        "mode": "enforce",
        "budgets": {"global": bucket(10), "per_requester": bucket(5), "per_target": bucket(2)},
        "cooldowns": {"global": "0s", "namespace": "0s"},
        "requesters": [{"id": BOT, "budget": null}],
        "freezes": [],
        "actions": {
            "restart": action(), "scale": action(), "rollback": action(),
            "status": {"tier": "auto"}
        }
    })
}

/// How one `execution_started` record is built. Levels left `None` are the builder's own count of
/// what earlier starts took (no refill).
#[derive(Clone, Debug)]
pub struct Start {
    pub action: String,
    pub name: String,
    pub principal: String,
    pub approval: Option<(u64, String)>,
    pub compensates: Option<String>,
    /// `level_before` of the action, target, requester and global debit.
    pub levels: [Option<i64>; 4],
    pub cooldown: String,
}

impl Start {
    pub fn of(action: &str, name: &str) -> Start {
        Start {
            action: action.into(),
            name: name.into(),
            principal: BOT.into(),
            approval: None,
            compensates: None,
            levels: [None; 4],
            cooldown: "5m".into(),
        }
    }
    pub fn restart(name: &str) -> Start {
        Start::of("restart", name)
    }
    pub fn approved(mut self, decided_seq: u64, by: &str) -> Start {
        self.approval = Some((decided_seq, by.into()));
        self
    }
    pub fn compensating(mut self, original: &str) -> Start {
        self.compensates = Some(original.into());
        self
    }
    pub fn level(mut self, scope: usize, level: i64) -> Start {
        self.levels[scope] = Some(level);
        self
    }
    pub fn key(&self) -> String {
        format!("shop/Deployment/{}", self.name)
    }
}

pub struct Log {
    pub records: Vec<Record>,
    now: i64,
    policy_sha: Option<String>,
    capacities: BTreeMap<&'static str, i64>,
    taken: BTreeMap<String, i64>,
}

impl Log {
    /// A log that holds nothing yet.
    pub fn empty() -> Log {
        Log {
            records: Vec::new(),
            now: t0(),
            policy_sha: None,
            capacities: BTreeMap::from([
                ("action", 5),
                ("target", 2),
                ("requester", 5),
                ("global", 10),
            ]),
            taken: BTreeMap::new(),
        }
    }

    /// `genesis`, `startup` and `policy_loaded` with [`policy`].
    pub fn new() -> Log {
        Log::with_policy(policy())
    }

    pub fn with_policy(policy: Value) -> Log {
        let mut log = Log::empty();
        log.push(
            RecordType::Genesis,
            None,
            json!({"chain_id": "chain-1", "cluster_uid": "uid-1", "guard_version": "0.1.0"}),
        );
        log.push(
            RecordType::Startup,
            None,
            json!({"guard_version": "0.1.0", "anchor": "configmap", "anchored_seq": 0}),
        );
        log.load_policy(policy);
        log
    }

    pub fn load_policy(&mut self, policy: Value) -> u64 {
        let sha = guard_audit::sha256_tagged(policy.to_string().as_bytes());
        self.policy_sha = Some(sha.clone());
        self.push(
            RecordType::PolicyLoaded,
            None,
            json!({"policy": policy, "sha256": sha, "source": "file:/etc/guard/policy.yaml",
                   "mode_floor": null}),
        )
    }

    /// Set the clock to `secs` after the start of the log.
    pub fn at(&mut self, secs: i64) -> &mut Log {
        self.now = t0() + secs * 1000;
        self
    }

    /// Seal one record after the last and return its sequence number.
    pub fn push(&mut self, ty: RecordType, id: Option<&str>, data: Value) -> u64 {
        let mut body = RecordBody::new(ty, UnixMillis(self.now), data);
        if let Some(id) = id {
            body = body.with_action(id);
        }
        if let Some(sha) = &self.policy_sha {
            body = body.with_policy(sha.clone());
        }
        let record = seal(body, self.records.last()).unwrap();
        let seq = record.seq;
        self.records.push(record);
        seq
    }

    pub fn head(&self, seq: u64) -> AnchorHead {
        self.records
            .iter()
            .find(|r| r.seq == seq)
            .map(Record::head)
            .unwrap()
    }

    /// Change a record after it was sealed and seal everything from it again, so the chain stays
    /// valid: for a log that is well formed and breaks a rule.
    pub fn rewrite(&mut self, seq: u64, f: impl FnOnce(&mut Record)) {
        let i = self.records.iter().position(|r| r.seq == seq).unwrap();
        f(&mut self.records[i]);
        for j in i..self.records.len() {
            if j > 0 {
                self.records[j].prev = self.records[j - 1].hash.clone();
            }
            self.records[j].hash = record_hash(&self.records[j]).unwrap();
        }
    }

    pub fn check(&self) -> Report {
        check_records(&self.records, None)
    }

    pub fn check_anchored(&self, seq: u64) -> Report {
        check_records(&self.records, Some(&self.head(seq)))
    }

    // ---- records about one action ----

    pub fn received_data(id: &str, action: &str, name: &str, principal: &str) -> Value {
        json!({
            "principal": principal, "action": action,
            "target": {"namespace": "shop", "kind": "Deployment", "name": name},
            "params": {}, "requester_labels": {}, "reason": "test", "evidence": null,
            "decision_ref": null, "dry_run": false, "action_hash": hash_of(id),
            "idem_digest": null, "mode": "enforce"
        })
    }

    pub fn received(&mut self, id: &str, action: &str, name: &str) -> u64 {
        let data = Log::received_data(id, action, name, BOT);
        self.push(RecordType::RequestReceived, Some(id), data)
    }

    pub fn decision_data(stage: &str, decision: &str, closes_as: Option<&str>) -> Value {
        json!({
            "stage": stage, "decision": decision, "closes_as": closes_as, "mode": "enforce",
            "reasons": [], "target_key": null, "snapshot_sha256": null,
            "retry_after_seconds": null, "dry_run_detail": null
        })
    }

    /// The submit decision that lets the action continue: `allow` or `require_approval`.
    pub fn submit(&mut self, id: &str, decision: &str) -> u64 {
        let data = Log::decision_data("submit", decision, None);
        self.push(RecordType::Decision, Some(id), data)
    }

    /// A decision that closes the action as `denied` or `blocked`.
    pub fn close(&mut self, id: &str, stage: &str, decision: &str, closes_as: &str) -> u64 {
        let data = Log::decision_data(stage, decision, Some(closes_as));
        self.push(RecordType::Decision, Some(id), data)
    }

    /// `approval_requested`, expiring `ttl_secs` after now.
    pub fn approval_requested(&mut self, id: &str, name: &str, ttl_secs: i64) -> u64 {
        let now = UnixMillis(self.now);
        let data = json!({
            "action_hash": hash_of(id), "requester": BOT,
            "target_key": format!("shop/Deployment/{name}"), "pins": {},
            "requested_at": now.to_rfc3339(),
            "expires_at": UnixMillis(self.now + ttl_secs * 1000).to_rfc3339(),
            "why": ["tier"]
        });
        self.push(RecordType::ApprovalRequested, Some(id), data)
    }

    pub fn decided(&mut self, id: &str, by: &str, approved: bool) -> u64 {
        let data = json!({
            "approved": approved, "by": by,
            "shown_hash": if approved { hash_of(id) } else { String::new() },
            "message": null
        });
        self.push(RecordType::ApprovalDecided, Some(id), data)
    }

    fn level_before(&mut self, scope: &'static str, bucket: &str, given: Option<i64>) -> i64 {
        let taken = self.taken.entry(bucket.to_string()).or_default();
        let level = given.unwrap_or(self.capacities[scope] - *taken);
        *taken += 1;
        level
    }

    /// The data of an `execution_started` record for `id`, with the debits a start takes.
    pub fn start_data(&mut self, id: &str, s: &Start) -> Value {
        let key = s.key();
        let compensation = s.compensates.is_some();
        let debits: Vec<Value> = if compensation {
            Vec::new()
        } else {
            let buckets = [
                ("action", format!("action:{}", s.action), 5),
                ("target", format!("target:{key}"), 2),
                ("requester", format!("requester:{}", s.principal), 5),
                ("global", "global".to_string(), 10),
            ];
            buckets
                .into_iter()
                .enumerate()
                .map(|(i, (scope, bucket, capacity))| {
                    let level = self.level_before(scope, &bucket, s.levels[i]);
                    json!({"bucket": bucket, "capacity": capacity, "refill_every": "1h",
                           "level_before": level})
                })
                .collect()
        };
        json!({
            "action": s.action, "action_hash": hash_of(id), "target_key": key,
            "namespace": "shop", "mutation": {}, "pins": {},
            "debits": debits,
            "cooldown": if compensation { Value::Null } else {
                json!({"target_key": key, "namespace": "shop", "target_cooldown": s.cooldown})
            },
            "approval": s.approval.as_ref().map(|(seq, by)| json!({"decided_seq": seq, "by": by})),
            "compensates": s.compensates,
            "pods_affected": if compensation { 0 } else { 2 },
            "before": {}, "outcome_window": "30s", "compensate": !compensation
        })
    }

    pub fn start(&mut self, id: &str, s: Start) -> u64 {
        let data = self.start_data(id, &s);
        self.push(RecordType::ExecutionStarted, Some(id), data)
    }

    pub fn result(&mut self, id: &str, status: &str, code: Option<&str>) -> u64 {
        let data = json!({"status": status, "code": code, "detail": null, "observed": null,
                          "attempts": 1});
        self.push(RecordType::ExecutionResult, Some(id), data)
    }

    pub fn executed(&mut self, id: &str) -> u64 {
        self.result(id, "executed", None)
    }

    pub fn outcome(&mut self, id: &str, verdict: &str) -> u64 {
        let now = UnixMillis(self.now).to_rfc3339();
        let data = json!({"verdict": verdict, "before": {}, "after": {},
                          "window_ends_at": now, "samples": 3, "why": null});
        self.push(RecordType::Outcome, Some(id), data)
    }

    /// `request_received` of the compensation `id` of `original`.
    pub fn compensation_received(&mut self, id: &str, original: &str, name: &str) -> u64 {
        let mut data = Log::received_data(id, "scale", name, COMPENSATION);
        data["compensates"] = json!(original);
        self.push(RecordType::RequestReceived, Some(id), data)
    }

    // ---- whole flows ----

    /// `request_received`, `decision: allow`, `execution_started`; returns the start's seq.
    pub fn auto_start(&mut self, id: &str, name: &str) -> u64 {
        self.received(id, "restart", name);
        self.submit(id, "allow");
        self.start(id, Start::restart(name))
    }

    /// An automatic restart that executed.
    pub fn auto_executed(&mut self, id: &str, name: &str) -> u64 {
        let seq = self.auto_start(id, name);
        self.executed(id);
        seq
    }

    /// `request_received`, `decision: require_approval`, `approval_requested` (one minute);
    /// the request is for a `rollback`.
    pub fn pending(&mut self, id: &str, name: &str) {
        self.received(id, "rollback", name);
        self.submit(id, "require_approval");
        self.approval_requested(id, name, 60);
    }

    // ---- records about Guard ----

    pub fn stop_set(&mut self) -> u64 {
        self.push(
            RecordType::StopSet,
            None,
            json!({"by": ALICE, "message": null}),
        )
    }
    pub fn stop_cleared(&mut self) -> u64 {
        self.push(RecordType::StopCleared, None, json!({"by": ALICE}))
    }
    pub fn freeze_set(&mut self, until_secs: i64) -> u64 {
        self.push(
            RecordType::FreezeSet,
            None,
            json!({"by": ALICE, "until": ts(until_secs), "message": null}),
        )
    }
    pub fn freeze_cleared(&mut self) -> u64 {
        self.push(RecordType::FreezeCleared, None, json!({"by": ALICE}))
    }
    pub fn unconfirmed(&mut self, seq: u64, record_type: &str, why: &str) -> u64 {
        self.push(
            RecordType::Unconfirmed,
            None,
            json!({"seq": seq, "record_type": record_type, "why": why}),
        )
    }
    pub fn state_reset(&mut self) -> u64 {
        self.push(
            RecordType::StateReset,
            None,
            json!({"by": ALICE, "finding": "anchor_missing", "missing_anchor": null,
                   "first_bad_seq": null, "anchor_at_recovery": null, "moved_aside": []}),
        )
    }
}

/// The report must hold violations of exactly these rules (each at least once) and no others.
#[track_caller]
pub fn assert_breaks(report: &Report, rules: &[Rule]) {
    let mut got = report.rules_broken();
    got.sort();
    let mut want = rules.to_vec();
    want.sort();
    assert_eq!(got, want, "\n{report}");
}

#[track_caller]
pub fn assert_conforms(report: &Report) {
    assert!(report.conforms(), "\n{report}");
}

/// The single violation of `rule`, which must be the only violation in the report.
#[track_caller]
pub fn only(report: &Report, rule: Rule) -> guard_conform::Violation {
    assert_breaks(report, &[rule]);
    assert_eq!(report.violations.len(), 1, "\n{report}");
    report.violations[0].clone()
}
