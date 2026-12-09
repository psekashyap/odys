//! A hand-built log that takes every path the rules know and breaks none of them.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod support;

use guard_audit::RecordType;
use guard_conform::Rule;
use support::*;

/// An automatic restart, an approved rollback that worsens and is compensated, a denied request,
/// STOP and resume, a freeze set and ended, a failed execution, a void start with a result and an
/// outcome recorded for it, and a start after it whose levels count the void start's debit.
pub fn conforming() -> Log {
    let mut log = Log::new();

    // An automatic restart of web: executed, improved.
    log.at(10);
    log.auto_executed("act_1", "web");
    log.at(45).outcome("act_1", "improved");

    // A rollback of api: approved by an operator, executed, worsened, compensated once.
    log.at(60).pending("act_2", "api");
    log.at(70);
    let decided = log.decided("act_2", ALICE, true);
    log.start(
        "act_2",
        Start::of("rollback", "api").approved(decided, ALICE),
    );
    log.executed("act_2");
    log.at(105).outcome("act_2", "worsened");
    log.at(106).compensation_received("act_3", "act_2", "api");
    log.start("act_3", Start::of("scale", "api").compensating("act_2"));
    log.executed("act_3");
    log.at(140).outcome("act_3", "no_change");

    // A request the policy denies.
    log.at(150).received("act_4", "restart", "kube-proxy");
    log.close("act_4", "submit", "deny", "denied");

    // STOP: a request is blocked; after the resume requests run again.
    log.at(160).stop_set();
    log.at(170).received("act_5", "restart", "web");
    log.close("act_5", "submit", "block", "blocked");
    log.at(180).stop_cleared();

    // A run-time freeze, ended by an operator before its time.
    log.at(200).freeze_set(3_000);
    log.at(210).freeze_cleared();

    // A second restart of web after its cooldown; the API server refuses it.
    log.at(400).auto_start("act_6", "web");
    log.result("act_6", "failed", Some("execution_error"));

    // A start the anchor never confirmed. The result and the outcome recorded for it count for
    // nothing; its debit stands.
    log.at(800);
    let void = log.auto_start("act_7", "db");
    log.executed("act_7");
    log.outcome("act_7", "worsened");
    log.unconfirmed(void, "execution_started", "after_anchor_at_startup");
    log.close("act_7", "recovery", "allow", "blocked");

    // A restart of cart: its levels are one lower for the void start's debit.
    log.at(900).auto_executed("act_8", "cart");
    log.at(935).outcome("act_8", "no_change");

    // A read.
    log.push(
        RecordType::Read,
        Some("act_9"),
        serde_json::json!({"principal": BOT, "action": "status", "target": null,
                           "status": "executed"}),
    );
    log
}

#[test]
fn the_conforming_log_conforms() {
    let log = conforming();
    let report = log.check();
    assert_conforms(&report);
    assert_eq!(report.records, log.records.len());
    assert_eq!(report.actions, 8, "{report}");
    assert_eq!(report.starts, 6, "{report}");
    assert_eq!(report.void_starts, 1, "{report}");
    assert!(report.not_checkable.is_empty(), "{report}");
}

#[test]
fn the_summary_counts_records_actions_and_starts() {
    let report = conforming().check();
    let text = report.to_string();
    assert_eq!(text.lines().count(), 1, "no violation lines:\n{text}");
    assert!(text.starts_with("conforms: "), "{text}");
    assert!(text.contains("8 actions"), "{text}");
    assert!(text.contains("6 starts (1 void)"), "{text}");
    assert!(text.contains("0 violations"), "{text}");
    assert!(text.contains("not checkable: 0"), "{text}");
}

#[test]
fn a_violation_is_one_line_with_the_rule_the_seq_and_the_action() {
    let mut log = Log::new();
    log.at(10).stop_set();
    let seq = log.at(20).auto_start("act_1", "web");
    let report = log.check();
    let text = report.to_string();
    let mut lines = text.lines();
    assert_eq!(
        lines.next().unwrap().split(": ").next().unwrap(),
        "violation",
        "{text}"
    );
    assert!(
        text.lines().next().unwrap().starts_with(&format!(
            "violation: NoActionAfterStop seq={seq} action=act_1: "
        )),
        "{text}"
    );
    assert!(
        text.lines()
            .last()
            .unwrap()
            .starts_with("does not conform: "),
        "{text}"
    );
    assert!(text.contains("1 violation;"), "{text}");
}

#[test]
fn every_rule_has_an_id_and_a_statement() {
    let mut ids: Vec<&str> = Rule::ALL.iter().map(|r| r.as_str()).collect();
    ids.sort_unstable();
    ids.dedup();
    assert_eq!(ids.len(), Rule::ALL.len(), "rule ids are unique");
    for r in Rule::ALL {
        assert!(!r.describe().is_empty(), "{r}");
    }
}
