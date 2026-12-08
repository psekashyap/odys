//! The hash chain: computing a record's hash and sealing a body into a record.

use crate::canonical::CanonicalError;
use crate::record::{RECORD_VERSION, Record, RecordBody};

/// `sha256:` of the canonical JSON of `record` without its `hash` field.
pub fn record_hash(record: &Record) -> Result<String, CanonicalError> {
    let mut value =
        serde_json::to_value(record).map_err(|e| CanonicalError::Serialize(e.to_string()))?;
    if let serde_json::Value::Object(map) = &mut value {
        map.remove("hash");
    }
    let text = crate::canonical::to_canonical_string(&value)?;
    Ok(crate::sha256_tagged(text.as_bytes()))
}

/// Turn a body into the next record after `prev` (`None` for the first record of a new log).
pub fn seal(body: RecordBody, prev: Option<&Record>) -> Result<Record, CanonicalError> {
    let (seq, prev_hash) = match prev {
        Some(p) => (p.seq + 1, p.hash.clone()),
        None => (0, crate::ZERO_HASH.to_string()),
    };
    let mut r = Record {
        v: RECORD_VERSION,
        seq,
        ts: body.ts,
        ty: body.ty,
        action_id: body.action_id,
        policy_sha256: body.policy_sha256,
        redacted: body.redacted,
        data: body.data,
        prev: prev_hash,
        hash: String::new(),
    };
    r.hash = record_hash(&r)?;
    Ok(r)
}

/// The canonical line for a record (no trailing newline).
pub fn record_line(record: &Record) -> Result<String, CanonicalError> {
    crate::canonical::to_canonical(record)
}

#[cfg(test)]
mod tests {
    #![allow(clippy::unwrap_used)]
    use super::*;
    use crate::record::RecordType;
    use crate::time::UnixMillis;
    use serde_json::json;

    fn genesis() -> RecordBody {
        RecordBody::new(
            RecordType::Genesis,
            UnixMillis(1_765_188_908_412),
            json!({"chain_id": "c", "cluster_uid": "u", "guard_version": "0.1.0"}),
        )
    }

    #[test]
    fn hash_is_sha256_of_canonical_record_without_hash() {
        let r = seal(genesis(), None).unwrap();
        let expected_text = format!(
            "{{\"data\":{{\"chain_id\":\"c\",\"cluster_uid\":\"u\",\"guard_version\":\"0.1.0\"}},\"prev\":\"{}\",\"seq\":0,\"ts\":\"2025-12-08T10:15:08.412Z\",\"type\":\"genesis\",\"v\":1}}",
            crate::ZERO_HASH
        );
        assert_eq!(r.hash, crate::sha256_tagged(expected_text.as_bytes()));
        assert_eq!(record_hash(&r).unwrap(), r.hash);
        // The stored hash itself does not enter the hash.
        let mut other = r.clone();
        other.hash = "sha256:ffff".into();
        assert_eq!(record_hash(&other).unwrap(), r.hash);
    }

    #[test]
    fn every_field_enters_the_hash() {
        let r = seal(genesis().with_action("act_1").with_policy("sha256:p"), None).unwrap();
        let base = record_hash(&r).unwrap();
        let mut variants = Vec::new();
        let mut x = r.clone();
        x.v = 2;
        variants.push(x);
        let mut x = r.clone();
        x.seq = 1;
        variants.push(x);
        let mut x = r.clone();
        x.ts = UnixMillis(r.ts.0 + 1);
        variants.push(x);
        let mut x = r.clone();
        x.ty = RecordType::Startup;
        variants.push(x);
        let mut x = r.clone();
        x.action_id = None;
        variants.push(x);
        let mut x = r.clone();
        x.policy_sha256 = Some("sha256:q".into());
        variants.push(x);
        let mut x = r.clone();
        x.redacted = true;
        variants.push(x);
        let mut x = r.clone();
        x.data = json!({});
        variants.push(x);
        let mut x = r.clone();
        x.prev = "sha256:1".into();
        variants.push(x);
        for v in variants {
            assert_ne!(record_hash(&v).unwrap(), base, "{v:?}");
        }
    }

    #[test]
    fn seal_links_records() {
        let g = seal(genesis(), None).unwrap();
        assert_eq!(g.seq, 0);
        assert_eq!(g.prev, crate::ZERO_HASH);
        let s = seal(
            RecordBody::new(RecordType::Startup, UnixMillis(g.ts.0 + 5), json!({})),
            Some(&g),
        )
        .unwrap();
        assert_eq!(s.seq, 1);
        assert_eq!(s.prev, g.hash);
        assert_eq!(record_hash(&s).unwrap(), s.hash);
    }

    #[test]
    fn floats_in_data_cannot_be_sealed() {
        let body = RecordBody::new(RecordType::Read, UnixMillis(0), json!({"x": 0.5}));
        assert!(matches!(seal(body, None), Err(CanonicalError::Float(_))));
    }

    #[test]
    fn record_line_is_canonical_and_parses_back() {
        let r = seal(genesis(), None).unwrap();
        let line = record_line(&r).unwrap();
        assert!(!line.contains('\n'));
        let back: Record = serde_json::from_str(&line).unwrap();
        assert_eq!(back, r);
        assert_eq!(record_line(&back).unwrap(), line);
    }
}
