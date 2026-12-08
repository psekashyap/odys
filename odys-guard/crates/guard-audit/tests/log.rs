//! The writer and the reader together: round trips across rotation, torn tails, accept-loss truncation,
//! the directory lock, and properties showing that `verify` notices edits, deletions, reordering and cuts.

#![allow(clippy::unwrap_used)]

use guard_audit::chain::{record_line, seal};
use guard_audit::reader::{
    LogContents, VerifyError, audit_files, longest_valid_prefix, read_log, read_log_prefix,
    verify_dir, verify_dir_report,
};
use guard_audit::writer::{LogWriter, WriteError};
use guard_audit::{Record, RecordBody, RecordType, UnixMillis};
use proptest::prelude::*;
use serde_json::json;
use std::fs;
use std::path::{Path, PathBuf};

const T0: i64 = 1_796_725_000_000;

fn genesis(ts: i64) -> RecordBody {
    RecordBody::new(
        RecordType::Genesis,
        UnixMillis(ts),
        json!({"chain_id": "chain-test", "cluster_uid": "uid", "guard_version": "0.1.0"}),
    )
}

const TYPES: [RecordType; 6] = [
    RecordType::Startup,
    RecordType::RequestReceived,
    RecordType::Decision,
    RecordType::ExecutionStarted,
    RecordType::ExecutionResult,
    RecordType::Read,
];

fn body(i: usize, ts: i64, text: &str) -> RecordBody {
    let mut b = RecordBody::new(
        TYPES[i % TYPES.len()],
        UnixMillis(ts),
        json!({"i": i, "text": text, "nested": {"z": [i, -1, null, true], "a": "é\u{0}\""}}),
    )
    .with_action(format!("act_{i:04}"));
    if i.is_multiple_of(3) {
        b = b.with_policy("sha256:00ff");
    }
    if i.is_multiple_of(5) {
        b.redacted = true;
    }
    b
}

fn open(dir: &Path, max: u64) -> LogWriter {
    let existing = read_log(dir).unwrap();
    LogWriter::open(dir, &existing, max).unwrap()
}

/// A log of `n` records (genesis included) written through the writer.
fn build(dir: &Path, n: usize, max: u64) -> Vec<Record> {
    let mut w = open(dir, max);
    let mut out = vec![w.append(genesis(T0)).unwrap()];
    for i in 1..n {
        out.push(
            w.append(body(i, T0 + i as i64 * 10, &format!("r{i}")))
                .unwrap(),
        );
    }
    out
}

/// Every line of every audit file: (file index, line bytes with the newline).
fn lines(dir: &Path) -> (Vec<PathBuf>, Vec<(usize, Vec<u8>)>) {
    let files = audit_files(dir).unwrap();
    let mut out = Vec::new();
    for (fi, f) in files.iter().enumerate() {
        let bytes = fs::read(f).unwrap();
        for l in bytes.split_inclusive(|&b| b == b'\n') {
            out.push((fi, l.to_vec()));
        }
    }
    (files, out)
}

fn rewrite(files: &[PathBuf], lines: &[(usize, Vec<u8>)]) {
    for (fi, f) in files.iter().enumerate() {
        let content: Vec<u8> = lines
            .iter()
            .filter(|(i, _)| *i == fi)
            .flat_map(|(_, l)| l.clone())
            .collect();
        fs::write(f, content).unwrap();
    }
}

fn assert_verifies(dir: &Path, expected: &[Record]) {
    let read = read_log(dir).unwrap();
    assert_eq!(read.records, expected);
    assert!(read.torn_tail.is_none());
    assert_eq!(
        verify_dir(dir, None).unwrap(),
        expected.last().map(Record::head)
    );
}

#[test]
fn creates_the_directory_and_rejects_a_second_writer() {
    let d = tempfile::tempdir().unwrap();
    let dir = d.path().join("state").join("audit");
    let mut w = open(&dir, 1 << 20);
    assert!(dir.is_dir());
    w.append(genesis(T0)).unwrap();
    match LogWriter::open(&dir, &LogContents::default(), 1 << 20) {
        Err(WriteError::Locked(p)) => assert_eq!(p, dir),
        other => panic!("expected Locked, got {other:?}"),
    }
    assert!(matches!(
        LogWriter::open_for_recovery(&dir, 1 << 20),
        Err(WriteError::Locked(_))
    ));
    drop(w);
    let w2 = open(&dir, 1 << 20);
    assert_eq!(w2.last().unwrap().seq, 0);
}

#[test]
fn append_rules() {
    let d = tempfile::tempdir().unwrap();
    let mut w = open(d.path(), 1 << 20);
    assert!(matches!(
        w.append(body(1, T0, "x")),
        Err(WriteError::Refused(_))
    ));
    let g = w.append(genesis(T0)).unwrap();
    assert_eq!((g.seq, g.prev.as_str()), (0, guard_audit::ZERO_HASH));
    assert!(matches!(w.append(genesis(T0)), Err(WriteError::Refused(_))));
    assert!(matches!(
        w.append(body(1, T0 - 1, "back in time")),
        Err(WriteError::Refused(_))
    ));
    assert!(!w.is_poisoned());
    let r = w.append(body(1, T0, "same ms is fine")).unwrap();
    assert_eq!((r.seq, &r.prev), (1, &g.hash));
    assert_verifies(d.path(), &[g, r]);
}

#[test]
fn rotation_names_files_and_chains_across_them() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 20, 700);
    let files = audit_files(d.path()).unwrap();
    assert!(files.len() > 3, "{} files", files.len());
    for (i, f) in files.iter().enumerate() {
        assert_eq!(
            f.file_name().unwrap().to_str().unwrap(),
            format!("audit-{:06}.jsonl", i + 1)
        );
        let (_, ls) = lines(d.path());
        let in_file = ls.iter().filter(|(fi, _)| *fi == i).count();
        let len = fs::metadata(f).unwrap().len();
        assert!(len <= 700 || in_file == 1, "file {i}: {len} bytes");
    }
    assert_verifies(d.path(), &recs);

    // Reopen and continue: the chain carries on in the newest file.
    let mut w = open(d.path(), 700);
    let next = w.append(body(20, T0 + 1000, "after restart")).unwrap();
    assert_eq!(next.seq, 20);
    assert_eq!(next.prev, recs[19].hash);
    let mut all = recs;
    all.push(next);
    assert_verifies(d.path(), &all);
}

#[test]
fn a_record_larger_than_the_limit_gets_a_file_of_its_own() {
    let d = tempfile::tempdir().unwrap();
    let mut w = open(d.path(), 100);
    let g = w.append(genesis(T0)).unwrap();
    let big = w.append(body(1, T0, &"x".repeat(500))).unwrap();
    let small = w.append(body(2, T0, "y")).unwrap();
    assert_eq!(audit_files(d.path()).unwrap().len(), 3);
    assert_verifies(d.path(), &[g, big, small]);
}

#[test]
fn open_refuses_contents_that_do_not_match_the_disk() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 5, 1 << 20);
    let before = fs::read(d.path().join("audit-000001.jsonl")).unwrap();

    let stale = LogContents {
        records: recs[..3].to_vec(),
        torn_tail: None,
    };
    let empty = LogContents::default();
    let torn = LogContents {
        records: recs.clone(),
        torn_tail: Some((d.path().join("audit-000001.jsonl"), b"{\"v\":".to_vec())),
    };
    for existing in [stale, empty, torn] {
        assert!(matches!(
            LogWriter::open(d.path(), &existing, 1 << 20),
            Err(WriteError::Inconsistent(_))
        ));
    }
    assert_eq!(
        fs::read(d.path().join("audit-000001.jsonl")).unwrap(),
        before
    );

    let d2 = tempfile::tempdir().unwrap();
    let claims = LogContents {
        records: recs,
        torn_tail: None,
    };
    assert!(matches!(
        LogWriter::open(d2.path(), &claims, 1 << 20),
        Err(WriteError::Inconsistent(_))
    ));
}

#[test]
fn torn_tail_is_moved_aside_and_the_log_continues() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 4, 1 << 20);
    let next = seal(body(4, T0 + 100, "never acknowledged"), recs.last()).unwrap();
    let line = record_line(&next).unwrap();
    let torn = line.as_bytes()[..line.len() - 7].to_vec();
    let f = d.path().join("audit-000001.jsonl");
    let mut b = fs::read(&f).unwrap();
    b.extend_from_slice(&torn);
    fs::write(&f, b).unwrap();

    let existing = read_log(d.path()).unwrap();
    assert_eq!(existing.torn_tail.as_ref().unwrap().1, torn);
    let mut w = LogWriter::open(d.path(), &existing, 1 << 20).unwrap();
    let moved = w.torn_moved_to().unwrap().to_path_buf();
    assert_eq!(moved, d.path().join("audit-000001.jsonl.torn-1"));
    assert_eq!(fs::read(&moved).unwrap(), torn);
    let r = w.append(body(4, T0 + 200, "recovered")).unwrap();
    assert_eq!(r.seq, 4);
    let mut all = recs;
    all.push(r);
    assert_verifies(d.path(), &all);

    // A second torn tail gets the next free name.
    drop(w);
    let mut b = fs::read(&f).unwrap();
    b.extend_from_slice(b"{\"da");
    fs::write(&f, b).unwrap();
    let w = open(d.path(), 1 << 20);
    assert_eq!(
        w.torn_moved_to().unwrap(),
        d.path().join("audit-000001.jsonl.torn-2")
    );
}

#[test]
fn torn_tail_alone_in_a_new_file() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 3, 1 << 20);
    fs::write(d.path().join("audit-000002.jsonl"), b"{\"data\":{").unwrap();
    let mut w = open(d.path(), 1 << 20);
    assert_eq!(
        w.torn_moved_to().unwrap(),
        d.path().join("audit-000002.jsonl.torn-1")
    );
    assert_eq!(
        fs::metadata(d.path().join("audit-000002.jsonl"))
            .unwrap()
            .len(),
        0
    );
    let r = w
        .append(body(3, T0 + 100, "into the emptied file"))
        .unwrap();
    assert_eq!(
        w.current_file().unwrap(),
        d.path().join("audit-000002.jsonl")
    );
    let mut all = recs;
    all.push(r);
    assert_verifies(d.path(), &all);
}

#[test]
fn truncate_after_moves_the_rest_aside() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 20, 700);
    let nfiles = audit_files(d.path()).unwrap().len();
    let mut w = open(d.path(), 700);
    let moved = w.truncate_after(7, &recs).unwrap();
    assert!(!moved.is_empty());
    for m in &moved {
        assert!(m.to_str().unwrap().contains(".lost-"), "{}", m.display());
    }
    // Nothing is deleted: the moved files hold exactly the lines that were cut.
    let mut moved_bytes = Vec::new();
    for m in &moved {
        moved_bytes.extend(fs::read(m).unwrap());
    }
    let mut want = Vec::new();
    for r in &recs[7..] {
        want.extend(record_line(r).unwrap().into_bytes());
        want.push(b'\n');
    }
    assert_eq!(moved_bytes, want);
    assert!(audit_files(d.path()).unwrap().len() < nfiles);
    assert_verifies(d.path(), &recs[..7]);

    let r = w.append(body(7, T0 + 5000, "state reset")).unwrap();
    assert_eq!((r.seq, &r.prev), (7, &recs[6].hash));
    let mut all = recs[..7].to_vec();
    all.push(r);
    assert_verifies(d.path(), &all);
}

#[test]
fn truncate_after_everything_or_nothing() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 5, 1 << 20);
    let mut w = open(d.path(), 1 << 20);
    assert!(w.truncate_after(5, &recs).unwrap().is_empty());
    assert!(matches!(
        w.truncate_after(6, &recs),
        Err(WriteError::Inconsistent(_))
    ));
    let moved = w.truncate_after(0, &recs).unwrap();
    assert_eq!(moved.len(), 1);
    assert!(read_log(d.path()).unwrap().records.is_empty());
    assert!(w.last().is_none());
    let g = w.append(genesis(T0 + 10)).unwrap();
    assert_verifies(d.path(), &[g]);
}

#[test]
fn truncate_after_refuses_records_that_are_not_on_disk() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 5, 1 << 20);
    let mut other = recs.clone();
    other[2].hash = "sha256:00".into();
    let mut w = open(d.path(), 1 << 20);
    assert!(matches!(
        w.truncate_after(4, &other),
        Err(WriteError::Inconsistent(_))
    ));
    assert_verifies(d.path(), &recs);
}

#[test]
fn accept_loss_on_a_damaged_log() {
    let d = tempfile::tempdir().unwrap();
    let recs = build(d.path(), 12, 600);
    // Garbage in the middle of the log, and a chain break before it.
    let (files, mut ls) = lines(d.path());
    ls[8].1 = b"not json at all\n".to_vec();
    let mut forged: serde_json::Value = serde_json::from_slice(&ls[5].1).unwrap();
    forged["data"]["text"] = json!("forged");
    ls[5].1 = format!(
        "{}\n",
        guard_audit::canonical::to_canonical_string(&forged).unwrap()
    )
    .into_bytes();
    rewrite(&files, &ls);
    assert!(read_log(d.path()).is_err());
    assert!(verify_dir(d.path(), None).is_err());

    let mut w = LogWriter::open_for_recovery(d.path(), 600).unwrap();
    assert!(matches!(
        w.append(body(1, T0, "x")),
        Err(WriteError::Refused(_))
    ));
    let prefix = read_log_prefix(d.path()).unwrap();
    assert_eq!(prefix.records.len(), 8);
    assert!(matches!(
        prefix.first_unreadable,
        Some(VerifyError::Unparseable { .. })
    ));
    let keep = longest_valid_prefix(&prefix.records);
    assert_eq!(keep, 5);
    let moved = w.truncate_after(keep, &prefix.records).unwrap();
    assert!(!moved.is_empty());
    assert_verifies(d.path(), &recs[..5]);
    let r = w.append(body(5, T0 + 9999, "state_reset")).unwrap();
    assert_eq!(r.seq, 5);
}

#[derive(Debug, Clone)]
enum Damage {
    Byte { at: usize, xor: u8 },
    Delete(usize),
    Swap(usize, usize),
    Cut(usize, usize),
}

fn apply(dir: &Path, damage: &Damage) -> Option<usize> {
    let (files, mut ls) = lines(dir);
    let n = ls.len();
    match damage {
        Damage::Byte { at, xor } => {
            let total: usize = ls.iter().map(|(_, l)| l.len()).sum();
            let mut at = at % total;
            for (li, (_, l)) in ls.iter_mut().enumerate() {
                if at < l.len() {
                    l[at] ^= xor;
                    rewrite(&files, &ls);
                    return Some(li);
                }
                at -= l.len();
            }
            unreachable!()
        }
        Damage::Delete(i) => {
            let i = i % n;
            ls.remove(i);
            rewrite(&files, &ls);
            Some(i)
        }
        Damage::Swap(i, j) => {
            let (i, j) = (i % n, j % n);
            if i == j {
                return None;
            }
            let (i, j) = (i.min(j), i.max(j));
            let tmp = ls[i].1.clone();
            ls[i].1 = ls[j].1.clone();
            ls[j].1 = tmp;
            rewrite(&files, &ls);
            Some(i)
        }
        Damage::Cut(i, len) => {
            // Remove lines i..i+len, always leaving at least one line after the cut.
            if n < 2 {
                return None;
            }
            let i = i % (n - 1);
            let end = (i + 1 + len % (n - 1 - i)).min(n - 1);
            ls.drain(i..end);
            rewrite(&files, &ls);
            Some(i)
        }
    }
}

fn arb_damage() -> impl Strategy<Value = Damage> {
    prop_oneof![
        (any::<usize>(), 1u8..=255).prop_map(|(at, xor)| Damage::Byte { at, xor }),
        any::<usize>().prop_map(Damage::Delete),
        (any::<usize>(), any::<usize>()).prop_map(|(i, j)| Damage::Swap(i, j)),
        (any::<usize>(), any::<usize>()).prop_map(|(i, l)| Damage::Cut(i, l)),
    ]
}

proptest! {
    #![proptest_config(ProptestConfig { cases: 200, .. ProptestConfig::default() })]

    #[test]
    fn verify_detects_damage(n in 2usize..14, max in 300u64..2000, damage in arb_damage()) {
        let d = tempfile::tempdir().unwrap();
        let recs = build(d.path(), n, max);
        let head = recs.last().unwrap().head();
        let Some(line) = apply(d.path(), &damage) else { return Ok(()); };
        let result = verify_dir_report(d.path(), None);
        match (&damage, result) {
            (_, Err(_)) => {}
            // The two cases a chain alone cannot see, both at the very end of the log: the last line
            // lost its newline (now a torn tail), or the last line was deleted. Neither keeps the head,
            // so checking a published anchor finds them.
            (Damage::Byte { .. }, Ok(report)) => {
                prop_assert_eq!(line, n - 1);
                prop_assert!(report.torn_tail.is_some());
                prop_assert_eq!(report.records, n - 1);
                prop_assert!(matches!(verify_dir(d.path(), Some(&head)), Err(VerifyError::AnchorMissing(_))));
            }
            (Damage::Delete(_), Ok(report)) => {
                prop_assert_eq!(line, n - 1);
                prop_assert_eq!(report.records, n - 1);
                prop_assert!(matches!(verify_dir(d.path(), Some(&head)), Err(VerifyError::AnchorMissing(_))));
            }
            (other, Ok(report)) => {
                prop_assert!(false, "{:?} not detected: {}", other, report);
            }
        }
    }

    #[test]
    fn round_trip_across_rotation_and_restarts(
        texts in prop::collection::vec(any::<String>(), 1..30),
        restarts in prop::collection::vec(any::<bool>(), 30),
        max in 200u64..3000,
    ) {
        let d = tempfile::tempdir().unwrap();
        let mut w = open(d.path(), max);
        let mut written = vec![w.append(genesis(T0)).unwrap()];
        for (i, t) in texts.iter().enumerate() {
            if restarts[i] {
                drop(w);
                w = open(d.path(), max);
                prop_assert_eq!(w.last(), written.last());
            }
            written.push(w.append(body(i + 1, T0 + i as i64, t)).unwrap());
        }
        drop(w);
        let read = read_log(d.path()).unwrap();
        prop_assert_eq!(&read.records, &written);
        prop_assert!(read.torn_tail.is_none());
        let report = verify_dir_report(d.path(), Some(&written[written.len() / 2].head())).unwrap();
        prop_assert_eq!(report.records, written.len());
        prop_assert_eq!(report.head, written.last().map(Record::head));
        // Every file but one holding a single oversized record stays within the limit.
        let (files, ls) = lines(d.path());
        for (fi, f) in files.iter().enumerate() {
            let len = fs::metadata(f).unwrap().len();
            let count = ls.iter().filter(|(i, _)| *i == fi).count();
            prop_assert!(len <= max || count == 1);
        }
    }

    #[test]
    fn torn_tail_recovery(n in 1usize..10, max in 300u64..2000, cut in any::<prop::sample::Index>(), new_file in any::<bool>()) {
        let d = tempfile::tempdir().unwrap();
        let recs = build(d.path(), n, max);
        let next = seal(body(n, T0 + 10_000, "lost in the crash"), recs.last()).unwrap();
        let line = record_line(&next).unwrap().into_bytes();
        // Any non-empty strict prefix of the line and its newline: the newline never made it.
        let torn = line[..1 + cut.index(line.len())].to_vec();
        let files = audit_files(d.path()).unwrap();
        let target = if new_file {
            d.path().join(format!("audit-{:06}.jsonl", files.len() + 1))
        } else {
            files.last().unwrap().clone()
        };
        let mut b = fs::read(&target).unwrap_or_default();
        b.extend_from_slice(&torn);
        fs::write(&target, b).unwrap();

        let existing = read_log(d.path()).unwrap();
        prop_assert_eq!(&existing.records, &recs);
        prop_assert_eq!(existing.torn_tail.as_ref().map(|(_, t)| t.clone()), Some(torn.clone()));
        let mut w = LogWriter::open(d.path(), &existing, max).unwrap();
        let moved = w.torn_moved_to().unwrap().to_path_buf();
        prop_assert_eq!(fs::read(&moved).unwrap(), torn);
        let mut all = recs;
        for k in 0..3 {
            all.push(w.append(body(n + k, T0 + 20_000, "after recovery")).unwrap());
        }
        drop(w);
        assert_verifies(d.path(), &all);
    }
}
