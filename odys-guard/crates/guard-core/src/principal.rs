//! Principals (API.md section 2). Requester principals (`agent:`, `sa:`) and operator principals
//! (`operator:`) are different classes and never coincide; `guard:compensation` is Guard itself.

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use std::fmt;

#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Principal {
    /// `agent:<name>`, a Guard agent token.
    Agent(String),
    /// `sa:<namespace>:<name>`, a Kubernetes ServiceAccount token (TokenReview).
    ServiceAccount { namespace: String, name: String },
    /// `operator:<name>`, an operator token on the admin listener.
    Operator(String),
    /// `guard:compensation`, the requester of a compensating action.
    Compensation,
}

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
#[error("not a principal: {0:?}")]
pub struct PrincipalError(pub String);

fn is_agent_name(s: &str) -> bool {
    // ^[a-z0-9][a-z0-9-]{0,62}$
    !s.is_empty()
        && s.len() <= 63
        && s.bytes()
            .next()
            .is_some_and(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
        && s.bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

impl Principal {
    pub fn parse(s: &str) -> Result<Self, PrincipalError> {
        let err = || PrincipalError(s.to_string());
        if let Some(n) = s.strip_prefix("agent:") {
            return if is_agent_name(n) {
                Ok(Principal::Agent(n.into()))
            } else {
                Err(err())
            };
        }
        if let Some(n) = s.strip_prefix("operator:") {
            return if is_agent_name(n) {
                Ok(Principal::Operator(n.into()))
            } else {
                Err(err())
            };
        }
        if let Some(rest) = s.strip_prefix("sa:") {
            let (ns, name) = rest.split_once(':').ok_or_else(err)?;
            let ns_ok = !ns.is_empty()
                && ns.len() <= 63
                && ns
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-');
            let name_ok = !name.is_empty()
                && name.len() <= 253
                && name.bytes().all(|b| {
                    b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-' || b == b'.'
                });
            return if ns_ok && name_ok {
                Ok(Principal::ServiceAccount {
                    namespace: ns.into(),
                    name: name.into(),
                })
            } else {
                Err(err())
            };
        }
        if s == "guard:compensation" {
            return Ok(Principal::Compensation);
        }
        Err(err())
    }

    /// An agent or ServiceAccount principal: may submit actions, may never decide one.
    pub fn is_requester(&self) -> bool {
        matches!(self, Principal::Agent(_) | Principal::ServiceAccount { .. })
    }
    pub fn is_operator(&self) -> bool {
        matches!(self, Principal::Operator(_))
    }
}

impl fmt::Display for Principal {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Principal::Agent(n) => write!(f, "agent:{n}"),
            Principal::ServiceAccount { namespace, name } => write!(f, "sa:{namespace}:{name}"),
            Principal::Operator(n) => write!(f, "operator:{n}"),
            Principal::Compensation => f.write_str("guard:compensation"),
        }
    }
}

impl Serialize for Principal {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.to_string())
    }
}

impl<'de> Deserialize<'de> for Principal {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        Principal::parse(&s).map_err(serde::de::Error::custom)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_and_classes() {
        let a = Principal::parse("agent:claude-code").unwrap();
        assert!(a.is_requester() && !a.is_operator());
        assert_eq!(a.to_string(), "agent:claude-code");
        let o = Principal::parse("operator:alice").unwrap();
        assert!(o.is_operator() && !o.is_requester());
        let sa = Principal::parse("sa:ops:odys-brain").unwrap();
        assert_eq!(sa.to_string(), "sa:ops:odys-brain");
        for bad in [
            "agent:",
            "agent:Claude",
            "agent:a b",
            "operator:x_y",
            "root",
            "sa:ns",
            "agent:-x ",
        ] {
            assert!(Principal::parse(bad).is_err(), "{bad}");
        }
    }
}
