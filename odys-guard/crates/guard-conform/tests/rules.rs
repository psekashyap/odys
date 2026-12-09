//! One log per rule that breaks that rule and no other, and the checker must report it under the
//! rule's name. Beside each, the nearest log that does not break it.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod support;

use guard_audit::chain::record_hash;
use guard_audit::{AnchorHead, RecordType};
use guard_conform::{Rule, check_records};
use serde_json::json;
use support::*;

// ---- the chain ----

#[test]
fn hash_chain_a_record_changed_after_it_was_sealed() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let i = log.records.len() - 1;
    log.records[i].data["attempts"] = json!(7);
    let v = only(&log.check(), Rule::HashChain);
    assert_eq!(v.seq, log.records[i].seq);
}

#[test]
fn hash_chain_a_prev_that_is_not_the_hash_before_it() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let i = log.records.len() - 1;
    log.records[i].prev = guard_audit::ZERO_HASH.to_string();
    log.records[i].hash = record_hash(&log.records[i]).unwrap();
    let v = only(&log.check(), Rule::HashChain);
    assert_eq!(v.seq, log.records[i].seq);
}

#[test]
fn hash_chain_a_log_that_does_not_begin_with_genesis() {
    let mut log = Log::empty();
    log.push(
        RecordType::Startup,
        None,
        json!({"guard_version": "0.1.0", "anchor": "none", "anchored_seq": null}),
    );
    assert_breaks(&log.check(), &[Rule::HashChain]);
}

#[test]
fn seq_contiguous_a_gap_in_a_chain_that_links() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    // The last record claims a sequence number one too high; its hash is computed over that, so
    // the chain itself still verifies, and the records after it continue from there.
    let i = log.records.len() - 1;
    log.records[i].seq += 1;
    log.records[i].hash = record_hash(&log.records[i]).unwrap();
    let gap = log.records[i].seq;
    log.submit("act_1", "allow");
    let v = only(&log.check(), Rule::SeqContiguous);
    assert_eq!(v.seq, gap);
}

#[test]
fn timestamps_monotonic_a_record_dated_before_the_one_before_it() {
    let mut log = Log::new();
    log.at(100).received("act_1", "restart", "web");
    let seq = log.at(99).submit("act_1", "allow");
    let v = only(&log.check(), Rule::TimestampsMonotonic);
    assert_eq!(v.seq, seq);
    assert_eq!(v.action_id.as_deref(), Some("act_1"));
}

#[test]
fn anchor_contained_the_log_must_hold_the_anchored_record_with_that_hash() {
    let mut log = Log::new();
    let start = log.at(10).auto_executed("act_1", "web");
    assert_conforms(&log.check_anchored(start));

    let wrong = AnchorHead {
        seq: start,
        hash: guard_audit::ZERO_HASH.to_string(),
    };
    let v = only(
        &check_records(&log.records, Some(&wrong)),
        Rule::AnchorContained,
    );
    assert_eq!(v.seq, start);

    let beyond = AnchorHead {
        seq: 10_000,
        hash: log.records[0].hash.clone(),
    };
    only(
        &check_records(&log.records, Some(&beyond)),
        Rule::AnchorContained,
    );
}

// ---- actions ----

#[test]
fn action_recorded_an_action_id_received_twice() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.close("act_1", "submit", "deny", "denied");
    let seq = log.at(20).received("act_1", "restart", "api");
    let v = only(&log.check(), Rule::ActionRecorded);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_1")));
}

#[test]
fn action_recorded_a_decision_about_an_action_never_received() {
    let mut log = Log::new();
    let seq = log.at(10).submit("act_9", "allow");
    let v = only(&log.check(), Rule::ActionRecorded);
    assert_eq!(v.seq, seq);
}

// ---- a start needs an allowing decision ----

#[test]
fn start_requires_allow_a_start_without_a_request() {
    let mut log = Log::new();
    let seq = log.at(10).start("act_1", Start::restart("web"));
    let v = only(&log.check(), Rule::StartRequiresAllow);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_1")));
}

#[test]
fn start_requires_allow_a_start_without_a_decision() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.start("act_1", Start::restart("web"));
    only(&log.check(), Rule::StartRequiresAllow);
}

#[test]
fn start_requires_allow_a_start_with_another_action_hash() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let mut data = log.start_data("act_1", &Start::restart("web"));
    data["action_hash"] = json!(hash_of("something else"));
    log.push(RecordType::ExecutionStarted, Some("act_1"), data);
    only(&log.check(), Rule::StartRequiresAllow);
}

#[test]
fn start_requires_allow_a_start_of_a_dry_run() {
    let mut log = Log::new();
    let mut data = Log::received_data("act_1", "restart", "web", BOT);
    data["dry_run"] = json!(true);
    log.at(10)
        .push(RecordType::RequestReceived, Some("act_1"), data);
    log.submit("act_1", "allow");
    log.start("act_1", Start::restart("web"));
    only(&log.check(), Rule::StartRequiresAllow);
}

#[test]
fn start_requires_allow_a_start_decided_outside_enforce_mode() {
    for mode in ["shadow", "dry_run"] {
        let mut log = Log::new();
        log.at(10).received("act_1", "restart", "web");
        let mut data = Log::decision_data("submit", "allow", None);
        data["mode"] = json!(mode);
        log.push(RecordType::Decision, Some("act_1"), data);
        log.start("act_1", Start::restart("web"));
        only(&log.check(), Rule::StartRequiresAllow);
    }
}

#[test]
fn start_requires_allow_a_compensation_start_whose_request_names_another_original() {
    let mut log = worsened("act_1", "web");
    log.at(50)
        .compensation_received("act_2", "act_other", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    only(&log.check(), Rule::StartRequiresAllow);
}

#[test]
fn no_denied_action_executes_a_start_after_a_closing_decision() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.close("act_1", "submit", "deny", "denied");
    let seq = log.start("act_1", Start::restart("web"));
    let v = only(&log.check(), Rule::NoDeniedActionExecutes);
    assert_eq!(v.seq, seq);
}

#[test]
fn no_denied_action_executes_a_start_after_a_commit_time_block() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    log.close("act_1", "commit", "allow", "blocked");
    log.start("act_1", Start::restart("web"));
    only(&log.check(), Rule::NoDeniedActionExecutes);
}

#[test]
fn no_denied_action_executes_a_start_after_an_operators_denial() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    log.at(20).decided("act_1", ALICE, false);
    // An approval written after the denial: well formed, and too late.
    let late = log.at(21).decided("act_1", ALICE, true);
    log.start("act_1", Start::of("rollback", "web").approved(late, ALICE));
    only(&log.check(), Rule::NoDeniedActionExecutes);
}

#[test]
fn no_denied_action_executes_a_start_after_approval_expired() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    let decided = log.at(20).decided("act_1", ALICE, true);
    log.at(30).push(
        RecordType::ApprovalExpired,
        Some("act_1"),
        json!({"expires_at": ts(70)}),
    );
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    only(&log.check(), Rule::NoDeniedActionExecutes);
}

#[test]
fn a_denial_by_someone_who_may_not_decide_closes_nothing() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    log.at(20).decided("act_1", "agent:other", false);
    let decided = log.at(21).decided("act_1", ALICE, true);
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    assert_conforms(&log.check());
}

#[test]
fn no_duplicate_execution_an_action_that_starts_twice() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    // After the cooldown, with the right levels: only the second start itself is wrong.
    let seq = log.at(400).start("act_1", Start::restart("web"));
    let v = only(&log.check(), Rule::NoDuplicateExecutionAfterCrash);
    assert_eq!(v.seq, seq);
}

#[test]
fn no_duplicate_execution_a_confirmed_start_after_a_void_one() {
    let mut log = Log::new();
    let void = log.at(10).auto_start("act_1", "web");
    log.unconfirmed(void, "execution_started", "after_anchor_at_startup");
    log.at(400).start("act_1", Start::restart("web"));
    only(&log.check(), Rule::NoDuplicateExecutionAfterCrash);
}

// ---- approvals ----

/// A pending rollback of `name`, approved by `by` ten seconds later; returns the decision's seq.
fn approved_by(log: &mut Log, id: &str, name: &str, by: &str) -> u64 {
    log.at(10).pending(id, name);
    log.at(20).decided(id, by, true)
}

#[test]
fn an_approved_action_conforms() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", ALICE);
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    log.executed("act_1");
    assert_conforms(&log.check());
}

#[test]
fn no_approval_tier_without_approval_a_start_that_names_no_approval() {
    let mut log = Log::new();
    approved_by(&mut log, "act_1", "web", ALICE);
    let seq = log.start("act_1", Start::of("rollback", "web"));
    let v = only(&log.check(), Rule::NoApprovalTierWithoutApproval);
    assert_eq!(v.seq, seq);
}

#[test]
fn no_approval_tier_without_approval_an_approval_of_another_action() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    log.pending("act_2", "api");
    let other = log.at(20).decided("act_2", ALICE, true);
    log.start("act_1", Start::of("rollback", "web").approved(other, ALICE));
    only(&log.check(), Rule::NoApprovalTierWithoutApproval);
}

#[test]
fn no_approval_tier_without_approval_an_approval_shown_another_hash() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    let decided = log.at(20).push(
        RecordType::ApprovalDecided,
        Some("act_1"),
        json!({"approved": true, "by": ALICE, "shown_hash": hash_of("another"), "message": null}),
    );
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    only(&log.check(), Rule::NoApprovalTierWithoutApproval);
}

#[test]
fn no_approval_tier_without_approval_a_denial_named_as_the_approval() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    // By a principal who may not decide, so the denial itself closes nothing.
    let denial = log.at(20).decided("act_1", "agent:other", false);
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(denial, ALICE),
    );
    only(&log.check(), Rule::NoApprovalTierWithoutApproval);
}

#[test]
fn no_approval_tier_without_approval_an_approval_nobody_requested() {
    let mut log = Log::new();
    log.at(10).received("act_1", "rollback", "web");
    log.submit("act_1", "require_approval");
    let decided = log.at(20).decided("act_1", ALICE, true);
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    only(&log.check(), Rule::NoApprovalTierWithoutApproval);
}

#[test]
fn no_self_approval_the_requester_approves_its_own_request() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", BOT);
    let seq = log.start("act_1", Start::of("rollback", "web").approved(decided, BOT));
    let v = only(&log.check(), Rule::NoSelfApproval);
    assert_eq!(v.seq, seq);
}

#[test]
fn no_self_approval_an_agent_principal_approves() {
    for by in [
        "agent:other",
        "sa:shop:default",
        "operator:",
        "guard:compensation",
    ] {
        let mut log = Log::new();
        let decided = approved_by(&mut log, "act_1", "web", by);
        log.start("act_1", Start::of("rollback", "web").approved(decided, by));
        only(&log.check(), Rule::NoSelfApproval);
    }
}

#[test]
fn no_expired_approval_use_a_decision_at_the_expiry() {
    let mut log = Log::new();
    log.at(10).pending("act_1", "web");
    // The approval expires 60 s after it was requested: a decision at that instant is too late.
    let decided = log.at(70).decided("act_1", ALICE, true);
    let seq = log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    let v = only(&log.check(), Rule::NoExpiredApprovalUse);
    assert_eq!(v.seq, seq);
}

#[test]
fn no_expired_approval_use_a_start_after_the_expiry_of_an_approval_given_in_time() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", ALICE);
    log.at(71).start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    only(&log.check(), Rule::NoExpiredApprovalUse);
}

#[test]
fn a_start_one_millisecond_before_the_expiry_conforms() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", ALICE);
    log.at(69).start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    assert_conforms(&log.check());
}

#[test]
fn no_approval_reuse_one_approval_two_starts() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", ALICE);
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    log.executed("act_1");
    // The approval lasts a minute; the per-target cooldown would be broken inside it, so the second
    // start is on a policy without one.
    let mut policy = policy();
    policy["actions"]["rollback"]["cooldown"] = json!("0s");
    log.at(30).load_policy(policy);
    let seq = log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    // An approval is bound to one action id, so a second use is always a second start of that
    // action as well: both rules are broken, and both are reported.
    let report = log.check();
    assert_breaks(
        &report,
        &[Rule::NoApprovalReuse, Rule::NoDuplicateExecutionAfterCrash],
    );
    assert!(report.violations.iter().all(|v| v.seq == seq), "{report}");
}

// ---- STOP and freezes ----

#[test]
fn no_action_after_stop_a_start_while_stop_is_set() {
    let mut log = Log::new();
    log.at(10).stop_set();
    let seq = log.at(20).auto_start("act_1", "web");
    let v = only(&log.check(), Rule::NoActionAfterStop);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_1")));
}

#[test]
fn a_start_after_a_confirmed_resume_conforms() {
    let mut log = Log::new();
    log.at(10).stop_set();
    log.at(15).stop_cleared();
    log.at(20).auto_start("act_1", "web");
    assert_conforms(&log.check());
}

#[test]
fn no_action_after_stop_a_resume_the_anchor_never_confirmed_clears_nothing() {
    let mut log = Log::new();
    log.at(10).stop_set();
    let cleared = log.at(15).stop_cleared();
    log.unconfirmed(cleared, "stop_cleared", "anchor_write_failed");
    log.at(20).auto_start("act_1", "web");
    only(&log.check(), Rule::NoActionAfterStop);
}

#[test]
fn no_action_after_stop_a_resume_after_the_anchor_clears_nothing() {
    let mut log = Log::new();
    let stop = log.at(10).stop_set();
    log.at(15).stop_cleared();
    log.at(20).auto_start("act_1", "web");
    // With the anchor on the stop_set, the resume and the start after it are both unconfirmed: the
    // start is void and is not judged.
    assert_conforms(&log.check_anchored(stop));
    // A start the anchor confirms, behind a resume an unconfirmed record voids, is judged.
    let mut log = Log::new();
    log.at(10).stop_set();
    let cleared = log.at(15).stop_cleared();
    let start = log.at(20).auto_start("act_1", "web");
    log.at(30)
        .unconfirmed(cleared, "stop_cleared", "after_anchor_at_startup");
    only(&log.check_anchored(start), Rule::NoActionAfterStop);
}

#[test]
fn no_action_after_stop_a_state_reset_sets_stop() {
    let mut log = Log::new();
    log.at(10).state_reset();
    log.at(20).auto_start("act_1", "web");
    only(&log.check(), Rule::NoActionAfterStop);
}

#[test]
fn no_action_after_stop_a_compensation_is_stopped_too() {
    let mut log = worsened("act_1", "web");
    log.at(45).stop_set();
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    only(&log.check(), Rule::NoActionAfterStop);
}

#[test]
fn no_action_during_freeze_a_start_inside_a_run_time_freeze() {
    let mut log = Log::new();
    log.at(10).freeze_set(300);
    let seq = log.at(100).auto_start("act_1", "web");
    let v = only(&log.check(), Rule::NoActionDuringFreeze);
    assert_eq!(v.seq, seq);
}

#[test]
fn a_start_after_the_freeze_ended_conforms() {
    // By its own end.
    let mut log = Log::new();
    log.at(10).freeze_set(300);
    log.at(300).auto_start("act_1", "web");
    assert_conforms(&log.check());
    // By an operator.
    let mut log = Log::new();
    log.at(10).freeze_set(300);
    log.at(50).freeze_cleared();
    log.at(100).auto_start("act_1", "web");
    assert_conforms(&log.check());
}

#[test]
fn no_action_during_freeze_a_second_freeze_only_extends() {
    let mut log = Log::new();
    log.at(10).freeze_set(300);
    log.at(20).freeze_set(100);
    log.at(200).auto_start("act_1", "web");
    only(&log.check(), Rule::NoActionDuringFreeze);
}

#[test]
fn no_action_during_freeze_an_unfreeze_the_anchor_never_confirmed_ends_nothing() {
    let mut log = Log::new();
    log.at(10).freeze_set(300);
    let cleared = log.at(50).freeze_cleared();
    log.unconfirmed(cleared, "freeze_cleared", "anchor_write_failed");
    log.at(100).auto_start("act_1", "web");
    only(&log.check(), Rule::NoActionDuringFreeze);
}

#[test]
fn an_unfreeze_voided_by_a_later_reset_counted_until_then() {
    // `anchor_missing_at_reset`: accept-loss could not tell which unfreeze was real, so every
    // freeze the log ever set is back from that record on. The unfreeze was real when it was
    // written, and the start that followed it then was allowed.
    let mut log = Log::new();
    log.at(10).freeze_set(3_000);
    let cleared = log.at(50).freeze_cleared();
    log.at(100).auto_executed("act_1", "web");
    log.at(500).state_reset();
    log.unconfirmed(cleared, "freeze_cleared", "anchor_missing_at_reset");
    log.at(600).stop_cleared();
    assert_conforms(&log.check());
    // From the reset on the freeze holds again, until its own end.
    log.at(700).auto_start("act_2", "api");
    only(&log.check(), Rule::NoActionDuringFreeze);
}

#[test]
fn a_compensation_is_exempt_from_freezes() {
    let mut log = worsened("act_1", "web");
    log.at(45).freeze_set(3_000);
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    assert_conforms(&log.check());
}

fn policy_with_freeze(freeze: serde_json::Value) -> serde_json::Value {
    let mut p = policy();
    p["freezes"] = json!([freeze]);
    p
}

#[test]
fn no_action_during_freeze_a_policy_freeze_with_an_absolute_window() {
    let freeze = json!({"name": "release", "from": ts(0), "to": ts(600),
                        "namespaces": ["shop"], "actions": ["*"], "during": "block"});
    let mut log = Log::with_policy(policy_with_freeze(freeze.clone()));
    log.at(100).auto_start("act_1", "web");
    only(&log.check(), Rule::NoActionDuringFreeze);

    // After the window.
    let mut log = Log::with_policy(policy_with_freeze(freeze.clone()));
    log.at(600).auto_start("act_1", "web");
    assert_conforms(&log.check());

    // A freeze of another namespace, of another action, or one that asks for approval only.
    for (key, value) in [
        ("namespaces", json!(["other"])),
        ("actions", json!(["scale"])),
        ("during", json!("require_approval")),
    ] {
        let mut f = freeze.clone();
        f[key] = value;
        let mut log = Log::with_policy(policy_with_freeze(f));
        log.at(100).auto_start("act_1", "web");
        assert_conforms(&log.check());
    }
}

#[test]
fn a_weekly_policy_freeze_is_not_checkable() {
    let freeze = json!({"name": "nights",
                        "weekly": {"days": ["mon"], "from": "22:00", "to": "06:00",
                                   "timezone": "Europe/Berlin"},
                        "namespaces": ["*"], "actions": ["*"], "during": "block"});
    let mut log = Log::with_policy(policy_with_freeze(freeze));
    let seq = log.at(100).auto_start("act_1", "web");
    let report = log.check();
    assert_conforms(&report);
    assert_eq!(report.not_checkable.len(), 1, "{report}");
    let n = &report.not_checkable[0];
    assert_eq!(
        (n.rule, n.seq, n.action_id.as_deref()),
        (Rule::NoActionDuringFreeze, seq, Some("act_1"))
    );
    assert!(
        report
            .summary()
            .contains("not checkable: 1 (NoActionDuringFreeze 1)"),
        "{report}"
    );
}

// ---- budgets ----

#[test]
fn every_start_debited_a_start_that_skips_a_bucket() {
    for skipped in 0..4 {
        let mut log = Log::new();
        log.at(10).received("act_1", "restart", "web");
        log.submit("act_1", "allow");
        let mut data = log.start_data("act_1", &Start::restart("web"));
        data["debits"].as_array_mut().unwrap().remove(skipped);
        let seq = log.push(RecordType::ExecutionStarted, Some("act_1"), data);
        let v = only(&log.check(), Rule::EveryStartDebited);
        assert_eq!(v.seq, seq);
    }
}

#[test]
fn every_start_debited_a_debit_of_another_targets_bucket() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let mut data = log.start_data("act_1", &Start::restart("web"));
    data["debits"][1]["bucket"] = json!("target:shop/Deployment/api");
    log.push(RecordType::ExecutionStarted, Some("act_1"), data);
    only(&log.check(), Rule::EveryStartDebited);
}

#[test]
fn every_start_debited_a_debit_that_names_no_bucket() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let mut data = log.start_data("act_1", &Start::restart("web"));
    data["debits"]
        .as_array_mut()
        .unwrap()
        .push(json!({"bucket": "", "capacity": 1, "refill_every": "1h", "level_before": 1}));
    log.push(RecordType::ExecutionStarted, Some("act_1"), data);
    only(&log.check(), Rule::EveryStartDebited);
}

#[test]
fn budget_never_negative_a_debit_of_an_empty_bucket() {
    // The target bucket holds two tokens and refills hourly: a third start inside the hour finds it
    // empty. The record says so itself (level 0), and the start was written all the same.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(400).auto_executed("act_2", "web");
    let seq = log.at(800).auto_start("act_3", "web");
    let v = only(&log.check(), Rule::BudgetNeverNegative);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_3")));
    assert!(v.message.contains("target:shop/Deployment/web"), "{v}");
}

#[test]
fn budget_refill_only_a_level_that_rose_without_a_refill() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(400).received("act_2", "restart", "web");
    log.submit("act_2", "allow");
    // The target bucket was debited once and refills hourly: 390 s later it holds 1, not 2.
    let seq = log.start("act_2", Start::restart("web").level(1, 2));
    let v = only(&log.check(), Rule::BudgetRefillOnly);
    assert_eq!(v.seq, seq);
    assert!(v.message.contains("target:shop/Deployment/web"), "{v}");
}

#[test]
fn budget_refill_only_a_level_lower_than_the_replay() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    log.start("act_1", Start::restart("web").level(3, 9));
    only(&log.check(), Rule::BudgetRefillOnly);
}

#[test]
fn a_bucket_refills_one_token_per_whole_interval() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(400).auto_executed("act_2", "web");
    // 3,599 s after the first debit the target bucket is still empty; the test above covers that.
    // One hour after it (at 3,610 s) it holds one token again, and the others are back to
    // capacity minus one: 5 - 2 + 1, 2 - 2 + 1, 5 - 2 + 1, 10 - 2 + 1.
    log.at(3_610).received("act_3", "restart", "web");
    log.submit("act_3", "allow");
    log.start(
        "act_3",
        Start::restart("web")
            .level(0, 4)
            .level(1, 1)
            .level(2, 4)
            .level(3, 9),
    );
    assert_conforms(&log.check());

    // One second earlier nothing has refilled.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(400).auto_executed("act_2", "api");
    log.at(3_609).received("act_3", "restart", "web");
    log.submit("act_3", "allow");
    log.start("act_3", Start::restart("web").level(1, 2));
    only(&log.check(), Rule::BudgetRefillOnly);
}

#[test]
fn a_policy_with_a_lower_capacity_clamps_a_level_for_good() {
    // Global capacity 10 -> 3 -> 10 with no time for a refill: the clamp to 3 stays.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let mut low = policy();
    low["budgets"]["global"]["capacity"] = json!(3);
    log.at(20).load_policy(low);
    log.at(30).load_policy(policy());
    log.at(400).received("act_2", "restart", "api");
    log.submit("act_2", "allow");
    log.start("act_2", Start::restart("api").level(3, 3));
    assert_conforms(&log.check());

    // Without the clamp the level would still be 9, which is what a refund looks like.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(400).received("act_2", "restart", "api");
    log.submit("act_2", "allow");
    log.start("act_2", Start::restart("api").level(3, 3));
    only(&log.check(), Rule::BudgetRefillOnly);
}

#[test]
fn a_void_start_takes_one_token_and_its_own_numbers_are_not_read() {
    // The void start claims a full global bucket of 99: the claim is not read. Its debit stands.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(400).received("act_2", "restart", "api");
    log.submit("act_2", "allow");
    let mut data = log.start_data("act_2", &Start::restart("api"));
    data["debits"][3] =
        json!({"bucket": "global", "capacity": 99, "refill_every": "1s", "level_before": 99});
    let void = log.push(RecordType::ExecutionStarted, Some("act_2"), data);
    log.unconfirmed(void, "execution_started", "after_anchor_at_startup");
    log.at(800).received("act_3", "restart", "cart");
    log.submit("act_3", "allow");
    // Global: 10, minus act_1, minus the void start.
    log.start("act_3", Start::restart("cart").level(3, 8));
    assert_conforms(&log.check());
}

#[test]
fn a_void_start_never_refills_the_buckets_it_names() {
    // An hour after act_1 every bucket would have one token back. The void start takes one token
    // from each level as it stood and starts the refill clocks again at its own time: no interval
    // is read for it, since the policy record is not one the anchor covers.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(3700).received("act_2", "restart", "web");
    log.submit("act_2", "allow");
    let void = log.start("act_2", Start::restart("web"));
    log.unconfirmed(void, "execution_started", "after_anchor_at_startup");
    // 3700 s after the void start, one token is back in each: 5-1-1+1, 2-1-1+1, 5-1-1+1, 10-1-1+1.
    log.at(7400).received("act_3", "restart", "web");
    log.submit("act_3", "allow");
    log.start(
        "act_3",
        Start::restart("web")
            .level(0, 4)
            .level(1, 1)
            .level(2, 4)
            .level(3, 9),
    );
    assert_conforms(&log.check());
}

#[test]
fn a_debit_without_its_numbers_is_not_checkable() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let mut data = log.start_data("act_1", &Start::restart("web"));
    data["debits"][3]
        .as_object_mut()
        .unwrap()
        .remove("refill_every");
    let seq = log.push(RecordType::ExecutionStarted, Some("act_1"), data);
    let report = log.check();
    assert_conforms(&report);
    assert_eq!(report.not_checkable.len(), 1, "{report}");
    assert_eq!(
        (report.not_checkable[0].rule, report.not_checkable[0].seq),
        (Rule::BudgetRefillOnly, seq)
    );
}

// ---- cooldowns ----

#[test]
fn cooldown_respected_two_starts_on_one_target_inside_the_cooldown() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let seq = log.at(309).auto_start("act_2", "web");
    let v = only(&log.check(), Rule::CooldownRespected);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_2")));
}

#[test]
fn a_start_exactly_one_cooldown_later_conforms() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(310).auto_start("act_2", "web");
    assert_conforms(&log.check());
}

#[test]
fn cooldown_respected_the_cooldown_of_a_void_start_stands() {
    let mut log = Log::new();
    let void = log.at(10).auto_start("act_1", "web");
    log.unconfirmed(void, "execution_started", "after_anchor_at_startup");
    log.at(100).auto_start("act_2", "web");
    only(&log.check(), Rule::CooldownRespected);
}

#[test]
fn a_compensation_neither_waits_for_a_cooldown_nor_starts_one() {
    let mut log = worsened("act_1", "web");
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    log.executed("act_2");
    // 300 s after the original, 260 s after the compensation.
    log.at(310).auto_start("act_3", "web");
    assert_conforms(&log.check());
}

#[test]
fn the_cooldown_is_the_one_of_the_policy_in_force_at_the_later_start() {
    // A shorter cooldown in a newer policy applies to the earlier start too.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let mut short = policy();
    short["actions"]["restart"]["cooldown"] = json!("1m");
    log.at(50).load_policy(short);
    log.at(100).auto_start("act_2", "web");
    assert_conforms(&log.check());

    // And a longer one as well.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let mut long = policy();
    long["actions"]["restart"]["cooldown"] = json!("10m");
    log.at(50).load_policy(long);
    log.at(400).auto_start("act_2", "web");
    only(&log.check(), Rule::CooldownRespected);
}

#[test]
fn cooldown_respected_the_namespace_and_global_cooldowns_of_the_policy() {
    for scope in ["namespace", "global"] {
        let mut p = policy();
        p["cooldowns"][scope] = json!("2m");
        let mut log = Log::with_policy(p.clone());
        log.at(10).auto_executed("act_1", "web");
        let seq = log.at(100).auto_start("act_2", "api");
        let v = only(&log.check(), Rule::CooldownRespected);
        assert_eq!(v.seq, seq);
        assert!(v.message.contains(scope), "{v}");

        let mut log = Log::with_policy(p);
        log.at(10).auto_executed("act_1", "web");
        log.at(130).auto_start("act_2", "api");
        assert_conforms(&log.check());
    }
}

#[test]
fn a_cooldown_the_log_does_not_hold_is_not_checkable() {
    // The policy changed between the two starts and the new one does not give the cooldown.
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let mut p = policy();
    p["actions"]["restart"]
        .as_object_mut()
        .unwrap()
        .remove("cooldown");
    log.at(50).load_policy(p);
    let seq = log.at(100).auto_start("act_2", "web");
    let report = log.check();
    assert_conforms(&report);
    assert_eq!(report.not_checkable.len(), 1, "{report}");
    assert_eq!(
        (report.not_checkable[0].rule, report.not_checkable[0].seq),
        (Rule::CooldownRespected, seq)
    );
}

// ---- results and outcomes ----

#[test]
fn every_execution_audited_a_result_without_a_start() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let seq = log.executed("act_1");
    let v = only(&log.check(), Rule::EveryExecutionAudited);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_1")));
}

#[test]
fn every_execution_audited_a_second_result() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    let seq = log.result("act_1", "failed", Some("execution_error"));
    let v = only(&log.check(), Rule::EveryExecutionAudited);
    assert_eq!(v.seq, seq);
}

#[test]
fn every_execution_audited_an_outcome_without_a_result() {
    let mut log = Log::new();
    log.at(10).auto_start("act_1", "web");
    let seq = log.at(45).outcome("act_1", "improved");
    let v = only(&log.check(), Rule::EveryExecutionAudited);
    assert_eq!(v.seq, seq);
}

#[test]
fn every_execution_audited_an_outcome_of_an_execution_that_was_refused() {
    for code in ["execution_error", "execution_forbidden"] {
        let mut log = Log::new();
        log.at(10).auto_start("act_1", "web");
        log.result("act_1", "failed", Some(code));
        log.at(45).outcome("act_1", "unknown");
        only(&log.check(), Rule::EveryExecutionAudited);
    }
}

#[test]
fn an_outcome_follows_a_timeout_or_an_indeterminate_result_too() {
    for code in ["execution_timeout", "execution_indeterminate"] {
        let mut log = Log::new();
        log.at(10).auto_start("act_1", "web");
        log.result("act_1", "failed", Some(code));
        log.at(45).outcome("act_1", "unknown");
        assert_conforms(&log.check());
    }
}

#[test]
fn every_execution_audited_a_second_outcome() {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(45).outcome("act_1", "improved");
    let seq = log.at(46).outcome("act_1", "worsened");
    let v = only(&log.check(), Rule::EveryExecutionAudited);
    assert_eq!(v.seq, seq);
}

// ---- compensation ----

/// A scale of `name` that executed and worsened (at 40 s).
fn worsened(id: &str, name: &str) -> Log {
    let mut log = Log::new();
    log.at(10).received(id, "scale", name);
    log.submit(id, "allow");
    log.start(id, Start::of("scale", name));
    log.executed(id);
    log.at(40).outcome(id, "worsened");
    log
}

#[test]
fn a_compensation_of_a_worsened_action_conforms() {
    let mut log = worsened("act_1", "web");
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    log.executed("act_2");
    log.at(90).outcome("act_2", "worsened");
    assert_conforms(&log.check());
}

#[test]
fn compensation_bounded_a_compensation_of_an_action_that_did_not_worsen() {
    for verdict in [Some("improved"), Some("no_change"), Some("unknown"), None] {
        let mut log = Log::new();
        log.at(10).received("act_1", "scale", "web");
        log.submit("act_1", "allow");
        log.start("act_1", Start::of("scale", "web"));
        log.executed("act_1");
        if let Some(v) = verdict {
            log.at(40).outcome("act_1", v);
        }
        log.at(50).compensation_received("act_2", "act_1", "web");
        let seq = log.start("act_2", Start::of("scale", "web").compensating("act_1"));
        let v = only(&log.check(), Rule::CompensationBounded);
        assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_2")));
    }
}

#[test]
fn compensation_bounded_a_second_compensation() {
    let mut log = worsened("act_1", "web");
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    log.executed("act_2");
    log.at(60).compensation_received("act_3", "act_1", "web");
    let seq = log.start("act_3", Start::of("scale", "web").compensating("act_1"));
    let v = only(&log.check(), Rule::CompensationBounded);
    assert_eq!(v.seq, seq);
}

#[test]
fn compensation_bounded_a_compensation_of_a_compensation() {
    let mut log = worsened("act_1", "web");
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    log.executed("act_2");
    log.at(90).outcome("act_2", "worsened");
    log.at(100).compensation_received("act_3", "act_2", "web");
    let seq = log.start("act_3", Start::of("scale", "web").compensating("act_2"));
    let v = only(&log.check(), Rule::CompensationBounded);
    assert_eq!(v.seq, seq);
}

#[test]
fn compensation_bounded_a_compensation_of_an_action_that_never_started() {
    let mut log = Log::new();
    log.at(10).received("act_1", "scale", "web");
    log.close("act_1", "submit", "block", "blocked");
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    only(&log.check(), Rule::CompensationBounded);
}

// ---- void records ----

#[test]
fn no_effect_without_anchored_grant_a_start_on_an_approval_the_anchor_never_confirmed() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", ALICE);
    log.unconfirmed(decided, "approval_decided", "anchor_write_failed");
    let seq = log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    let v = only(&log.check(), Rule::NoEffectWithoutAnchoredGrant);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_1")));
}

#[test]
fn a_second_approval_after_a_void_one_conforms() {
    let mut log = Log::new();
    let void = approved_by(&mut log, "act_1", "web", ALICE);
    log.unconfirmed(void, "approval_decided", "anchor_write_failed");
    let decided = log.at(30).decided("act_1", ALICE, true);
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    assert_conforms(&log.check());
}

#[test]
fn no_effect_without_anchored_grant_an_approval_older_than_a_state_reset() {
    let mut log = Log::new();
    let decided = approved_by(&mut log, "act_1", "web", ALICE);
    log.at(25).state_reset();
    log.at(30).stop_cleared();
    log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    only(&log.check(), Rule::NoEffectWithoutAnchoredGrant);
}

/// A void scale of web with a result and a worsened outcome recorded for it (a forged tail), and
/// the `unconfirmed` record Guard wrote at its next start.
fn void_worsened() -> (Log, u64) {
    let mut log = Log::new();
    log.at(10).received("act_1", "scale", "web");
    log.submit("act_1", "allow");
    let void = log.start("act_1", Start::of("scale", "web"));
    log.executed("act_1");
    log.at(40).outcome("act_1", "worsened");
    log.at(45)
        .unconfirmed(void, "execution_started", "after_anchor_at_startup");
    (log, void)
}

#[test]
fn a_result_and_an_outcome_recorded_for_a_void_start_break_nothing() {
    let (mut log, _) = void_worsened();
    let report = log.check();
    assert_conforms(&report);
    assert_eq!((report.starts, report.void_starts), (1, 1));
    // Nor does a compensation that was received and then closed without a start.
    log.at(50).compensation_received("act_2", "act_1", "web");
    log.close("act_2", "recovery", "block", "blocked");
    assert_conforms(&log.check());
}

#[test]
fn no_effect_without_anchored_grant_a_compensation_start_for_a_void_start() {
    let (mut log, _) = void_worsened();
    log.at(50).compensation_received("act_2", "act_1", "web");
    let seq = log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    let v = only(&log.check(), Rule::NoEffectWithoutAnchoredGrant);
    assert_eq!((v.seq, v.action_id.as_deref()), (seq, Some("act_2")));
}

#[test]
fn with_an_anchor_a_start_after_it_is_void() {
    // A start during STOP breaks NoActionAfterStop...
    let mut log = Log::new();
    let stop = log.at(10).stop_set();
    log.at(20).auto_start("act_1", "web");
    log.executed("act_1");
    log.at(50).outcome("act_1", "worsened");
    only(&log.check(), Rule::NoActionAfterStop);
    // ...unless the anchor shows it never counted: then it was never sent, and neither it nor what
    // is recorded for it is judged.
    let report = log.check_anchored(stop);
    assert_conforms(&report);
    assert_eq!((report.starts, report.void_starts), (1, 1));
    // A compensation start after the anchor is void itself.
    log.at(60).compensation_received("act_2", "act_1", "web");
    log.start("act_2", Start::of("scale", "web").compensating("act_1"));
    let report = log.check_anchored(stop);
    assert_conforms(&report);
    assert_eq!((report.starts, report.void_starts), (2, 2));
}

#[test]
fn an_unconfirmed_record_naming_a_later_record_voids_nothing() {
    // Guard names only a record it has written. A marker for a number not written yet names
    // nothing: the start that lands there during STOP is judged.
    let mut log = Log::new();
    log.at(10).stop_set();
    let next = log.records.len() as u64;
    // The marker takes `next`; received, decision and start follow.
    log.unconfirmed(next + 3, "execution_started", "after_anchor_at_startup");
    let seq = log.at(20).auto_start("act_1", "web");
    assert_eq!(seq, next + 3);
    let v = only(&log.check(), Rule::NoActionAfterStop);
    assert_eq!(v.seq, seq);
}

#[test]
fn an_unconfirmed_record_naming_a_record_of_another_type_voids_nothing() {
    let mut log = Log::new();
    log.at(10).stop_set();
    let received = log.at(20).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let seq = log.start("act_1", Start::restart("web"));
    log.unconfirmed(received, "request_received", "after_anchor_at_startup");
    let v = only(&log.check(), Rule::NoActionAfterStop);
    assert_eq!(v.seq, seq);
}

#[test]
fn with_an_anchor_a_marker_after_it_cannot_take_back_a_start_it_covers() {
    // The start during STOP is at the anchored record: it was sent. A marker appended after the
    // anchor does not make it void.
    let mut log = Log::new();
    log.at(10).stop_set();
    let seq = log.at(20).auto_start("act_1", "web");
    log.unconfirmed(seq, "execution_started", "after_anchor_at_startup");
    let v = only(&log.check_anchored(seq), Rule::NoActionAfterStop);
    assert_eq!(v.seq, seq);
    // Without an anchor to say which records it covers, the marker is taken as written.
    assert_conforms(&log.check());
}

// ---- payloads the checker cannot read ----

#[test]
fn a_start_whose_payload_cannot_be_read_is_not_checkable() {
    let mut log = Log::new();
    log.at(10).received("act_1", "restart", "web");
    log.submit("act_1", "allow");
    let seq = log.push(
        RecordType::ExecutionStarted,
        Some("act_1"),
        json!({"debits": "not a list"}),
    );
    let report = log.check();
    assert_conforms(&report);
    assert_eq!(report.not_checkable.len(), 1, "{report}");
    assert_eq!(report.not_checkable[0].seq, seq);
}

#[test]
fn an_approval_without_a_readable_expiry_is_not_checkable() {
    let mut log = Log::new();
    log.at(10).received("act_1", "rollback", "web");
    log.submit("act_1", "require_approval");
    log.push(
        RecordType::ApprovalRequested,
        Some("act_1"),
        json!({"action_hash": hash_of("act_1"), "requester": BOT}),
    );
    let decided = log.at(20).decided("act_1", ALICE, true);
    let seq = log.start(
        "act_1",
        Start::of("rollback", "web").approved(decided, ALICE),
    );
    let report = log.check();
    assert_conforms(&report);
    assert_eq!(report.not_checkable.len(), 1, "{report}");
    assert_eq!(
        (report.not_checkable[0].rule, report.not_checkable[0].seq),
        (Rule::NoExpiredApprovalUse, seq)
    );
}
