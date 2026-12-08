//! Variables in case strings.
//!
//! | form | value |
//! |---|---|
//! | `${ns}` | the test namespace (`GUARD_E2E_NAMESPACE`) |
//! | `${guard_ns}` | Guard's own namespace (`GUARD_NAMESPACE`, default `odys-guard`) |
//! | `${guard_sa}` | Guard's ServiceAccount (`GUARD_SERVICE_ACCOUNT`, default `odys-guard`) |
//! | `${agent}`, `${agent2}` | the principals of the two agent tokens, read from `GET /v1/version` |
//! | `${now}` | the current time, RFC 3339 in whole seconds |
//! | `${uniq}` | a value unique to this case run (and to each repetition of a step) |
//! | `${fixtures}` | the fixtures directory (`GUARD_E2E_FIXTURES`) |
//! | `${<saved>.<field>}` | a top-level string or number field of an action resource kept with `save` |
//! | `${pod:<deployment>}` | the name of a pod of that Deployment (label `app=<deployment>`) |
//! | `${repeat:<n>:<text>}` | `text` repeated `n` times (at most 1,000,000 characters in all) |
//!
//! An unknown variable is an error: a case never runs with a placeholder left in it.

use std::collections::BTreeMap;

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum VarError {
    #[error("unknown variable ${{{0}}}")]
    Unknown(String),
    #[error("unterminated variable in {0:?}")]
    Unterminated(String),
    #[error("bad repeat {0:?}")]
    BadRepeat(String),
}

/// The values a case can refer to.
#[derive(Debug, Clone, Default)]
pub struct Vars {
    pub scalars: BTreeMap<String, String>,
    pub saved: BTreeMap<String, serde_json::Value>,
    /// `pod:<deployment>` resolved by the runner before substitution.
    pub pods: BTreeMap<String, String>,
}

const MAX_REPEAT: usize = 1_000_000;

impl Vars {
    fn lookup(&self, name: &str) -> Result<String, VarError> {
        if let Some(rest) = name.strip_prefix("repeat:") {
            let (n, text) = rest
                .split_once(':')
                .ok_or_else(|| VarError::BadRepeat(name.to_string()))?;
            let n: usize = n
                .parse()
                .map_err(|_| VarError::BadRepeat(name.to_string()))?;
            if text.is_empty() || n.saturating_mul(text.len()) > MAX_REPEAT {
                return Err(VarError::BadRepeat(name.to_string()));
            }
            return Ok(text.repeat(n));
        }
        if let Some(dep) = name.strip_prefix("pod:") {
            return self
                .pods
                .get(dep)
                .cloned()
                .ok_or_else(|| VarError::Unknown(name.to_string()));
        }
        if let Some(v) = self.scalars.get(name) {
            return Ok(v.clone());
        }
        if let Some((obj, field)) = name.split_once('.')
            && let Some(v) = self.saved.get(obj).and_then(|o| o.get(field))
        {
            return match v {
                serde_json::Value::String(s) => Ok(s.clone()),
                serde_json::Value::Number(n) => Ok(n.to_string()),
                _ => Err(VarError::Unknown(name.to_string())),
            };
        }
        Err(VarError::Unknown(name.to_string()))
    }

    /// Replace every `${...}` in `s`.
    pub fn subst(&self, s: &str) -> Result<String, VarError> {
        let mut out = String::with_capacity(s.len());
        let mut rest = s;
        while let Some(start) = rest.find("${") {
            out.push_str(&rest[..start]);
            let after = &rest[start + 2..];
            let end = after
                .find('}')
                .ok_or_else(|| VarError::Unterminated(s.chars().take(80).collect()))?;
            out.push_str(&self.lookup(&after[..end])?);
            rest = &after[end + 1..];
        }
        out.push_str(rest);
        Ok(out)
    }

    /// Replace variables in every string of a JSON value (object keys are left as written).
    pub fn subst_json(&self, v: &serde_json::Value) -> Result<serde_json::Value, VarError> {
        use serde_json::Value;
        Ok(match v {
            Value::String(s) => Value::String(self.subst(s)?),
            Value::Array(a) => Value::Array(
                a.iter()
                    .map(|x| self.subst_json(x))
                    .collect::<Result<Vec<_>, _>>()?,
            ),
            Value::Object(o) => {
                let mut m = serde_json::Map::new();
                for (k, x) in o {
                    m.insert(k.clone(), self.subst_json(x)?);
                }
                Value::Object(m)
            }
            other => other.clone(),
        })
    }
}

/// The deployments named by `${pod:<deployment>}` in `s`.
pub fn pod_refs(s: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut rest = s;
    while let Some(start) = rest.find("${pod:") {
        let after = &rest[start + 6..];
        match after.find('}') {
            Some(end) => {
                out.push(after[..end].to_string());
                rest = &after[end + 1..];
            }
            None => break,
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn vars() -> Vars {
        let mut v = Vars::default();
        v.scalars.insert("ns".into(), "guard-e2e".into());
        v.saved.insert(
            "a".into(),
            json!({"id": "act_1", "audit_ref": {"seq": 3}, "n": 7}),
        );
        v.pods.insert("web".into(), "web-abc".into());
        v
    }

    #[test]
    fn substitutes_scalars_saved_fields_and_pods() {
        let v = vars();
        assert_eq!(
            v.subst("ns=${ns} id=${a.id} n=${a.n}").as_deref(),
            Ok("ns=guard-e2e id=act_1 n=7")
        );
        assert_eq!(v.subst("${pod:web}").as_deref(), Ok("web-abc"));
        assert_eq!(v.subst("plain $ text {}").as_deref(), Ok("plain $ text {}"));
    }

    #[test]
    fn unknown_and_unterminated_are_errors() {
        let v = vars();
        assert_eq!(v.subst("${nope}"), Err(VarError::Unknown("nope".into())));
        assert_eq!(
            v.subst("${a.audit_ref}"),
            Err(VarError::Unknown("a.audit_ref".into()))
        );
        assert_eq!(
            v.subst("${pod:db}"),
            Err(VarError::Unknown("pod:db".into()))
        );
        assert!(matches!(v.subst("x ${ns"), Err(VarError::Unterminated(_))));
    }

    #[test]
    fn repeat_builds_long_strings_within_a_cap() {
        let v = vars();
        assert_eq!(v.subst("${repeat:3:ab}").as_deref(), Ok("ababab"));
        assert_eq!(v.subst("${repeat:3000:A}").map(|s| s.len()), Ok(3000));
        assert!(v.subst("${repeat:2000000:A}").is_err());
        assert!(v.subst("${repeat:x:A}").is_err());
    }

    #[test]
    fn substitutes_inside_json_values() {
        let v = vars();
        let out = v
            .subst_json(&json!({"target": {"namespace": "${ns}"}, "list": ["${a.id}", 1, true]}))
            .expect("subst");
        assert_eq!(
            out,
            json!({"target": {"namespace": "guard-e2e"}, "list": ["act_1", 1, true]})
        );
    }

    #[test]
    fn finds_pod_references() {
        assert_eq!(
            pod_refs("exec ${pod:web} and ${pod:rt-web}"),
            vec!["web", "rt-web"]
        );
        assert!(pod_refs("${ns}").is_empty());
    }
}
