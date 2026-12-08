//! Integer time. The kernel never uses floating point or the system clock: the shell passes `now` as
//! milliseconds since the Unix epoch, and durations are whole milliseconds.

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use std::fmt;

/// Milliseconds since the Unix epoch, UTC. Serialised as RFC 3339 with millisecond precision and `Z`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Default)]
pub struct UnixMillis(pub i64);

/// A duration in whole milliseconds. Serialised as an integer and a unit (`30s`, `10m`, `2h`, `1d`, `250ms`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Default)]
pub struct Dur(pub i64);

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum TimeError {
    #[error("not an RFC 3339 timestamp: {0}")]
    Timestamp(String),
    #[error("not a duration (an integer and one of ms, s, m, h, d): {0}")]
    Duration(String),
}

impl UnixMillis {
    pub const fn from_secs(s: i64) -> Self {
        UnixMillis(s * 1000)
    }
    pub fn saturating_add(self, d: Dur) -> Self {
        UnixMillis(self.0.saturating_add(d.0))
    }
    pub fn saturating_sub(self, d: Dur) -> Self {
        UnixMillis(self.0.saturating_sub(d.0))
    }
    /// `self - earlier`, never negative.
    pub fn since(self, earlier: UnixMillis) -> Dur {
        Dur((self.0 - earlier.0).max(0))
    }
    /// Parse RFC 3339 (any offset; fractional seconds truncated to milliseconds).
    pub fn parse_rfc3339(s: &str) -> Result<Self, TimeError> {
        let ts: jiff::Timestamp = s.parse().map_err(|_| TimeError::Timestamp(s.to_string()))?;
        Ok(UnixMillis(ts.as_millisecond()))
    }
    /// `2026-12-08T10:15:08.412Z`.
    pub fn to_rfc3339(self) -> String {
        match jiff::Timestamp::from_millisecond(self.0) {
            Ok(ts) => ts.strftime("%Y-%m-%dT%H:%M:%S%.3fZ").to_string(),
            Err(_) => "invalid-timestamp".to_string(),
        }
    }
    /// `2026-12-08T10:15:08Z` (whole seconds), the form API.md uses in action resources.
    pub fn to_rfc3339_secs(self) -> String {
        match jiff::Timestamp::from_millisecond(self.0) {
            Ok(ts) => ts.strftime("%Y-%m-%dT%H:%M:%SZ").to_string(),
            Err(_) => "invalid-timestamp".to_string(),
        }
    }
}

impl fmt::Display for UnixMillis {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.to_rfc3339())
    }
}

impl Serialize for UnixMillis {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.to_rfc3339())
    }
}

impl<'de> Deserialize<'de> for UnixMillis {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        UnixMillis::parse_rfc3339(&s).map_err(serde::de::Error::custom)
    }
}

impl Dur {
    pub const ZERO: Dur = Dur(0);
    pub const fn secs(s: i64) -> Self {
        Dur(s * 1000)
    }
    pub const fn mins(m: i64) -> Self {
        Dur(m * 60_000)
    }
    pub const fn hours(h: i64) -> Self {
        Dur(h * 3_600_000)
    }
    pub fn as_secs_ceil(self) -> i64 {
        (self.0 + 999).div_euclid(1000)
    }
    /// Parse `<integer><unit>` with unit `ms`, `s`, `m`, `h` or `d`. No sign, no spaces, no fractions.
    pub fn parse(s: &str) -> Result<Self, TimeError> {
        let err = || TimeError::Duration(s.to_string());
        let split = s.find(|c: char| !c.is_ascii_digit()).ok_or_else(err)?;
        let (num, unit) = s.split_at(split);
        if num.is_empty() || num.len() > 12 {
            return Err(err());
        }
        let n: i64 = num.parse().map_err(|_| err())?;
        let mult = match unit {
            "ms" => 1,
            "s" => 1000,
            "m" => 60_000,
            "h" => 3_600_000,
            "d" => 86_400_000,
            _ => return Err(err()),
        };
        n.checked_mul(mult).map(Dur).ok_or_else(err)
    }
    /// The shortest exact form: `90s` stays `90s`, `120000ms` becomes `2m`.
    pub fn to_human(self) -> String {
        let ms = self.0;
        for (unit, m) in [
            ("d", 86_400_000),
            ("h", 3_600_000),
            ("m", 60_000),
            ("s", 1000),
        ] {
            if ms != 0 && ms % m == 0 {
                return format!("{}{}", ms / m, unit);
            }
        }
        if ms == 0 {
            "0s".to_string()
        } else {
            format!("{ms}ms")
        }
    }
}

impl fmt::Display for Dur {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.to_human())
    }
}

impl Serialize for Dur {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.to_human())
    }
}

impl<'de> Deserialize<'de> for Dur {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        Dur::parse(&s).map_err(serde::de::Error::custom)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rfc3339_round_trip() {
        let t = UnixMillis::parse_rfc3339("2026-12-08T10:15:08.412Z").unwrap();
        assert_eq!(t.to_rfc3339(), "2026-12-08T10:15:08.412Z");
        assert_eq!(t.to_rfc3339_secs(), "2026-12-08T10:15:08Z");
        let off = UnixMillis::parse_rfc3339("2026-12-08T11:15:08.412+01:00").unwrap();
        assert_eq!(off, t);
    }

    #[test]
    fn durations() {
        assert_eq!(Dur::parse("30s").unwrap(), Dur::secs(30));
        assert_eq!(Dur::parse("10m").unwrap(), Dur::mins(10));
        assert_eq!(Dur::parse("1d").unwrap(), Dur::hours(24));
        assert!(Dur::parse("1.5h").is_err());
        assert!(Dur::parse("-1s").is_err());
        assert!(Dur::parse("10").is_err());
        assert!(Dur::parse("m").is_err());
        assert_eq!(Dur::mins(2).to_human(), "2m");
        assert_eq!(Dur(1500).to_human(), "1500ms");
    }
}
