//! `guard audit conform <state-dir-or-log-file> [--anchor <seq>:<hash>]`: offline, on files. Exit
//! codes: 0 the log conforms, 1 a violation, 2 a usage error or a log that cannot be read. The logs
//! are hand-built with the builder of the `guard-conform` rule tests.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

#[path = "../../guard-conform/tests/support/mod.rs"]
mod support;

use guard_audit::chain::record_line;
use std::path::Path;
use std::process::{Command, Output, Stdio};
use support::*;

/// The `guard` binary with no server and no token: this command needs neither.
fn guard(args: &[&str]) -> Output {
    Command::new(env!("CARGO_BIN_EXE_guard"))
        .args(args)
        .env_remove("GUARD_SERVER")
        .env_remove("GUARD_TOKEN_FILE")
        .stdin(Stdio::null())
        .output()
        .unwrap()
}

fn out(o: &Output) -> String {
    String::from_utf8_lossy(&o.stdout).into_owned()
}

fn errout(o: &Output) -> String {
    String::from_utf8_lossy(&o.stderr).into_owned()
}

fn path(p: &Path) -> &str {
    p.to_str().unwrap()
}

/// Write the log as Guard does: `audit-000001.jsonl` in a state directory.
fn write(dir: &Path, log: &Log) {
    let text: String = log
        .records
        .iter()
        .map(|r| record_line(r).unwrap() + "\n")
        .collect();
    std::fs::write(dir.join("audit-000001.jsonl"), text).unwrap();
}

/// One automatic restart with its result and outcome.
fn conforming() -> Log {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(45).outcome("act_1", "improved");
    log
}

/// The same, and then a restart that starts while STOP is set.
fn starts_under_stop() -> (Log, u64) {
    let mut log = conforming();
    log.at(400).stop_set();
    let seq = log.at(410).auto_start("act_2", "api");
    (log, seq)
}

#[test]
fn a_conforming_log_exits_0_with_a_summary_line() {
    let tmp = tempfile::tempdir().unwrap();
    let log = conforming();
    write(tmp.path(), &log);
    let o = guard(&["audit", "conform", path(tmp.path())]);
    assert_eq!(o.status.code(), Some(0), "{}{}", out(&o), errout(&o));
    let text = out(&o);
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(
        text.starts_with(&format!(
            "conforms: {} records, 1 action, 1 start (0 void) checked; 0 violations; not checkable: 0",
            log.records.len()
        )),
        "{text}"
    );

    // One log file works as well as a state directory.
    let file = tmp.path().join("audit-000001.jsonl");
    let o = guard(&["audit", "conform", path(&file)]);
    assert_eq!(o.status.code(), Some(0), "{}{}", out(&o), errout(&o));
    assert_eq!(out(&o), text);
}

#[test]
fn a_violation_exits_1_and_names_the_rule_the_record_and_the_action() {
    let tmp = tempfile::tempdir().unwrap();
    let (log, seq) = starts_under_stop();
    write(tmp.path(), &log);
    let o = guard(&["audit", "conform", path(tmp.path())]);
    assert_eq!(o.status.code(), Some(1), "{}{}", out(&o), errout(&o));
    let text = out(&o);
    let lines: Vec<&str> = text.lines().collect();
    assert_eq!(lines.len(), 2, "{text}");
    assert!(
        lines[0].starts_with(&format!(
            "violation: NoActionAfterStop seq={seq} action=act_2: "
        )),
        "{text}"
    );
    assert!(
        lines[1].starts_with(&format!(
            "does not conform: {} records, 2 actions, 2 starts (0 void) checked; 1 violation; not checkable: 0",
            log.records.len()
        )),
        "{text}"
    );
}

#[test]
fn the_anchor_voids_what_follows_it_and_must_be_in_the_log() {
    let tmp = tempfile::tempdir().unwrap();
    let (log, seq) = starts_under_stop();
    write(tmp.path(), &log);
    // Anchored at the stop_set record: the start after it was never confirmed, so it is void.
    let stop = log.head(seq - 3);
    let o = guard(&[
        "audit",
        "conform",
        path(tmp.path()),
        "--anchor",
        &stop.to_string(),
    ]);
    assert_eq!(o.status.code(), Some(0), "{}{}", out(&o), errout(&o));
    assert!(out(&o).contains("2 starts (1 void)"), "{}", out(&o));
    assert!(out(&o).contains(&format!("anchor {stop}")), "{}", out(&o));

    // An anchor the log does not contain is a violation.
    let absent = format!("{}:sha256:{}", stop.seq, "0".repeat(64));
    let o = guard(&["audit", "conform", path(tmp.path()), "--anchor", &absent]);
    assert_eq!(o.status.code(), Some(1), "{}{}", out(&o), errout(&o));
    assert!(
        out(&o).contains("violation: AnchorContained"),
        "{}",
        out(&o)
    );
}

#[test]
fn a_usage_or_read_error_exits_2() {
    let tmp = tempfile::tempdir().unwrap();
    write(tmp.path(), &conforming());

    // No path.
    let o = guard(&["audit", "conform"]);
    assert_eq!(o.status.code(), Some(2), "{}{}", out(&o), errout(&o));
    // An anchor that is not `<seq>:sha256:<hex>`.
    let o = guard(&[
        "audit",
        "conform",
        path(tmp.path()),
        "--anchor",
        "3:nothash",
    ]);
    assert_eq!(o.status.code(), Some(2), "{}{}", out(&o), errout(&o));
    assert!(errout(&o).contains("--anchor"), "{}", errout(&o));
    assert_eq!(out(&o), "");
    // A path that does not exist.
    let missing = tmp.path().join("nowhere");
    let o = guard(&["audit", "conform", path(&missing)]);
    assert_eq!(o.status.code(), Some(2), "{}{}", out(&o), errout(&o));
    assert_eq!(out(&o), "");
    // A directory with no log in it: nothing was checked, which is not "conforms".
    let empty = tempfile::tempdir().unwrap();
    let o = guard(&["audit", "conform", path(empty.path())]);
    assert_eq!(o.status.code(), Some(2), "{}{}", out(&o), errout(&o));
    assert_eq!(out(&o), "");
}

#[test]
fn text_from_the_log_cannot_drive_the_terminal() {
    let tmp = tempfile::tempdir().unwrap();
    let (mut log, _) = starts_under_stop();
    // An action id with an escape sequence in it, in a record that breaks a rule.
    let seq = log.at(420).auto_start("act_\u{1b}[2J\u{202e}", "db");
    write(tmp.path(), &log);
    let o = guard(&["audit", "conform", path(tmp.path())]);
    assert_eq!(o.status.code(), Some(1), "{}{}", out(&o), errout(&o));
    let text = out(&o);
    assert!(text.contains(&format!("seq={seq} ")), "{text}");
    assert!(
        !text.contains('\u{1b}') && !text.contains('\u{202e}'),
        "{text}"
    );
    assert!(text.contains("\\u{001B}"), "{text}");
}
