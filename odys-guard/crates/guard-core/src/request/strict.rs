//! Strict JSON parsing (API.md sections 2 and 16): UTF-8 only, a bounded body and nesting depth, no
//! duplicate object keys at any depth, no non-finite numbers, an object at the top level.

use super::{FieldProblem, RequestError, limits};
use serde::de::{self, DeserializeSeed, MapAccess, SeqAccess, Visitor};
use serde_json::{Map, Number, Value};
use std::fmt;

/// `seg` escaped for a JSON Pointer (RFC 6901).
pub(crate) fn pointer_seg(seg: &str) -> String {
    seg.replace('~', "~0").replace('/', "~1")
}

/// `parent` + `/` + escaped `seg`.
pub(crate) fn child(parent: &str, seg: &str) -> String {
    format!("{parent}/{}", pointer_seg(seg))
}

/// The pointer of a member whose name is the agent's own text, for a problem that is recorded: the
/// name goes through the redactor first (as a whole, before it is cut or escaped, or a credential in
/// it would no longer be recognised), and a long one is cut, so that a problem stays small whatever
/// the request holds.
pub(crate) fn agent_member(parent: &str, name: &str) -> String {
    const MAX_NAME_BYTES: usize = 64;
    let (name, _) = guard_audit::redact::redact_str(name);
    if name.len() <= MAX_NAME_BYTES {
        return child(parent, &name);
    }
    let mut cut = MAX_NAME_BYTES;
    while !name.is_char_boundary(cut) {
        cut -= 1;
    }
    child(parent, &format!("{}...", &name[..cut]))
}

pub(crate) fn parse(body: &[u8]) -> Result<Value, RequestError> {
    if body.len() > limits::BODY_BYTES {
        return Err(RequestError::InvalidJson(format!(
            "the body is larger than {} bytes",
            limits::BODY_BYTES
        )));
    }
    let text = std::str::from_utf8(body)
        .map_err(|_| RequestError::InvalidJson("the body is not UTF-8".into()))?;
    let mut de = serde_json::Deserializer::from_str(text);
    let value = Seed {
        path: String::new(),
        depth: 0,
    }
    .deserialize(&mut de)
    .map_err(|e| RequestError::InvalidJson(e.to_string()))?;
    de.end()
        .map_err(|e| RequestError::InvalidJson(e.to_string()))?;
    if !value.is_object() {
        return Err(RequestError::InvalidJson(
            "the body must be a JSON object".into(),
        ));
    }
    let mut problems = Vec::new();
    string_limits(&value, "", &mut problems);
    if problems.is_empty() {
        Ok(value)
    } else {
        Err(RequestError::Invalid(problems))
    }
}

/// Every string and object key longer than [`limits::STRING_BYTES`], anywhere in `v`.
pub(crate) fn string_limits(v: &Value, path: &str, out: &mut Vec<FieldProblem>) {
    let too_long = |s: &str| s.len() > limits::STRING_BYTES;
    let problem = || format!("longer than {} bytes", limits::STRING_BYTES);
    match v {
        Value::String(s) if too_long(s) => out.push(FieldProblem::new(path, problem())),
        Value::Array(a) => {
            for (i, x) in a.iter().enumerate() {
                string_limits(x, &format!("{path}/{i}"), out);
            }
        }
        Value::Object(m) => {
            for (k, x) in m {
                let p = child(path, k);
                if too_long(k) {
                    out.push(FieldProblem::new(&p, format!("key {}", problem())));
                }
                string_limits(x, &p, out);
            }
        }
        _ => {}
    }
}

/// Builds a [`Value`] like serde_json does, refusing duplicate keys and nesting past the limit.
struct Seed {
    path: String,
    depth: usize,
}

impl<'de> DeserializeSeed<'de> for Seed {
    type Value = Value;
    fn deserialize<D: de::Deserializer<'de>>(self, d: D) -> Result<Value, D::Error> {
        d.deserialize_any(self)
    }
}

impl Seed {
    fn nested<E: de::Error>(&self) -> Result<usize, E> {
        let depth = self.depth + 1;
        if depth > limits::MAX_DEPTH {
            Err(E::custom(format!(
                "nesting deeper than {} levels at {}",
                limits::MAX_DEPTH,
                display_path(&self.path)
            )))
        } else {
            Ok(depth)
        }
    }
}

fn display_path(p: &str) -> &str {
    if p.is_empty() { "/" } else { p }
}

impl<'de> Visitor<'de> for Seed {
    type Value = Value;

    fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("a JSON value")
    }
    fn visit_bool<E>(self, b: bool) -> Result<Value, E> {
        Ok(Value::Bool(b))
    }
    fn visit_i64<E>(self, n: i64) -> Result<Value, E> {
        Ok(Value::Number(n.into()))
    }
    fn visit_u64<E>(self, n: u64) -> Result<Value, E> {
        Ok(Value::Number(n.into()))
    }
    fn visit_f64<E: de::Error>(self, f: f64) -> Result<Value, E> {
        Number::from_f64(f)
            .map(Value::Number)
            .ok_or_else(|| E::custom(format!("non-finite number at {}", display_path(&self.path))))
    }
    fn visit_str<E>(self, s: &str) -> Result<Value, E> {
        Ok(Value::String(s.to_owned()))
    }
    fn visit_string<E>(self, s: String) -> Result<Value, E> {
        Ok(Value::String(s))
    }
    fn visit_unit<E>(self) -> Result<Value, E> {
        Ok(Value::Null)
    }
    fn visit_none<E>(self) -> Result<Value, E> {
        Ok(Value::Null)
    }

    fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Value, A::Error> {
        let depth = self.nested()?;
        let mut out = Vec::new();
        loop {
            let seed = Seed {
                path: format!("{}/{}", self.path, out.len()),
                depth,
            };
            match seq.next_element_seed(seed)? {
                Some(v) => out.push(v),
                None => break,
            }
        }
        Ok(Value::Array(out))
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Value, A::Error> {
        let depth = self.nested()?;
        let mut out = Map::new();
        while let Some(key) = map.next_key::<String>()? {
            let path = child(&self.path, &key);
            if out.contains_key(&key) {
                return Err(de::Error::custom(format!("duplicate key at {path}")));
            }
            let value = map.next_value_seed(Seed { path, depth })?;
            out.insert(key, value);
        }
        Ok(Value::Object(out))
    }
}
