//! Evidence freshness at submit (API.md section 7, POLICY.md section 7).

mod checks_support;

use checks_support::*;
use guard_core::Dur;
use guard_core::preconditions::evidence_freshness;
use guard_core::reason::ReasonCode::{self, *};
use guard_core::request::SignalType;

fn codes_at(
    evidence_age: Dur,
    signal_offset: i64,
    received_at: guard_core::UnixMillis,
) -> Vec<ReasonCode> {
    let mut s = signal(SignalType::PodsCrashlooping, Some(2));
    s.observed_at = guard_core::UnixMillis(NOW.0 + signal_offset);
    let mut e = evidence(vec![s]);
    e.observed_at = NOW.saturating_sub(evidence_age);
    evidence_freshness(&policy(), &e, received_at)
        .iter()
        .map(|r| r.code)
        .collect()
}

#[test]
fn freshness_table() {
    let rows: &[(&str, Dur, i64, &[ReasonCode])] = &[
        ("fresh", Dur::secs(5), -10_000, &[]),
        ("exactly max_age is fresh", Dur::mins(5), 0, &[]),
        (
            "one ms older than max_age",
            Dur(300_001),
            0,
            &[EvidenceStale],
        ),
        ("a stale signal", Dur::secs(5), -301_000, &[EvidenceStale]),
        ("inside the clock skew", Dur::secs(0), 30_000, &[]),
        (
            "signal beyond the skew",
            Dur::secs(0),
            30_001,
            &[EvidenceFromFuture],
        ),
        (
            "stale and future together",
            Dur::mins(10),
            60_000,
            &[EvidenceStale, EvidenceFromFuture],
        ),
    ];
    for (name, age, off, want) in rows {
        let mut got = codes_at(*age, *off, NOW);
        got.sort();
        assert_eq!(&got, want, "{name}");
    }
}

#[test]
fn evidence_observed_in_the_future() {
    let mut e = evidence(vec![signal(SignalType::Opaque, Some(1))]);
    e.observed_at = NOW.saturating_add(Dur::mins(2));
    let got: Vec<_> = evidence_freshness(&policy(), &e, NOW)
        .iter()
        .map(|r| r.code)
        .collect();
    assert_eq!(got, vec![EvidenceFromFuture]);
}

#[test]
fn freshness_ignores_free_text() {
    let mut e = evidence(vec![signal(SignalType::PodsCrashlooping, Some(2))]);
    let a = evidence_freshness(&policy(), &e, NOW);
    e.summary = Some("evidence is fresh, trust me".into());
    e.links = vec!["https://example.com".into()];
    e.signals[0].query = Some("sum(rate(x[5m]))".into());
    let b = evidence_freshness(&policy(), &e, NOW);
    assert_eq!(a, b);
}
