//! The kernel's invariants (DESIGN.md section 4.1) under random sequences of requests, decisions,
//! forged decisions, failed anchor writes, STOP, freezes, policy reloads, outcomes, compensations and
//! the passage of time, all through the in-test shell:
//!
//! 1. replay of the log reproduces the live state;
//! 2. no approval is used twice (and no action starts twice);
//! 3. the requester never approves its own action;
//! 4. nothing executes while STOP is set (latch or ConfigMap) or inside a freeze;
//! 5. no budget is ever below zero or above its capacity;
//! 6. an action that required approval never starts without a matching, confirmed approval;
//! 7. every gate that fails at commit refuses, even when the same request passed at submit.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::payload as p;
use guard_audit::{Dur, Record, RecordType, UnixMillis};
use guard_core::kernel::{Committed, Evaluated, Received, Step};
use guard_core::mutation::{ExecResult, Mutation};
use guard_core::policy::{BlockOrApproval, Bucket, Freeze, Policy, Requester, Selector, Tier};
use guard_core::principal::Principal;
use guard_core::request::ValidatedRequest;
use guard_core::snapshot::{SnapshotResult, StopRead};
use guard_core::verdict::Verdict;
use proptest::prelude::*;
use std::collections::{BTreeMap, BTreeSet};

const FREEZE_FROM: i64 = T0 + 2 * 3_600_000;
const FREEZE_TO: i64 = T0 + 3 * 3_600_000;

fn bucket(capacity: i64, mins: i64) -> Bucket {
    Bucket {
        capacity,
        refill_every: Dur::mins(mins),
    }
}

/// Small budgets and short cooldowns, so that every gate is reached; one policy freeze window.
fn prop_policy(restart_tier: Tier) -> Policy {
    let mut p = policy();
    p.requesters.push(Requester {
        id: "agent:careful".into(),
        actions: Selector::all(),
        namespaces: Selector::all(),
        always_require_approval: true,
        budget: Some(bucket(2, 20)),
    });
    p.budgets.global = bucket(4, 15);
    p.budgets.per_requester = bucket(3, 20);
    p.budgets.per_target = bucket(2, 30);
    p.cooldowns.namespace = Dur::ZERO;
    p.actions.restart.cooldown = Dur::mins(5);
    p.actions.restart.tier = restart_tier;
    p.actions.scale.cooldown = Dur::mins(5);
    p.actions.rollback.cooldown = Dur::mins(5);
    p.approvals.ttl = Dur::mins(10);
    p.freezes = vec![Freeze {
        name: "window".into(),
        weekly: None,
        from: Some(UnixMillis(FREEZE_FROM)),
        to: Some(UnixMillis(FREEZE_TO)),
        namespaces: Selector::all(),
        actions: Selector::all(),
        during: BlockOrApproval::Block,
    }];
    p
}

/// The capacity of a bucket under any of the policies used here.
fn capacity(id: &str) -> i64 {
    let pol = prop_policy(Tier::Auto);
    if id == "global" {
        return pol.budgets.global.capacity;
    }
    if id == "requester:agent:careful" {
        return 2;
    }
    if id.starts_with("requester:") {
        return pol.budgets.per_requester.capacity;
    }
    if id.starts_with("target:") {
        return pol.budgets.per_target.capacity;
    }
    match id {
        "action:restart" => pol.actions.restart.budget.capacity,
        "action:scale" => pol.actions.scale.budget.capacity,
        "action:rollback" => pol.actions.rollback.budget.capacity,
        _ => panic!("unexpected bucket {id}"),
    }
}

const NAMES: [&str; 3] = ["a", "b", "c"];

#[derive(Clone, Debug)]
enum Op {
    Submit {
        kind: u8,
        target: usize,
        requester: u8,
    },
    Decide {
        pick: usize,
        approver: u8,
        approve: bool,
        right_hash: bool,
    },
    /// A decision record written past `decide` (forged or replayed).
    Forge {
        pick: usize,
        by_requester: bool,
    },
    FailNextAnchor,
    Advance(i64),
    Tick,
    Observe {
        pick: usize,
        verdict: u8,
        changed: bool,
    },
    StopSet,
    StopClear,
    ConfigMap(u8),
    FreezeSet(i64),
    FreezeClear,
    Reload(bool),
}

fn op() -> impl Strategy<Value = Op> {
    prop_oneof![
        5 => (0u8..4, 0usize..3, 0u8..3).prop_map(|(kind, target, requester)| Op::Submit {
            kind,
            target,
            requester
        }),
        4 => (0usize..8, 0u8..4, any::<bool>(), prop::bool::weighted(0.85)).prop_map(
            |(pick, approver, approve, right_hash)| Op::Decide {
                pick,
                approver,
                approve,
                right_hash
            }
        ),
        1 => (0usize..8, any::<bool>()).prop_map(|(pick, by_requester)| Op::Forge {
            pick,
            by_requester
        }),
        1 => Just(Op::FailNextAnchor),
        4 => (0i64..(20 * 60_000)).prop_map(Op::Advance),
        2 => Just(Op::Tick),
        3 => (0usize..8, 0u8..3, prop::bool::weighted(0.2)).prop_map(|(pick, verdict, changed)| {
            Op::Observe {
                pick,
                verdict,
                changed,
            }
        }),
        1 => Just(Op::StopSet),
        1 => Just(Op::StopClear),
        1 => (0u8..6).prop_map(Op::ConfigMap),
        1 => (1i64..30).prop_map(Op::FreezeSet),
        1 => Just(Op::FreezeClear),
        1 => any::<bool>().prop_map(Op::Reload),
    ]
}

struct World {
    s: Shell,
    /// What the STOP ConfigMap read returns now.
    cm: StopRead,
}

impl World {
    fn snap(&self, name: &str) -> SnapshotResult {
        sick(name, self.s.now.0)
    }

    fn request(&self, kind: u8, name: &str, requester: u8) -> ValidatedRequest {
        let now = self.s.now.0;
        let mut r = match kind {
            0 => restart(name, now),
            1 => scale(name, 5, now),
            2 => scale(name, 2, now),
            _ => rollback(name, now),
        };
        r.principal = match requester {
            0 => agent(),
            1 => Principal::Agent("careful".into()),
            _ => operator(),
        };
        r
    }

    /// Actions in `step`, in id order.
    fn in_step(&self, step: Step) -> Vec<String> {
        self.s
            .k
            .state()
            .actions
            .values()
            .filter(|e| e.step == step)
            .map(|e| e.id.clone())
            .collect()
    }

    fn run(&mut self, op: &Op) {
        let cm = self.cm;
        match *op {
            Op::Submit {
                kind,
                target,
                requester,
            } => {
                let name = NAMES[target];
                let req = self.request(kind, name, requester);
                let snap = self.snap(name);
                self.s
                    .submit_with(&req, None, &snap, cm, ExecResult::Ok { attempts: 1 });
            }
            Op::Decide {
                pick,
                approver,
                approve,
                right_hash,
            } => {
                let pending = self.in_step(Step::AwaitingApproval);
                let Some(id) = pending.get(pick % pending.len().max(1)).cloned() else {
                    return;
                };
                let who = match approver {
                    0 => operator(),
                    1 => Principal::Operator("bob".into()),
                    2 => agent(),
                    _ => Principal::Agent("careful".into()),
                };
                let e = &self.s.k.state().actions[&id];
                let hash = if right_hash {
                    e.action_hash.clone()
                } else {
                    "sha256:bad".into()
                };
                let name = e.target.as_ref().unwrap()["name"]
                    .as_str()
                    .unwrap()
                    .to_string();
                match self.s.k.decide(&id, &who, approve, &hash, None, self.s.now) {
                    Ok(b) => {
                        let failed = self.s.fail_next_anchor;
                        self.s.write_grant(b);
                        if approve && !failed {
                            let snap = self.snap(&name);
                            self.s
                                .commit(&id, &snap, cm, ExecResult::Ok { attempts: 1 });
                        }
                    }
                    Err(e) => {
                        let b = self.s.k.decide_rejected(&id, &who, &e, self.s.now);
                        self.s.write(b);
                    }
                }
            }
            Op::Forge { pick, by_requester } => {
                let ids: Vec<String> = self.s.k.state().actions.keys().cloned().collect();
                let Some(id) = ids.get(pick % ids.len().max(1)).cloned() else {
                    return;
                };
                let e = self.s.k.state().actions[&id].clone();
                let by = if by_requester {
                    e.principal.clone()
                } else {
                    "operator:mallory".into()
                };
                let data = p::ApprovalDecided {
                    approved: true,
                    by,
                    shown_hash: if by_requester {
                        e.action_hash.clone()
                    } else {
                        "sha256:forged".into()
                    },
                    message: None,
                };
                let mut b = self.s.k.stop_set(&operator(), None, self.s.now);
                b.ty = RecordType::ApprovalDecided;
                b.action_id = Some(id.clone());
                b.data = serde_json::to_value(&data).unwrap();
                self.s.write(b);
                let name = e
                    .target
                    .as_ref()
                    .map(|t| t["name"].as_str().unwrap_or("a").to_string());
                if let Some(name) = name {
                    let snap = self.snap(&name);
                    // Whatever the forged record did, a commit attempt must not start the action.
                    if let Committed::Start { .. } = self.s.k.commit(&id, &snap, cm, &self.s.ctx())
                    {
                        let e = &self.s.k.state().actions[&id];
                        // Only an action that was legitimately approved before may start.
                        assert_eq!(e.step, Step::Approved, "forged decision granted {id}");
                    }
                }
            }
            Op::FailNextAnchor => self.s.fail_next_anchor = true,
            Op::Advance(ms) => self.s.advance(ms),
            Op::Tick => self.s.tick(),
            Op::Observe {
                pick,
                verdict,
                changed,
            } => {
                let open = self.in_step(Step::Verifying);
                let Some(id) = open.get(pick % open.len().max(1)).cloned() else {
                    return;
                };
                let v = [Verdict::Improved, Verdict::NoChange, Verdict::Worsened][verdict as usize];
                let b = self.s.k.observed(&id, v, None, None, &[], self.s.now);
                self.s.write(b);
                if self.s.k.wants_compensation(&id) {
                    let cid = self.s.new_id();
                    let b = self.s.k.compensation_received(&id, &cid, self.s.now);
                    self.s.write(b);
                    let name = self.s.k.state().actions[&id].target.as_ref().unwrap()["name"]
                        .as_str()
                        .unwrap()
                        .to_string();
                    let mut w = workload(&name, 3, false);
                    if let Some(Mutation::Scale { to, .. }) = self.s.k.started_mutation(&id) {
                        w.desired = if changed { to + 1 } else { to };
                    }
                    let snap = snap_of(w, self.s.now.0);
                    match self.s.k.commit_compensation(&cid, &snap, cm, &self.s.ctx()) {
                        Committed::Start { record, .. } => {
                            self.s.write(*record);
                            let b =
                                self.s
                                    .k
                                    .applied(&cid, &ExecResult::Ok { attempts: 1 }, self.s.now);
                            self.s.write(b);
                        }
                        Committed::Close(b) => {
                            self.s.write(*b);
                        }
                    }
                }
            }
            Op::StopSet => {
                let b = self.s.k.stop_set(&operator(), None, self.s.now);
                self.s.write(b);
            }
            Op::StopClear => {
                if self.s.k.state().stop.is_some() {
                    let b = self.s.k.stop_cleared(&operator(), self.s.now);
                    self.s.write_grant(b);
                }
            }
            Op::ConfigMap(n) => {
                self.cm = match n {
                    0 => StopRead::Present,
                    1 => StopRead::Unreadable,
                    _ => StopRead::Absent,
                }
            }
            Op::FreezeSet(mins) => {
                let until = UnixMillis(self.s.now.0 + mins * 60_000);
                let b = self.s.k.freeze_set(&operator(), until, None, self.s.now);
                self.s.write(b);
            }
            Op::FreezeClear => {
                if self.s.k.state().runtime_freeze.is_some() {
                    let b = self.s.k.freeze_cleared(&operator(), self.s.now);
                    self.s.write_grant(b);
                }
            }
            Op::Reload(approval) => {
                let tier = if approval { Tier::Approval } else { Tier::Auto };
                self.s.load(&prop_policy(tier));
            }
        }
    }
}

fn starts(log: &[Record]) -> usize {
    log.iter()
        .filter(|r| r.ty == RecordType::ExecutionStarted)
        .count()
}

/// Properties 2, 3, 4 and 6, judged from the log alone.
fn check_log(log: &[Record]) {
    let void: BTreeSet<u64> = log
        .iter()
        .filter(|r| r.ty == RecordType::Unconfirmed)
        .map(|r| {
            serde_json::from_value::<p::Unconfirmed>(r.data.clone())
                .unwrap()
                .seq
        })
        .collect();
    let by_seq: BTreeMap<u64, &Record> = log.iter().map(|r| (r.seq, r)).collect();
    let mut received: BTreeMap<String, p::RequestReceived> = BTreeMap::new();
    let mut asked: BTreeMap<String, p::ApprovalRequested> = BTreeMap::new();
    let mut needs_approval: BTreeSet<String> = BTreeSet::new();
    let mut started: BTreeSet<String> = BTreeSet::new();
    let mut used: BTreeSet<u64> = BTreeSet::new();
    let mut stop = false;
    let mut freeze_until: Option<i64> = None;
    for r in log {
        let id = r.action_id.clone().unwrap_or_default();
        let ts = r.ts.0;
        match r.ty {
            RecordType::RequestReceived => {
                received.insert(id, serde_json::from_value(r.data.clone()).unwrap());
            }
            RecordType::ApprovalRequested => {
                asked.insert(id, serde_json::from_value(r.data.clone()).unwrap());
            }
            RecordType::Decision => {
                let d: p::Decision = serde_json::from_value(r.data.clone()).unwrap();
                if d.stage == "submit" && d.decision == "require_approval" {
                    needs_approval.insert(id);
                }
            }
            RecordType::StopSet | RecordType::StateReset => stop = true,
            RecordType::StopCleared if !void.contains(&r.seq) => stop = false,
            RecordType::FreezeSet => {
                let f: p::FreezeSet = serde_json::from_value(r.data.clone()).unwrap();
                let until = f.until.0;
                freeze_until = Some(freeze_until.map_or(until, |u| u.max(until)));
            }
            RecordType::FreezeCleared if !void.contains(&r.seq) => freeze_until = None,
            RecordType::ExecutionStarted => {
                let x: p::ExecutionStarted = serde_json::from_value(r.data.clone()).unwrap();
                // 2: one start per action, one use per approval.
                assert!(started.insert(id.clone()), "{id} started twice");
                // 4: never under STOP; never in a freeze (a compensation is not frozen).
                assert!(!stop, "{id} started while STOP was set");
                if x.compensates.is_none() {
                    assert!(
                        freeze_until.is_none_or(|u| ts >= u),
                        "{id} started in a runtime freeze"
                    );
                    assert!(
                        !(FREEZE_FROM..FREEZE_TO).contains(&ts),
                        "{id} started in the policy freeze"
                    );
                }
                if let Some(a) = &x.approval {
                    assert!(
                        used.insert(a.decided_seq),
                        "approval {} used twice",
                        a.decided_seq
                    );
                }
                // 6 and 3: an approval-tier action has a matching, confirmed approval by an operator
                // who is not the requester.
                if needs_approval.contains(&id) {
                    let a = x.approval.as_ref().expect("started without an approval");
                    let rec = by_seq[&a.decided_seq];
                    assert_eq!(rec.ty, RecordType::ApprovalDecided);
                    assert_eq!(rec.action_id.as_deref(), Some(id.as_str()));
                    assert!(!void.contains(&rec.seq), "{id} started on a void approval");
                    let d: p::ApprovalDecided = serde_json::from_value(rec.data.clone()).unwrap();
                    let rr = &received[&id];
                    assert!(d.approved);
                    assert!(d.by.starts_with("operator:"), "approved by {}", d.by);
                    assert_ne!(d.by, rr.principal, "the requester approved {id}");
                    assert_eq!(d.shown_hash, rr.action_hash);
                    assert!(rec.ts.0 < asked[&id].expires_at.0);
                    assert_eq!(x.action_hash, rr.action_hash);
                } else {
                    assert!(x.approval.is_none());
                }
            }
            _ => {}
        }
    }
}

proptest! {
    #![proptest_config(ProptestConfig { cases: 128, ..ProptestConfig::default() })]

    /// Properties 1 to 6 over random sequences.
    #[test]
    fn invariants_hold_under_random_sequences(ops in prop::collection::vec(op(), 1..40)) {
        let mut w = World { s: Shell::new(prop_policy(Tier::Auto)), cm: StopRead::Absent };
        for op in &ops {
            let before = starts(&w.s.log);
            let cm = w.cm;
            w.run(op);
            // 4: nothing starts while the STOP ConfigMap is present or unreadable.
            if cm != StopRead::Absent {
                prop_assert_eq!(starts(&w.s.log), before, "started under the STOP ConfigMap");
            }
            // 5: budgets within [0, capacity].
            for (id, b) in &w.s.k.state().buckets {
                prop_assert!(b.level >= 0 && b.level <= capacity(id), "{} at {}", id, b.level);
            }
        }
        // 1.
        w.s.assert_replay_matches();
        // 2, 3, 4, 6.
        check_log(&w.s.log);
    }
}

#[derive(Clone, Copy, Debug)]
enum Gate {
    StopLatch,
    StopConfigMap,
    StopUnreadable,
    RuntimeFreeze,
    TierDeny,
    TierApproval,
    NamespaceRemoved,
    RequesterRemoved,
    BudgetSpent,
    TargetBusy,
    Cooldown,
    SnapshotIncomplete,
    SnapshotOfAnother,
    TargetMissing,
    TargetNowHealthy,
}

fn gate() -> impl Strategy<Value = Gate> {
    use Gate::*;
    prop::sample::select(vec![
        StopLatch,
        StopConfigMap,
        StopUnreadable,
        RuntimeFreeze,
        TierDeny,
        TierApproval,
        NamespaceRemoved,
        RequesterRemoved,
        BudgetSpent,
        TargetBusy,
        Cooldown,
        SnapshotIncomplete,
        SnapshotOfAnother,
        TargetMissing,
        TargetNowHealthy,
    ])
}

proptest! {
    #![proptest_config(ProptestConfig { cases: 128, ..ProptestConfig::default() })]

    /// Property 7: a request that passed every gate at submit is refused at commit when any one gate
    /// fails in between, and nothing is debited for it.
    #[test]
    fn every_gate_failure_at_commit_refuses(
        g in gate(),
        is_scale in any::<bool>(),
        wait in 0i64..60_000,
    ) {
        let mut pol = prop_policy(Tier::Auto);
        pol.freezes.clear();
        pol.budgets.global = bucket(1, 60);
        pol.actions.restart.cooldown = Dur::mins(5);
        pol.actions.scale.cooldown = Dur::mins(5);
        let mut s = Shell::new(pol.clone());
        let id = s.new_id();
        let req = if is_scale { scale("a", 5, T0) } else { restart("a", T0) };
        let Received::Record(b) = s.k.receive(&id, &req, None, s.now) else {
            panic!("receive")
        };
        s.write(*b);
        let snap = sick("a", T0);
        let Evaluated::Commit(b) = s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx()) else {
            panic!("passed at submit")
        };
        s.write(*b);
        s.advance(wait);
        let mut cm = StopRead::Absent;
        let mut at_commit = sick("a", s.now.0);
        match g {
            Gate::StopLatch => {
                let b = s.k.stop_set(&operator(), None, s.now);
                s.write(b);
            }
            Gate::StopConfigMap => cm = StopRead::Present,
            Gate::StopUnreadable => cm = StopRead::Unreadable,
            Gate::RuntimeFreeze => {
                let b = s.k.freeze_set(&operator(), UnixMillis(s.now.0 + 600_000), None, s.now);
                s.write(b);
            }
            Gate::TierDeny | Gate::TierApproval => {
                let tier = if matches!(g, Gate::TierDeny) { Tier::Deny } else { Tier::Approval };
                let mut p2 = pol.clone();
                p2.actions.restart.tier = tier;
                p2.actions.scale.tier = tier;
                s.load(&p2);
            }
            Gate::NamespaceRemoved => {
                let mut p2 = pol.clone();
                p2.namespaces.allow.clear();
                s.load(&p2);
            }
            Gate::RequesterRemoved => {
                let mut p2 = pol.clone();
                p2.requesters.retain(|r| r.id != "agent:bot");
                s.load(&p2);
            }
            Gate::BudgetSpent => {
                let other = s.submit(&restart("b", s.now.0), &sick("b", s.now.0));
                prop_assert_eq!(s.k.state().actions[&other].step, Step::Verifying);
            }
            Gate::TargetBusy | Gate::Cooldown => {
                let mut p2 = pol.clone();
                p2.budgets.global = bucket(5, 60);
                s.load(&p2);
                let other = s.submit(&restart("a", s.now.0), &sick("a", s.now.0));
                prop_assert_eq!(s.k.state().actions[&other].step, Step::Verifying);
                if matches!(g, Gate::Cooldown) {
                    let b = s.k.observed(&other, Verdict::Improved, None, None, &[], s.now);
                    s.write(b);
                }
            }
            Gate::SnapshotIncomplete => {
                at_commit = SnapshotResult::Incomplete { what: "pods".into() };
            }
            Gate::SnapshotOfAnother => at_commit = sick("z", s.now.0),
            Gate::TargetMissing => {
                at_commit = SnapshotResult::Complete {
                    snapshot: guard_core::snapshot::Snapshot {
                        read_at: s.now,
                        namespace: Some(guard_core::snapshot::NamespaceState::Active),
                        target: guard_core::snapshot::TargetState::Missing,
                    },
                };
            }
            Gate::TargetNowHealthy => {
                if is_scale {
                    // A scale to what is already there.
                    at_commit = snap_of(workload("a", 5, false), s.now.0);
                } else {
                    at_commit = well("a", 3, s.now.0);
                }
            }
        }
        let levels_before = s.k.state().buckets.clone();
        let n = starts(&s.log);
        let started = s.commit(&id, &at_commit, cm, ExecResult::Ok { attempts: 1 });
        prop_assert!(!started, "{:?}: started", g);
        prop_assert_eq!(starts(&s.log), n);
        prop_assert_eq!(&s.k.state().buckets, &levels_before);
        prop_assert_eq!(s.k.state().actions[&id].step, Step::Closed);
        s.assert_replay_matches();
    }
}
