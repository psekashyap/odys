//! One test per gate of POLICY.md section 20 and per reason code the kernel itself produces: each is
//! judged at submit and again at commit, under the lock.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::{Dur, RecordType, UnixMillis};
use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::kernel::{Committed, Evaluated, Received};
use guard_core::mutation::ExecResult;
use guard_core::policy::{BlockOrApproval, Bucket, Freeze, Requester, Selector, Tier};
use guard_core::principal::Principal;
use guard_core::reason::{ReasonCode as C, Status};
use guard_core::request::{ActionSel, Params, TargetSel};
use guard_core::snapshot::StopRead;
use guard_core::verdict::Verdict;

/// The defaults of [`policy`] without cooldowns, so that budgets and windows can be reached.
fn no_cooldowns() -> guard_core::policy::Policy {
    let mut p = policy();
    p.cooldowns.namespace = Dur::ZERO;
    p.actions.restart.cooldown = Dur::ZERO;
    p.actions.scale.cooldown = Dur::ZERO;
    p
}

/// Close the outcome of `id` as `improved`, so that its target is free again.
fn improve(s: &mut Shell, id: &str) {
    let b = s.k.observed(id, Verdict::Improved, None, None, &[], s.now);
    s.write(b);
}

fn restart_ok(s: &mut Shell, name: &str) -> String {
    let now = s.now.0;
    let id = s.submit(&restart(name, now), &sick(name, now));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    improve(s, &id);
    id
}

// ---- STOP ----

#[test]
fn stop_latch_blocks_until_cleared() {
    let mut s = Shell::new(policy());
    let b = s.k.stop_set(&operator(), Some("incident"), s.now);
    s.write(b);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::StopEngaged]);
    let b = s.k.stop_cleared(&operator(), s.now);
    s.write(b);
    restart_ok(&mut s, "checkout");
    s.assert_replay_matches();
}

#[test]
fn stop_configmap_present_or_unreadable_blocks() {
    for stop in [StopRead::Present, StopRead::Unreadable] {
        let mut s = Shell::new(policy());
        let id = s.submit_with(
            &restart("checkout", T0),
            None,
            &sick("checkout", T0),
            stop,
            ExecResult::Ok { attempts: 1 },
        );
        assert_eq!(s.status(&id), Some(Status::Blocked));
        assert_eq!(s.codes(&id), vec![C::StopEngaged]);
        assert!(s.k.state().buckets.is_empty(), "nothing debited");
    }
    let s = Shell::new(policy());
    assert_eq!(s.k.stop_configmap(), Some("guard-stop"));
}

#[test]
fn stop_set_between_submit_and_commit_refuses_at_commit() {
    let mut s = Shell::new(policy());
    let id = s.new_id();
    let req = restart("checkout", T0);
    let Received::Record(b) = s.k.receive(&id, &req, None, s.now) else {
        panic!("receive")
    };
    s.write(*b);
    let snap = sick("checkout", T0);
    let Evaluated::Commit(b) = s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx()) else {
        panic!("auto tier")
    };
    s.write(*b);
    let b = s.k.stop_set(&operator(), None, s.now);
    s.write(b);
    assert!(!s.commit(&id, &snap, StopRead::Absent, ExecResult::Ok { attempts: 1 }));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::StopEngaged]);
    assert!(s.k.state().buckets.is_empty());
    s.assert_replay_matches();
}

// ---- freezes ----

fn freeze(during: BlockOrApproval) -> Freeze {
    Freeze {
        name: "release".into(),
        weekly: None,
        from: Some(UnixMillis(T0 - 3_600_000)),
        to: Some(UnixMillis(T0 + 3_600_000)),
        namespaces: Selector::all(),
        actions: Selector::all(),
        during,
    }
}

#[test]
fn policy_freeze_blocks_with_retry_after() {
    let mut p = policy();
    p.freezes = vec![freeze(BlockOrApproval::Block)];
    let mut s = Shell::new(p);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Blocked);
    assert_eq!(s.codes(&id), vec![C::ChangeFreeze]);
    assert_eq!(r.retry_after_seconds, Some(3600));
    s.advance(3_600_000);
    restart_ok(&mut s, "checkout");
}

#[test]
fn policy_freeze_can_require_approval_instead() {
    let mut p = policy();
    p.freezes = vec![freeze(BlockOrApproval::RequireApproval)];
    let mut s = Shell::new(p);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    assert!(s.codes(&id).contains(&C::ApprovalRequired));
    s.assert_replay_matches();
}

#[test]
fn runtime_freeze_blocks_until_it_ends_or_is_cleared() {
    let mut s = Shell::new(policy());
    let b =
        s.k.freeze_set(&operator(), UnixMillis(T0 + 600_000), Some("deploy"), s.now);
    s.write(b);
    assert!(s.k.guard_view(&deploy_target("x").key(), s.now).freeze);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.codes(&id), vec![C::ChangeFreeze]);
    let b = s.k.freeze_cleared(&operator(), s.now);
    s.write(b);
    restart_ok(&mut s, "checkout");
    s.assert_replay_matches();
}

// ---- budgets, cooldowns, busy, blast radius ----

#[test]
fn per_target_budget_runs_out() {
    let mut s = Shell::new(no_cooldowns());
    restart_ok(&mut s, "checkout");
    restart_ok(&mut s, "checkout");
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    let r = s.resource(&id);
    assert!(
        r.reasons.iter().any(
            |x| x.code == C::BudgetExhausted && x.detail.as_ref().unwrap()["scope"] == "target"
        )
    );
    // 30 minutes per token.
    assert_eq!(r.retry_after_seconds, Some(30 * 60));
    s.assert_replay_matches();
}

#[test]
fn global_and_requester_and_action_budgets_run_out() {
    for (scope, f) in [
        (
            "global",
            (|p: &mut guard_core::policy::Policy| {
                p.budgets.global = Bucket {
                    capacity: 1,
                    refill_every: Dur::hours(1),
                }
            }) as fn(&mut guard_core::policy::Policy),
        ),
        ("requester", |p| {
            p.budgets.per_requester = Bucket {
                capacity: 1,
                refill_every: Dur::hours(1),
            }
        }),
        ("action", |p| {
            p.actions.restart.budget = Bucket {
                capacity: 1,
                refill_every: Dur::hours(1),
            }
        }),
    ] {
        let mut p = no_cooldowns();
        f(&mut p);
        let mut s = Shell::new(p);
        restart_ok(&mut s, "a");
        let id = s.submit(&restart("b", T0), &sick("b", T0));
        assert_eq!(s.status(&id), Some(Status::Blocked), "{scope}");
        let r = s.resource(&id);
        assert!(
            r.reasons
                .iter()
                .any(|x| x.code == C::BudgetExhausted
                    && x.detail.as_ref().unwrap()["scope"] == scope),
            "{scope}: {:?}",
            r.reasons
        );
        s.advance(3_600_000);
        restart_ok(&mut s, "b");
        s.assert_replay_matches();
    }
}

#[test]
fn target_cooldown_namespace_cooldown_and_global_cooldown() {
    // Target: restart has a 10 minute cooldown.
    let mut s = Shell::new(policy());
    restart_ok(&mut s, "checkout");
    s.advance(120_000);
    let id = s.submit(&restart("checkout", s.now.0), &sick("checkout", s.now.0));
    assert_eq!(s.codes(&id), vec![C::CooldownActive]);
    assert_eq!(s.resource(&id).retry_after_seconds, Some(8 * 60));
    // Namespace: one minute after any action in `shop`.
    let mut s = Shell::new(policy());
    restart_ok(&mut s, "checkout");
    let id = s.submit(&restart("cart", s.now.0), &sick("cart", s.now.0));
    assert_eq!(s.codes(&id), vec![C::CooldownActive]);
    s.advance(60_000);
    restart_ok(&mut s, "cart");
    // Global: across namespaces.
    let mut p = policy();
    p.namespaces.allow.push("pay".into());
    p.cooldowns.global = Dur::mins(5);
    let mut s = Shell::new(p);
    restart_ok(&mut s, "checkout");
    let mut req = restart("ledger", s.now.0);
    req.target = TargetSel::Known {
        target: Target {
            namespace: Some("pay".into()),
            kind: TargetKind::Deployment,
            name: "ledger".into(),
        },
    };
    let mut w = workload("ledger", 3, false);
    w.namespace = "pay".into();
    let id = s.submit(&req, &snap_of(w, s.now.0));
    assert_eq!(s.codes(&id), vec![C::CooldownActive]);
    s.assert_replay_matches();
}

#[test]
fn a_target_with_an_open_action_is_busy() {
    let mut s = Shell::new(no_cooldowns());
    let first = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&first), Some(Status::Executed));
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.codes(&id), vec![C::TargetBusy]);
    assert!(s.k.guard_view(&deploy_target("checkout").key(), s.now).busy);
    s.assert_replay_matches();
}

#[test]
fn blast_radius_counts_targets_per_namespace_in_the_window() {
    let mut p = no_cooldowns();
    p.actions.restart.budget = Bucket {
        capacity: 10,
        refill_every: Dur::mins(1),
    };
    let mut s = Shell::new(p);
    for n in ["a", "b", "c"] {
        restart_ok(&mut s, n);
    }
    let id = s.submit(&restart("d", T0), &sick("d", T0));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert!(s.codes(&id).contains(&C::BlastRadiusExceeded));
    // The window is an hour from the first start.
    assert_eq!(s.resource(&id).retry_after_seconds, Some(3600));
    s.advance(3_600_000);
    restart_ok(&mut s, "d");
    s.assert_replay_matches();
}

#[test]
fn pending_approvals_are_limited_per_requester() {
    let mut s = Shell::new(policy());
    for n in ["a", "b", "c"] {
        let id = s.submit(&rollback(n, T0), &sick(n, T0));
        assert_eq!(s.status(&id), Some(Status::PendingApproval));
    }
    let id = s.submit(&rollback("d", T0), &sick("d", T0));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::PendingLimitReached]);
    s.assert_replay_matches();
}

// ---- stage 2 ----

#[test]
fn namespace_not_allowed_and_protected() {
    let mut p = policy();
    p.namespaces.allow.push(GUARD_NS.into());
    let mut s = Shell::new(p);
    for (ns, code) in [
        ("other", C::NamespaceNotAllowed),
        (GUARD_NS, C::NamespaceProtected),
    ] {
        let mut req = restart("x", T0);
        req.target = TargetSel::Known {
            target: Target {
                namespace: Some(ns.into()),
                kind: TargetKind::Deployment,
                name: "x".into(),
            },
        };
        let mut w = workload("x", 3, false);
        w.namespace = ns.into();
        let id = s.submit(&req, &snap_of(w, T0));
        assert_eq!(s.status(&id), Some(Status::Denied), "{ns}");
        assert!(s.codes(&id).contains(&code), "{ns}: {:?}", s.codes(&id));
    }
    s.assert_replay_matches();
}

#[test]
fn unlisted_requester_is_denied_and_listed_one_may_be_forced_to_approval() {
    let mut p = policy();
    p.requesters.push(Requester {
        id: "agent:careful".into(),
        actions: Selector::all(),
        namespaces: Selector::all(),
        always_require_approval: true,
        budget: None,
    });
    let mut s = Shell::new(p);
    let mut req = restart("checkout", T0);
    req.principal = Principal::Agent("eve".into());
    let id = s.submit(&req, &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert_eq!(s.codes(&id), vec![C::RequesterNotPermitted]);
    req.principal = Principal::Agent("careful".into());
    let id = s.submit(&req, &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    s.assert_replay_matches();
}

#[test]
fn tier_deny_is_action_not_permitted() {
    let mut p = policy();
    p.actions.restart.tier = Tier::Deny;
    let mut s = Shell::new(p);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert_eq!(s.codes(&id), vec![C::ActionNotPermitted]);
}

#[test]
fn unknown_action_is_denied_and_its_params_capped_and_hashed_in_full() {
    let mut s = Shell::new(policy());
    let mut req = restart("checkout", T0);
    req.action = ActionSel::Unknown {
        name: "explode".into(),
    };
    req.params = Err(vec![]);
    let part = "x ".repeat(500);
    req.raw_params = serde_json::json!({
        "a": part, "b": part, "c": part, "d": part,
        "0": "ogd_abcdefghijklmnopqrstuvwxyz0123456789",
    });
    let hash = s.k.action_hash_of(&req);
    let id = s.submit(&req, &sick("checkout", T0));
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Denied);
    assert_eq!(s.codes(&id), vec![C::UnknownAction]);
    assert_eq!(r.action_hash, hash);
    let rec = s
        .log
        .iter()
        .find(|x| x.ty == RecordType::RequestReceived)
        .unwrap();
    let params = &rec.data["params"];
    let text = params["truncated"].as_str().unwrap();
    assert!(text.len() <= 1024);
    assert!(
        text.contains("[REDACTED:"),
        "redacted before the cap: {text}"
    );
    assert!(!text.contains("ogd_abcdefghij"));
    assert!(params["sha256"].as_str().unwrap().starts_with("sha256:"));
    assert!(params["bytes"].as_u64().unwrap() > 3000);
    // Small params are kept as they are.
    req.raw_params = serde_json::json!({"n": 1});
    let id = s.submit(&req, &sick("checkout", T0));
    assert_eq!(s.resource(&id).params, serde_json::json!({"n": 1}));
    s.assert_replay_matches();
}

// ---- commit re-checks ----

#[test]
fn a_policy_change_before_commit_requires_approval_now() {
    let mut s = Shell::new(policy());
    let id = s.new_id();
    let req = restart("checkout", T0);
    let Received::Record(b) = s.k.receive(&id, &req, None, s.now) else {
        panic!()
    };
    s.write(*b);
    let snap = sick("checkout", T0);
    let Evaluated::Commit(b) = s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx()) else {
        panic!()
    };
    s.write(*b);
    let mut p = policy();
    p.actions.restart.tier = Tier::Approval;
    s.load(&p);
    assert!(matches!(
        s.k.commit(&id, &snap, StopRead::Absent, &s.ctx()),
        Committed::Close(_)
    ));
    assert!(!s.commit(&id, &snap, StopRead::Absent, ExecResult::Ok { attempts: 1 }));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::ApprovalNowRequired]);
    s.assert_replay_matches();
}

#[test]
fn every_gate_is_judged_again_at_commit() {
    // A budget spent by another action between submit and commit.
    let mut p = no_cooldowns();
    p.budgets.global = Bucket {
        capacity: 1,
        refill_every: Dur::hours(1),
    };
    let mut s = Shell::new(p);
    let id = s.new_id();
    let req = restart("checkout", T0);
    let Received::Record(b) = s.k.receive(&id, &req, None, s.now) else {
        panic!()
    };
    s.write(*b);
    let snap = sick("checkout", T0);
    let Evaluated::Commit(b) = s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx()) else {
        panic!()
    };
    s.write(*b);
    restart_ok(&mut s, "cart");
    assert!(!s.commit(&id, &snap, StopRead::Absent, ExecResult::Ok { attempts: 1 }));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::BudgetExhausted]);
    // An unreadable snapshot at commit.
    let mut s = Shell::new(policy());
    let id = s.new_id();
    let Received::Record(b) = s.k.receive(&id, &req, None, s.now) else {
        panic!()
    };
    s.write(*b);
    let Evaluated::Commit(b) = s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx()) else {
        panic!()
    };
    s.write(*b);
    let bad = guard_core::snapshot::SnapshotResult::Incomplete {
        what: "pods".into(),
    };
    assert!(!s.commit(&id, &bad, StopRead::Absent, ExecResult::Ok { attempts: 1 }));
    assert_eq!(s.codes(&id), vec![C::PreconditionUnknown]);
    s.assert_replay_matches();
}

#[test]
fn approved_action_whose_target_changed_is_refused() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    let mut w = workload("checkout", 3, false);
    w.uid = "uid-recreated".into();
    assert_eq!(s.decide(&id, &operator(), true, &snap_of(w, T0)), Ok(false));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::TargetChanged]);
    assert!(s.k.state().buckets.is_empty());
    s.assert_replay_matches();
}

#[test]
fn approved_restart_whose_spec_changed_is_refused() {
    let mut p = policy();
    p.requesters[0].always_require_approval = true;
    let mut s = Shell::new(p);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    // Someone ships a new spec before the operator approves the card they were shown.
    let mut w = workload("checkout", 3, false);
    w.generation += 1;
    w.observed_generation = Some(w.generation);
    assert_eq!(s.decide(&id, &operator(), true, &snap_of(w, T0)), Ok(false));
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::TargetChanged]);
    s.assert_replay_matches();
}

#[test]
fn scale_params_and_kinds_come_from_the_checks() {
    let mut s = Shell::new(policy());
    let id = s.submit(&scale("checkout", 50, T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert!(s.codes(&id).contains(&C::ParamOutOfBounds));
    let req = guard_core::request::ValidatedRequest {
        params: Ok(Params::Restart),
        ..request(
            agent(),
            ActionName::Restart,
            Target {
                namespace: Some("shop".into()),
                kind: TargetKind::Pod,
                name: "p".into(),
            },
            Params::Restart,
            T0,
        )
    };
    let id = s.submit(&req, &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert!(s.codes(&id).contains(&C::KindNotSupported));
}

#[test]
fn fractional_params_are_recorded_and_refused() {
    let mut s = Shell::new(policy());
    for (action, params) in [
        ("scale", serde_json::json!({"replicas": 2.5})),
        ("frobnicate", serde_json::json!({"x": 0.5, "big": 1.0e300})),
    ] {
        let body = serde_json::json!({
            "action": action,
            "target": {"namespace": "shop", "kind": "Deployment", "name": "checkout"},
            "params": params,
            "requester": {"id": "agent:bot"},
            "reason": "test",
        });
        let req = guard_core::request::validate(&body, &agent()).expect("validated");
        let id = s.submit(&req, &sick("checkout", T0));
        assert_eq!(
            s.status(&id),
            Some(Status::Denied),
            "{action}: {:?}",
            s.codes(&id)
        );
    }
    s.assert_replay_matches();
}
