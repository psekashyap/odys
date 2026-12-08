//! Freeze windows (POLICY.md section 12): weekly windows in an IANA time zone (compiled-in tz data, no
//! I/O), absolute windows, and Guard's run-time freeze.
//!
//! Choices of DESIGN.md section 17, item 6: a local time that a DST change skips starts at the next valid
//! instant; a local time that occurs twice starts at its first occurrence; `to: "24:00"` is the end of
//! that day; a `to` at or before `from` ends on the next day. Anything that cannot be read (an unknown
//! time zone, a malformed time) counts as covering, with no known end: unknown means refusal.

use crate::policy::{Freeze, Weekday, Weekly};
use guard_audit::UnixMillis;
use jiff::civil::{Date, DateTime, Time};
use jiff::tz::{AmbiguousOffset, TimeZone};

/// Whether `freeze` covers `now` for this namespace and action. Returns the end of the covering window
/// when known (for `detail.until` and `retry_after_seconds`).
pub fn freeze_covers(
    freeze: &Freeze,
    namespace: Option<&str>,
    action: &str,
    now: UnixMillis,
) -> Option<Option<UnixMillis>> {
    if !freeze.actions.matches(action) {
        return None;
    }
    let ns_ok = match namespace {
        Some(ns) => freeze.namespaces.matches(ns),
        // A Node action has no namespace: only a freeze over every namespace covers it.
        None => freeze.namespaces.0.iter().any(|s| s == "*"),
    };
    if !ns_ok {
        return None;
    }
    let absolute = freeze.from.is_some() || freeze.to.is_some();
    let mut found: Option<Option<UnixMillis>> = None;
    if absolute {
        let after_from = freeze.from.is_none_or(|f| now >= f);
        let before_to = freeze.to.is_none_or(|t| now < t);
        if after_from && before_to {
            found = Some(freeze.to);
        }
    }
    if let Some(w) = &freeze.weekly {
        if let Some(end) = weekly_covers(w, now) {
            found = Some(match (found, end) {
                (Some(Some(a)), Some(b)) => Some(a.max(b)),
                (Some(None), _) | (_, None) => None,
                (None, e) => e,
            });
        }
    }
    if !absolute && freeze.weekly.is_none() {
        // A freeze with no window at all: fail closed.
        return Some(None);
    }
    found
}

/// The end of the weekly window that covers `now`, following back-to-back windows; `Some(None)` when
/// the window cannot be computed (fail closed).
fn weekly_covers(w: &Weekly, now: UnixMillis) -> Option<Option<UnixMillis>> {
    let Ok(tz) = TimeZone::get(&w.timezone) else {
        return Some(None);
    };
    let (Some(from), Some(to)) = (parse_hhmm(&w.from, false), parse_hhmm(&w.to, true)) else {
        return Some(None);
    };
    let mut end = match window_end_at(w, &tz, from, to, now) {
        Ok(Some(e)) => e,
        Ok(None) => return None,
        Err(()) => return Some(None),
    };
    // Back-to-back windows (sat 00:00-24:00, sun 00:00-24:00): report the end of the last one.
    for _ in 0..8 {
        match window_end_at(w, &tz, from, to, end) {
            Ok(Some(e)) if e > end => end = e,
            Ok(_) => break,
            Err(()) => return Some(None),
        }
    }
    Some(Some(end))
}

/// The end of a weekly window covering `at`, if any.
fn window_end_at(
    w: &Weekly,
    tz: &TimeZone,
    from: (i8, i8),
    to: (i8, i8),
    at: UnixMillis,
) -> Result<Option<UnixMillis>, ()> {
    let ts = jiff::Timestamp::from_millisecond(at.0).map_err(|_| ())?;
    let today = ts.to_zoned_datetime(tz.clone()).date();
    let mut best: Option<UnixMillis> = None;
    for start_day in [today.yesterday().map_err(|_| ())?, today] {
        if !w.days.contains(&weekday_of(start_day)) {
            continue;
        }
        let start = resolve(tz, start_day, from)?;
        let end = if to == (24, 0) {
            resolve(tz, start_day.tomorrow().map_err(|_| ())?, (0, 0))?
        } else if to > from {
            resolve(tz, start_day, to)?
        } else {
            resolve(tz, start_day.tomorrow().map_err(|_| ())?, to)?
        };
        if start <= at && at < end {
            best = Some(best.map_or(end, |b: UnixMillis| b.max(end)));
        }
    }
    Ok(best)
}

fn weekday_of(d: Date) -> Weekday {
    use jiff::civil::Weekday as J;
    match d.weekday() {
        J::Monday => Weekday::Mon,
        J::Tuesday => Weekday::Tue,
        J::Wednesday => Weekday::Wed,
        J::Thursday => Weekday::Thu,
        J::Friday => Weekday::Fri,
        J::Saturday => Weekday::Sat,
        J::Sunday => Weekday::Sun,
    }
}

/// `HH:MM` (and `24:00` where allowed).
fn parse_hhmm(s: &str, allow_24: bool) -> Option<(i8, i8)> {
    let (h, m) = s.split_once(':')?;
    if h.len() != 2 || m.len() != 2 {
        return None;
    }
    let h: i8 = h.parse().ok()?;
    let m: i8 = m.parse().ok()?;
    if allow_24 && h == 24 && m == 0 {
        return Some((24, 0));
    }
    if (0..24).contains(&h) && (0..60).contains(&m) {
        Some((h, m))
    } else {
        None
    }
}

/// The instant of a local date and time: the first occurrence in a fold, the next valid instant in a gap.
fn resolve(tz: &TimeZone, day: Date, hm: (i8, i8)) -> Result<UnixMillis, ()> {
    let time = Time::new(hm.0, hm.1, 0, 0).map_err(|_| ())?;
    let dt = DateTime::from_parts(day, time);
    let ts = match tz.to_ambiguous_timestamp(dt).offset() {
        AmbiguousOffset::Unambiguous { offset } => offset.to_timestamp(dt).map_err(|_| ())?,
        AmbiguousOffset::Fold { before, .. } => before.to_timestamp(dt).map_err(|_| ())?,
        AmbiguousOffset::Gap { after, .. } => {
            // `dt` read with the later offset is an instant just before the gap; the gap's transition
            // is the next valid instant.
            let probe = after.to_timestamp(dt).map_err(|_| ())?;
            tz.following(probe)
                .next()
                .map(|t| t.timestamp())
                .ok_or(())?
        }
    };
    Ok(UnixMillis(ts.as_millisecond()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::policy::{BlockOrApproval, Selector};

    fn t(s: &str) -> UnixMillis {
        UnixMillis::parse_rfc3339(s).unwrap()
    }

    fn weekly(days: Vec<Weekday>, from: &str, to: &str, tz: &str) -> Freeze {
        Freeze {
            name: "w".into(),
            weekly: Some(Weekly {
                days,
                from: from.into(),
                to: to.into(),
                timezone: tz.into(),
            }),
            from: None,
            to: None,
            namespaces: Selector::all(),
            actions: Selector::all(),
            during: BlockOrApproval::Block,
        }
    }

    #[test]
    fn absolute_window_is_half_open() {
        let mut f = weekly(vec![], "00:00", "00:00", "UTC");
        f.weekly = None;
        f.from = Some(t("2026-11-27T00:00:00Z"));
        f.to = Some(t("2026-11-30T00:00:00Z"));
        let end = Some(t("2026-11-30T00:00:00Z"));
        assert_eq!(
            freeze_covers(&f, Some("shop"), "restart", t("2026-11-27T00:00:00Z")),
            Some(end)
        );
        assert_eq!(
            freeze_covers(&f, Some("shop"), "restart", t("2026-11-29T23:59:59Z")),
            Some(end)
        );
        assert_eq!(
            freeze_covers(&f, Some("shop"), "restart", t("2026-11-30T00:00:00Z")),
            None
        );
        assert_eq!(
            freeze_covers(&f, Some("shop"), "restart", t("2026-11-26T23:59:59Z")),
            None
        );
    }

    #[test]
    fn selectors_narrow_and_nodes_need_star() {
        let mut f = weekly(vec![Weekday::Tue], "00:00", "24:00", "UTC");
        let tue = t("2026-12-08T10:00:00Z");
        assert!(freeze_covers(&f, None, "cordon", tue).is_some());
        f.namespaces = Selector(vec!["shop".into()]);
        assert!(freeze_covers(&f, Some("shop"), "restart", tue).is_some());
        assert!(freeze_covers(&f, Some("other"), "restart", tue).is_none());
        assert!(freeze_covers(&f, None, "cordon", tue).is_none());
        f.actions = Selector(vec!["scale".into()]);
        assert!(freeze_covers(&f, Some("shop"), "restart", tue).is_none());
        assert!(freeze_covers(&f, Some("shop"), "scale", tue).is_some());
    }

    #[test]
    fn weekend_in_paris_with_back_to_back_days() {
        let f = weekly(
            vec![Weekday::Sat, Weekday::Sun],
            "00:00",
            "24:00",
            "Europe/Paris",
        );
        // Saturday 2026-12-12 10:00 UTC is 11:00 in Paris.
        let end = freeze_covers(&f, Some("shop"), "restart", t("2026-12-12T10:00:00Z"));
        // Ends at Monday 00:00 Paris = Sunday 23:00 UTC.
        assert_eq!(end, Some(Some(t("2026-12-13T23:00:00Z"))));
        // Friday 23:30 UTC is Saturday 00:30 Paris.
        assert!(freeze_covers(&f, Some("shop"), "restart", t("2026-12-11T23:30:00Z")).is_some());
        // Friday 22:30 UTC is Friday 23:30 Paris.
        assert!(freeze_covers(&f, Some("shop"), "restart", t("2026-12-11T22:30:00Z")).is_none());
    }

    #[test]
    fn overnight_window_belongs_to_its_start_day() {
        let f = weekly(vec![Weekday::Fri], "22:00", "06:00", "UTC");
        assert!(freeze_covers(&f, Some("s"), "restart", t("2026-12-11T23:00:00Z")).is_some());
        assert_eq!(
            freeze_covers(&f, Some("s"), "restart", t("2026-12-12T05:00:00Z")),
            Some(Some(t("2026-12-12T06:00:00Z")))
        );
        assert!(freeze_covers(&f, Some("s"), "restart", t("2026-12-12T07:00:00Z")).is_none());
        assert!(freeze_covers(&f, Some("s"), "restart", t("2026-12-11T05:00:00Z")).is_none());
    }

    #[test]
    fn dst_gap_starts_at_the_next_valid_instant() {
        // Paris skips 02:00-03:00 on 2026-03-29 (a Sunday); 03:00 CEST is 01:00 UTC.
        let f = weekly(vec![Weekday::Sun], "02:30", "04:00", "Europe/Paris");
        assert!(freeze_covers(&f, Some("s"), "restart", t("2026-03-29T00:59:00Z")).is_none());
        assert!(freeze_covers(&f, Some("s"), "restart", t("2026-03-29T01:00:00Z")).is_some());
    }

    #[test]
    fn unreadable_windows_cover_without_an_end() {
        let f = weekly(vec![Weekday::Mon], "00:00", "01:00", "Mars/Olympus");
        assert_eq!(
            freeze_covers(&f, Some("s"), "restart", t("2026-12-08T10:00:00Z")),
            Some(None)
        );
        let f = weekly(vec![Weekday::Mon], "25:00", "01:00", "UTC");
        assert_eq!(
            freeze_covers(&f, Some("s"), "restart", t("2026-12-08T10:00:00Z")),
            Some(None)
        );
        let mut f = weekly(vec![], "00:00", "01:00", "UTC");
        f.weekly = None;
        assert_eq!(
            freeze_covers(&f, Some("s"), "restart", t("2026-12-08T10:00:00Z")),
            Some(None)
        );
    }
}
