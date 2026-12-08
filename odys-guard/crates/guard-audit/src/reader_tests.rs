#![allow(clippy::unwrap_used)]
use super::*;
use crate::chain::seal;
use crate::record::RecordBody;
use serde_json::json;
use std::fs;

const T0: i64 = 1_796_725_000_000;

fn genesis_body() -> RecordBody {
    RecordBody::new(
        RecordType::Genesis,
        UnixMillis(T0),
        json!({"chain_id": "chain-1", "cluster_uid": "uid-1", "guard_version": "0.1.0"}),
    )
}

fn chain(n: usize) -> Vec<Record> {
    let mut out: Vec<Record> = Vec::new();
    out.push(seal(genesis_body(), None).unwrap());
    for i in 1..n {
        let body = RecordBody::new(
            RecordType::Read,
            UnixMillis(T0 + i as i64),
            json!({"i": i, "text": format!("record {i} é\n")}),
        );
        let r = seal(body, out.last()).unwrap();
        out.push(r);
    }
    out
}

fn write_files(dir: &Path, files: &[&[Record]]) {
    for (i, recs) in files.iter().enumerate() {
        let mut text = String::new();
        for r in *recs {
            text.push_str(&record_line(r).unwrap());
            text.push('\n');
        }
        fs::write(dir.join(file_name_for(i as u64 + 1)), text).unwrap();
    }
}

/// Re-hash a record after editing it, keeping its prev.
fn rehash(mut r: Record) -> Record {
    r.hash = record_hash(&r).unwrap();
    r
}

#[test]
fn file_names() {
    assert_eq!(file_name_for(1), "audit-000001.jsonl");
    assert_eq!(file_name_for(1_234_567), "audit-1234567.jsonl");
    assert_eq!(file_number("audit-000042.jsonl"), Some(42));
    assert_eq!(file_number("audit-1234567.jsonl"), Some(1_234_567));
    for bad in [
        "audit-000000.jsonl",
        "audit-42.jsonl",
        "audit-0000042.jsonl",
        "audit-00004a.jsonl",
        "audit-.jsonl",
        "audit-000001.jsonl.torn-1",
        "audit-+00001.jsonl",
    ] {
        assert_eq!(file_number(bad), None, "{bad}");
    }
}

#[test]
fn audit_files_in_numeric_order_skipping_others() {
    let d = tempfile::tempdir().unwrap();
    for n in [
        "audit-000010.jsonl",
        "audit-000002.jsonl",
        "audit-000001.jsonl",
    ] {
        fs::write(d.path().join(n), "").unwrap();
    }
    fs::write(d.path().join("audit.lock"), "").unwrap();
    fs::write(d.path().join("audit-000001.jsonl.torn-1"), "x").unwrap();
    fs::write(d.path().join("audit-000002.jsonl.lost-1"), "x").unwrap();
    let names: Vec<String> = audit_files(d.path())
        .unwrap()
        .iter()
        .map(|p| p.file_name().unwrap().to_string_lossy().into_owned())
        .collect();
    assert_eq!(
        names,
        [
            "audit-000001.jsonl",
            "audit-000002.jsonl",
            "audit-000010.jsonl"
        ]
    );
    fs::write(d.path().join("audit-3.jsonl"), "").unwrap();
    assert!(audit_files(d.path()).is_err());
}

#[test]
fn audit_files_refuses_symlinks() {
    let d = tempfile::tempdir().unwrap();
    fs::write(d.path().join("elsewhere"), "").unwrap();
    std::os::unix::fs::symlink(
        d.path().join("elsewhere"),
        d.path().join("audit-000001.jsonl"),
    )
    .unwrap();
    assert!(audit_files(d.path()).is_err());
    assert!(matches!(
        read_log(d.path()),
        Err(VerifyError::Layout { .. })
    ));
}

#[test]
fn verify_accepts_a_good_chain() {
    assert_eq!(verify_records(&[]).unwrap(), None);
    let c = chain(5);
    assert_eq!(verify_records(&c).unwrap(), Some(c[4].head()));
    assert_eq!(longest_valid_prefix(&c), 5);
}

fn first_bad(records: &[Record]) -> (u64, String) {
    match verify_records(records) {
        Err(VerifyError::Bad { seq, problem }) => (seq, problem),
        other => panic!("expected Bad, got {other:?}"),
    }
}

#[test]
fn verify_genesis_rules() {
    let mut c = chain(2);
    c[0] = rehash(Record {
        ty: RecordType::Startup,
        ..c[0].clone()
    });
    assert_eq!(first_bad(&c).0, 0);

    let mut c = chain(1);
    c[0] = rehash(Record {
        prev: "sha256:1".into(),
        ..c[0].clone()
    });
    assert!(first_bad(&c).1.contains("zeros"));

    let mut c = chain(1);
    c[0] = rehash(Record {
        data: json!({"chain_id": "x"}),
        ..c[0].clone()
    });
    assert!(first_bad(&c).1.contains("genesis data"));

    let mut c = chain(1);
    c[0] = rehash(Record {
        data: json!({"chain_id": "", "cluster_uid": "u", "guard_version": "v"}),
        ..c[0].clone()
    });
    assert!(first_bad(&c).1.contains("empty chain id"));

    let mut c = chain(1);
    c[0] = rehash(Record {
        seq: 1,
        ..c[0].clone()
    });
    assert_eq!(first_bad(&c).0, 0);

    let mut c = chain(3);
    let g2 = seal(genesis_body(), Some(&c[1])).unwrap();
    c[2] = g2;
    assert_eq!(first_bad(&c), (2, "a second genesis record".into()));
}

#[test]
fn verify_names_the_first_bad_seq() {
    // Wrong hash.
    let mut c = chain(5);
    c[2].hash = c[1].hash.clone();
    let (seq, p) = first_bad(&c);
    assert_eq!(seq, 2);
    assert!(p.contains("does not recompute"), "{p}");
    assert_eq!(longest_valid_prefix(&c), 2);

    // Edited data with the hash recomputed: the next record's prev no longer matches.
    let mut c = chain(5);
    c[2] = rehash(Record {
        data: json!({"forged": true}),
        ..c[2].clone()
    });
    let (seq, p) = first_bad(&c);
    assert_eq!(seq, 3);
    assert!(p.contains("prev"), "{p}");

    // A deleted record.
    let mut c = chain(5);
    c.remove(2);
    let (seq, p) = first_bad(&c);
    assert_eq!(seq, 2);
    assert!(p.contains("found seq 3"), "{p}");

    // Swapped records.
    let mut c = chain(5);
    c.swap(1, 3);
    assert_eq!(first_bad(&c).0, 1);

    // Wrong version.
    let mut c = chain(3);
    c[1] = rehash(Record {
        v: 2,
        ..c[1].clone()
    });
    assert_eq!(first_bad(&c).0, 1);

    // A float in data cannot be canonical.
    let mut c = chain(3);
    c[2].data = json!({"x": 0.5});
    assert!(first_bad(&c).1.contains("not canonical"));
}

#[test]
fn verify_refuses_timestamps_going_backwards() {
    let c = chain(2);
    let back = seal(
        RecordBody::new(RecordType::Read, UnixMillis(c[1].ts.0 - 1), json!({})),
        Some(&c[1]),
    )
    .unwrap();
    let mut c2 = c.clone();
    c2.push(back);
    let (seq, p) = first_bad(&c2);
    assert_eq!(seq, 2);
    assert!(p.contains("earlier"), "{p}");
    // Equal timestamps are fine.
    let same = seal(
        RecordBody::new(RecordType::Read, c[1].ts, json!({})),
        Some(&c[1]),
    )
    .unwrap();
    let mut c3 = c;
    c3.push(same);
    assert!(verify_records(&c3).is_ok());
}

#[test]
fn newest_and_contains_head() {
    let c = chain(3);
    assert_eq!(newest_ts(&c), Some(c[2].ts));
    assert_eq!(newest_ts(&[]), None);
    assert!(contains_head(&c, &c[1].head()));
    assert!(!contains_head(
        &c,
        &AnchorHead {
            seq: 1,
            hash: c[2].hash.clone()
        }
    ));
    assert!(!contains_head(
        &c,
        &AnchorHead {
            seq: 3,
            hash: c[2].hash.clone()
        }
    ));
    assert!(!contains_head(
        &c,
        &AnchorHead {
            seq: u64::MAX,
            hash: String::new()
        }
    ));
}

#[test]
fn read_missing_and_empty_directories() {
    let d = tempfile::tempdir().unwrap();
    let missing = d.path().join("nope");
    let c = read_log(&missing).unwrap();
    assert!(c.records.is_empty() && c.torn_tail.is_none());
    assert!(matches!(
        verify_dir(&missing, None),
        Err(VerifyError::Io { .. })
    ));
    assert_eq!(verify_dir(d.path(), None).unwrap(), None);
    let report = verify_dir_report(d.path(), None).unwrap();
    assert_eq!(report.to_string(), "ok: the log is empty");
}

#[test]
fn read_and_verify_across_files() {
    let d = tempfile::tempdir().unwrap();
    let c = chain(7);
    write_files(d.path(), &[&c[..3], &c[3..5], &c[5..]]);
    let read = read_log(d.path()).unwrap();
    assert_eq!(read.records, c);
    assert!(read.torn_tail.is_none());
    let report = verify_dir_report(d.path(), Some(&c[4].head())).unwrap();
    assert_eq!(report.head, Some(c[6].head()));
    assert_eq!((report.records, report.files), (7, 3));
    let text = report.to_string();
    assert!(
        text.starts_with("ok: 7 records in 3 files, head 6:sha256:"),
        "{text}"
    );
    assert!(text.contains("contains the anchor 4:sha256:"), "{text}");

    let wrong = AnchorHead {
        seq: 4,
        hash: c[3].hash.clone(),
    };
    assert_eq!(
        verify_dir(d.path(), Some(&wrong)),
        Err(VerifyError::AnchorMissing(wrong))
    );
}

#[test]
fn verify_dir_names_file_and_line() {
    let d = tempfile::tempdir().unwrap();
    let mut c = chain(6);
    c[4] = rehash(Record {
        data: json!({"forged": 1}),
        ..c[4].clone()
    });
    write_files(d.path(), &[&c[..3], &c[3..]]);
    let e = verify_dir(d.path(), None).unwrap_err();
    assert_eq!(e.first_bad_seq(), Some(5));
    let text = e.to_string();
    assert!(text.contains("seq 5"), "{text}");
    assert!(text.contains("audit-000002.jsonl line 3"), "{text}");
}

#[test]
fn layout_errors() {
    let c = chain(4);
    // A gap in the numbering.
    let d = tempfile::tempdir().unwrap();
    write_files(d.path(), &[&c[..2], &c[2..]]);
    fs::rename(
        d.path().join("audit-000002.jsonl"),
        d.path().join("audit-000003.jsonl"),
    )
    .unwrap();
    assert!(matches!(
        read_log(d.path()),
        Err(VerifyError::Layout { .. })
    ));
    // Not starting at 1.
    fs::rename(
        d.path().join("audit-000001.jsonl"),
        d.path().join("audit-000002.jsonl"),
    )
    .unwrap();
    assert!(matches!(
        read_log(d.path()),
        Err(VerifyError::Layout { .. })
    ));

    // An empty file before the last.
    let d = tempfile::tempdir().unwrap();
    write_files(d.path(), &[&c[..2], &[], &c[2..]]);
    let e = read_log(d.path()).unwrap_err();
    assert!(e.to_string().contains("empty file"), "{e}");

    // An empty last file is fine (a crash between creating it and the first write).
    let d = tempfile::tempdir().unwrap();
    write_files(d.path(), &[&c[..2], &c[2..], &[]]);
    assert_eq!(read_log(d.path()).unwrap().records, c);

    // A missing newline before the last file.
    let d = tempfile::tempdir().unwrap();
    write_files(d.path(), &[&c[..2], &c[2..]]);
    let p = d.path().join("audit-000001.jsonl");
    let mut b = fs::read(&p).unwrap();
    b.pop();
    fs::write(&p, b).unwrap();
    let e = read_log(d.path()).unwrap_err();
    assert!(e.to_string().contains("no final newline"), "{e}");
}

#[test]
fn unreadable_lines_name_file_and_line() {
    let c = chain(3);
    let good: Vec<String> = c.iter().map(|r| record_line(r).unwrap()).collect();
    let spaced = good[1].replacen(',', ", ", 1);
    // The same members in reverse (non-canonical) order.
    let reordered = {
        let v: serde_json::Value = serde_json::from_str(&good[1]).unwrap();
        let mut s = String::from("{");
        for (i, k) in ["v", "type", "ts", "seq", "prev", "hash", "data"]
            .iter()
            .enumerate()
        {
            if i > 0 {
                s.push(',');
            }
            s.push_str(&format!(
                "\"{k}\":{}",
                crate::canonical::to_canonical_string(&v[*k]).unwrap()
            ));
        }
        s.push('}');
        s
    };
    let extra_field = good[1].replacen('{', "{\"zz\":1,", 1);
    let cases: Vec<(&str, Vec<u8>)> = vec![
        ("empty line", b"".to_vec()),
        ("not UTF-8", vec![0xff, 0xfe]),
        ("not a valid record", b"{\"v\":1}".to_vec()),
        ("not a valid record", extra_field.into_bytes()),
        ("canonical", spaced.into_bytes()),
        ("canonical", reordered.into_bytes()),
    ];
    for (want, bad) in cases {
        let d = tempfile::tempdir().unwrap();
        let mut bytes = Vec::new();
        bytes.extend_from_slice(good[0].as_bytes());
        bytes.push(b'\n');
        bytes.extend_from_slice(&bad);
        bytes.push(b'\n');
        bytes.extend_from_slice(good[2].as_bytes());
        bytes.push(b'\n');
        fs::write(d.path().join("audit-000001.jsonl"), &bytes).unwrap();
        match read_log(d.path()) {
            Err(VerifyError::Unparseable {
                path,
                line,
                problem,
            }) => {
                assert!(path.ends_with("audit-000001.jsonl"));
                assert_eq!(line, 2);
                assert!(problem.contains(want), "{want}: {problem}");
                assert!(problem.contains("expected seq 1"), "{problem}");
            }
            other => panic!("{want}: {other:?}"),
        }
        // The lenient reader stops there and keeps what came before.
        let p = read_log_prefix(d.path()).unwrap();
        assert_eq!(p.records, c[..1]);
        assert!(p.first_unreadable.is_some());
    }
}

#[test]
fn torn_tail_is_reported_not_an_error() {
    let d = tempfile::tempdir().unwrap();
    let c = chain(4);
    write_files(d.path(), &[&c[..2], &c[2..3]]);
    let p = d.path().join("audit-000002.jsonl");
    let line = record_line(&c[3]).unwrap();
    let torn = &line.as_bytes()[..line.len() / 2];
    let mut b = fs::read(&p).unwrap();
    b.extend_from_slice(torn);
    fs::write(&p, b).unwrap();
    let read = read_log(d.path()).unwrap();
    assert_eq!(read.records, c[..3]);
    let (tp, tb) = read.torn_tail.unwrap();
    assert_eq!(tp, p);
    assert_eq!(tb, torn);
    let report = verify_dir_report(d.path(), None).unwrap();
    assert_eq!(report.torn_tail, Some(p));
    assert!(report.to_string().contains("incomplete"));

    // A complete record without its newline is still a torn tail: it was never acknowledged.
    let d = tempfile::tempdir().unwrap();
    write_files(d.path(), &[&c[..3]]);
    let p = d.path().join("audit-000001.jsonl");
    let mut b = fs::read(&p).unwrap();
    b.extend_from_slice(line.as_bytes());
    fs::write(&p, b).unwrap();
    let read = read_log(d.path()).unwrap();
    assert_eq!(read.records.len(), 3);
    assert_eq!(read.torn_tail.unwrap().1, line.as_bytes());
}
