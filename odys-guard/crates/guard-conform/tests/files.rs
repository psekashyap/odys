//! Reading the log to check from disk: a state directory as Guard writes it, or one log file.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod support;

use guard_audit::Record;
use guard_audit::chain::record_line;
use guard_conform::{ReadError, Rule, check_path};
use std::path::Path;
use support::*;

fn lines(records: &[Record]) -> String {
    records
        .iter()
        .map(|r| record_line(r).unwrap() + "\n")
        .collect()
}

fn small_log() -> Log {
    let mut log = Log::new();
    log.at(10).auto_executed("act_1", "web");
    log.at(45).outcome("act_1", "improved");
    log
}

/// Write the records as two audit files, split after `first` records.
fn write_dir(dir: &Path, records: &[Record], first: usize) {
    std::fs::write(dir.join("audit-000001.jsonl"), lines(&records[..first])).unwrap();
    std::fs::write(dir.join("audit-000002.jsonl"), lines(&records[first..])).unwrap();
}

#[test]
fn a_state_directory_is_read_file_by_file_in_order() {
    let log = small_log();
    let tmp = tempfile::tempdir().unwrap();
    write_dir(tmp.path(), &log.records, 4);
    // What else Guard keeps in the directory is skipped.
    std::fs::write(tmp.path().join("guard.lock"), "").unwrap();
    std::fs::write(tmp.path().join("audit-000002.jsonl.torn-1"), "{\"half").unwrap();
    let report = check_path(tmp.path(), None).unwrap();
    assert_conforms(&report);
    assert_eq!(report.records, log.records.len());
    assert_eq!((report.actions, report.starts), (1, 1));
    assert!(!report.torn_tail);
}

#[test]
fn one_log_file_is_read_as_the_whole_log() {
    let log = small_log();
    let tmp = tempfile::tempdir().unwrap();
    let file = tmp.path().join("copied-from-the-pod.jsonl");
    std::fs::write(&file, lines(&log.records)).unwrap();
    let report = check_path(&file, None).unwrap();
    assert_conforms(&report);
    assert_eq!(report.records, log.records.len());
}

#[test]
fn the_anchor_is_checked_against_the_files() {
    let log = small_log();
    let tmp = tempfile::tempdir().unwrap();
    write_dir(tmp.path(), &log.records, 2);
    let start = log
        .records
        .iter()
        .find(|r| r.ty == guard_audit::RecordType::ExecutionStarted)
        .unwrap();
    let report = check_path(tmp.path(), Some(&start.head())).unwrap();
    assert_conforms(&report);
    assert!(report.summary().contains(&start.head().to_string()));
    let mut wrong = start.head();
    wrong.seq += 1;
    let report = check_path(tmp.path(), Some(&wrong)).unwrap();
    only(&report, Rule::AnchorContained);
}

#[test]
fn a_rule_broken_in_the_files_is_reported() {
    let mut log = Log::new();
    log.at(10).stop_set();
    log.at(20).auto_start("act_1", "web");
    let tmp = tempfile::tempdir().unwrap();
    write_dir(tmp.path(), &log.records, 3);
    only(
        &check_path(tmp.path(), None).unwrap(),
        Rule::NoActionAfterStop,
    );
}

#[test]
fn a_line_that_does_not_read_is_a_hash_chain_violation_and_the_rest_is_still_replayed() {
    let log = small_log();
    let n = log.records.len();
    let tmp = tempfile::tempdir().unwrap();
    for as_dir in [true, false] {
        let mut text = lines(&log.records[..n - 1]);
        text.push_str("{\"not\":\"a record\"}\n");
        let path = if as_dir {
            std::fs::write(tmp.path().join("audit-000001.jsonl"), &text).unwrap();
            tmp.path().to_path_buf()
        } else {
            let f = tmp.path().join("one.jsonl");
            std::fs::write(&f, &text).unwrap();
            f
        };
        let report = check_path(&path, None).unwrap();
        let v = only(&report, Rule::HashChain);
        assert_eq!(v.seq, (n - 1) as u64, "{report}");
        assert_eq!(report.records, n - 1);
    }
}

#[test]
fn a_line_that_is_not_canonical_json_does_not_read() {
    let log = small_log();
    let tmp = tempfile::tempdir().unwrap();
    let file = tmp.path().join("one.jsonl");
    let pretty = serde_json::to_string(&log.records[0]).unwrap() + "\n";
    assert_ne!(
        pretty,
        lines(&log.records[..1]),
        "serde's field order is not canonical"
    );
    std::fs::write(&file, pretty).unwrap();
    let v = only(&check_path(&file, None).unwrap(), Rule::HashChain);
    assert_eq!(v.seq, 0);
}

#[test]
fn a_final_line_cut_short_is_not_read_and_is_noted() {
    let log = small_log();
    let tmp = tempfile::tempdir().unwrap();
    for as_dir in [true, false] {
        let mut text = lines(&log.records);
        text.push_str("{\"v\":1,\"seq\":");
        let path = if as_dir {
            std::fs::write(tmp.path().join("audit-000001.jsonl"), &text).unwrap();
            tmp.path().to_path_buf()
        } else {
            let f = tmp.path().join("one.jsonl");
            std::fs::write(&f, &text).unwrap();
            f
        };
        let report = check_path(&path, None).unwrap();
        assert_conforms(&report);
        assert!(report.torn_tail);
        assert_eq!(report.records, log.records.len());
        assert!(report.summary().contains("incomplete"), "{report}");
    }
}

#[test]
fn a_path_that_cannot_be_read_or_holds_no_log_is_an_error_not_a_pass() {
    let tmp = tempfile::tempdir().unwrap();
    let missing = tmp.path().join("nowhere");
    assert!(matches!(
        check_path(&missing, None),
        Err(ReadError::Io { .. })
    ));
    // A directory without audit files: a mistyped path must not conform.
    assert!(matches!(
        check_path(tmp.path(), None),
        Err(ReadError::Empty { .. })
    ));
    let empty = tmp.path().join("empty.jsonl");
    std::fs::write(&empty, "").unwrap();
    assert!(matches!(
        check_path(&empty, None),
        Err(ReadError::Empty { .. })
    ));
}

#[test]
fn a_gap_in_the_file_numbering_does_not_read() {
    let log = small_log();
    let tmp = tempfile::tempdir().unwrap();
    std::fs::write(
        tmp.path().join("audit-000001.jsonl"),
        lines(&log.records[..3]),
    )
    .unwrap();
    std::fs::write(
        tmp.path().join("audit-000003.jsonl"),
        lines(&log.records[3..]),
    )
    .unwrap();
    let report = check_path(tmp.path(), None).unwrap();
    assert_breaks(&report, &[Rule::HashChain]);
}
