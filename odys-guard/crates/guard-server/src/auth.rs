//! Authentication (API.md section 2): Guard tokens (`ogd_agent_…`, `ogd_op_…`; only their SHA-256 is
//! stored), ServiceAccount tokens through TokenReview, class separation per listener, the failed
//! authentication limit per source address and the request rate limit per principal.
//!
//! Tokens files: one principal per line, `<principal> sha256:<hex>`; `#` starts a comment.
//!
//! Class separation is checked three ways (SECURITY.md section 4): by prefix (an `ogd_op_` bearer on the
//! agent listener and an `ogd_agent_` bearer on the admin listener are refused before any lookup), by
//! the table a token is looked up in (the agents file holds only `agent:` principals, the operators file
//! only `operator:` principals), and by a final check of the principal's class per listener.

use crate::api::ApiError;
use async_trait::async_trait;
use guard_core::principal::Principal;
use http::HeaderMap;
use rand::RngCore;
use sha2::{Digest, Sha256};
use std::collections::HashMap;
use std::hash::Hash;
use std::net::IpAddr;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

/// Prefix of every Guard token.
pub const GUARD_PREFIX: &str = "ogd_";
/// Prefix of an agent token.
pub const AGENT_PREFIX: &str = "ogd_agent_";
/// Prefix of an operator token.
pub const OPERATOR_PREFIX: &str = "ogd_op_";
/// Request rate per principal (API.md section 2).
pub const REQUESTS_PER_MINUTE: u32 = 60;
/// Failed authentications per source address (API.md section 2).
pub const FAILED_AUTH_PER_MINUTE: u32 = 30;
/// The longest bearer accepted at all (a projected ServiceAccount token is a JWT of a few KiB).
pub const MAX_BEARER_BYTES: usize = 8 * 1024;
/// Prefix of a Kubernetes ServiceAccount username.
const SA_USER_PREFIX: &str = "system:serviceaccount:";
/// Limiter keys kept before stale ones are pruned; past it new keys are refused (fail closed).
const MAX_LIMITER_KEYS: usize = 16_384;

const BASE32: &[u8; 32] = b"abcdefghijklmnopqrstuvwxyz234567";

/// RFC 4648 base32, lower case, no padding.
fn base32(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len().div_ceil(5) * 8);
    let mut buf: u32 = 0;
    let mut bits = 0u32;
    for &b in bytes {
        buf = (buf << 8) | u32::from(b);
        bits += 8;
        while bits >= 5 {
            bits -= 5;
            out.push(char::from(BASE32[((buf >> bits) & 31) as usize]));
        }
        buf &= (1 << bits) - 1;
    }
    if bits > 0 {
        out.push(char::from(BASE32[((buf << (5 - bits)) & 31) as usize]));
    }
    out
}

/// 256 random bits, base32 (tokens, one-time codes, page sessions).
pub fn random_secret() -> String {
    let mut bytes = [0u8; 32];
    rand::rng().fill_bytes(&mut bytes);
    base32(&bytes)
}

/// Generate a new token of a class (`agent` or `op`): `ogd_<class>_` and 256 random bits, base32.
pub fn new_token(class: &str) -> String {
    format!("{GUARD_PREFIX}{class}_{}", random_secret())
}

/// A new token for a principal: `ogd_agent_…` for `agent:`, `ogd_op_…` for `operator:`. `None` for a
/// principal that has no Guard token (`sa:`, `guard:compensation`).
pub fn new_token_for(principal: &Principal) -> Option<String> {
    match principal {
        Principal::Agent(_) => Some(new_token("agent")),
        Principal::Operator(_) => Some(new_token("op")),
        _ => None,
    }
}

/// `sha256:<hex>` of a token, the form stored in the tokens files.
pub fn token_hash(token: &str) -> String {
    format!("sha256:{}", hex::encode(Sha256::digest(token.as_bytes())))
}

/// The line for the tokens file.
pub fn token_line(principal: &Principal, token: &str) -> String {
    format!("{principal} {}", token_hash(token))
}

/// Compare two byte strings in time that depends only on their length.
pub fn ct_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let diff = a
        .iter()
        .zip(b)
        .fold(0u8, |acc, (x, y)| acc | std::hint::black_box(x ^ y));
    std::hint::black_box(diff) == 0
}

/// Which tokens file a table was read from.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum TokenClass {
    Agent,
    Operator,
}

impl TokenClass {
    fn admits(self, p: &Principal) -> bool {
        match self {
            TokenClass::Agent => matches!(p, Principal::Agent(_)),
            TokenClass::Operator => matches!(p, Principal::Operator(_)),
        }
    }
}

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum AuthError {
    #[error("cannot read tokens file {0}: {1}")]
    Io(PathBuf, String),
    #[error("tokens file line {line}: {problem}")]
    Invalid { line: usize, problem: String },
    #[error("auth.serviceaccount.enabled is set but no TokenReview client is available")]
    NoTokenReviewer,
}

/// The principals of one tokens file with the SHA-256 of each token.
#[derive(Clone, Debug, Default)]
pub struct TokenTable {
    entries: Vec<(Principal, [u8; 32])>,
}

impl TokenTable {
    /// Parse a tokens file. Any malformed line, a principal of the wrong class or a repeated hash makes
    /// the whole file invalid (fail closed: `guard serve` exits).
    pub fn parse(text: &str, class: TokenClass) -> Result<Self, AuthError> {
        let mut entries: Vec<(Principal, [u8; 32])> = Vec::new();
        for (i, raw) in text.lines().enumerate() {
            let line_no = i + 1;
            let invalid = |problem: &str| AuthError::Invalid {
                line: line_no,
                problem: problem.to_string(),
            };
            let line = raw.split('#').next().unwrap_or_default().trim();
            if line.is_empty() {
                continue;
            }
            let fields: Vec<&str> = line.split_whitespace().collect();
            let [principal, hash] = fields.as_slice() else {
                return Err(invalid("expected `<principal> sha256:<hex>`"));
            };
            let principal = Principal::parse(principal).map_err(|_| invalid("not a principal"))?;
            if !class.admits(&principal) {
                return Err(invalid(match class {
                    TokenClass::Agent => "the agents file holds only agent: principals",
                    TokenClass::Operator => "the operators file holds only operator: principals",
                }));
            }
            let hex_part = hash
                .strip_prefix("sha256:")
                .ok_or_else(|| invalid("the hash must start with sha256:"))?;
            if hex_part.len() != 64
                || !hex_part
                    .bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
            {
                return Err(invalid("the hash must be 64 lowercase hex digits"));
            }
            let mut digest = [0u8; 32];
            hex::decode_to_slice(hex_part, &mut digest)
                .map_err(|_| invalid("the hash is not hex"))?;
            if entries.iter().any(|(_, d)| *d == digest) {
                return Err(invalid("the same token hash appears twice"));
            }
            entries.push((principal, digest));
        }
        Ok(TokenTable { entries })
    }

    pub fn load(path: &Path, class: TokenClass) -> Result<Self, AuthError> {
        let text = std::fs::read_to_string(path)
            .map_err(|e| AuthError::Io(path.to_path_buf(), e.to_string()))?;
        TokenTable::parse(&text, class)
    }

    /// A table from principals and their tokens (tests, tools).
    pub fn from_tokens<'a>(items: impl IntoIterator<Item = (Principal, &'a str)>) -> Self {
        TokenTable {
            entries: items
                .into_iter()
                .map(|(p, t)| (p, Sha256::digest(t.as_bytes()).into()))
                .collect(),
        }
    }

    pub fn len(&self) -> usize {
        self.entries.len()
    }

    pub fn is_empty(&self) -> bool {
        self.entries.is_empty()
    }

    /// The principal a token belongs to. Every entry is compared, each in constant time.
    pub fn lookup(&self, token: &str) -> Option<Principal> {
        let digest: [u8; 32] = Sha256::digest(token.as_bytes()).into();
        let mut found: Option<&Principal> = None;
        for (p, d) in &self.entries {
            let eq = ct_eq(d, &digest);
            if eq && found.is_none() {
                found = Some(p);
            }
        }
        found.cloned()
    }
}

/// What the API server answered to a TokenReview.
#[derive(Clone, Debug, PartialEq, Eq, Default)]
pub struct TokenReviewStatus {
    pub authenticated: bool,
    pub username: Option<String>,
    pub audiences: Vec<String>,
}

/// The TokenReview call, behind a trait so authentication is testable without a cluster. An
/// implementation sends `authentication.k8s.io/v1` TokenReview with `spec.token` and
/// `spec.audiences: [audience]` and returns the status.
#[async_trait]
pub trait TokenReviewer: Send + Sync {
    async fn review(&self, token: &str, audience: &str) -> Result<TokenReviewStatus, String>;
}

/// The principal a TokenReview status proves, or `None` (401).
pub fn principal_from_review(status: &TokenReviewStatus, audience: &str) -> Option<Principal> {
    if !status.authenticated || !status.audiences.iter().any(|a| a == audience) {
        return None;
    }
    let rest = status.username.as_deref()?.strip_prefix(SA_USER_PREFIX)?;
    let (ns, name) = rest.split_once(':')?;
    match Principal::parse(&format!("sa:{ns}:{name}")) {
        Ok(p @ Principal::ServiceAccount { .. }) => Some(p),
        _ => None,
    }
}

/// A fixed-window counter per key.
pub struct WindowLimiter<K> {
    limit: u32,
    window: Duration,
    inner: Mutex<HashMap<K, (Instant, u32)>>,
}

impl<K: Eq + Hash + Clone> WindowLimiter<K> {
    pub fn new(limit: u32, window: Duration) -> Self {
        WindowLimiter {
            limit,
            window,
            inner: Mutex::new(HashMap::new()),
        }
    }

    fn retry_after(&self, start: Instant, now: Instant) -> u64 {
        let left = self
            .window
            .saturating_sub(now.saturating_duration_since(start));
        (left.as_secs() + u64::from(left.subsec_nanos() > 0)).max(1)
    }

    /// `Err(retry_after_seconds)` when `key` has used its limit in the current window.
    pub fn check(&self, key: &K) -> Result<(), u64> {
        let now = Instant::now();
        let map = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        match map.get(key) {
            Some((start, n))
                if now.saturating_duration_since(*start) < self.window && *n >= self.limit =>
            {
                Err(self.retry_after(*start, now))
            }
            _ => Ok(()),
        }
    }

    /// Count one event for `key`; `Err(retry_after_seconds)` when it is over the limit.
    pub fn hit(&self, key: &K) -> Result<(), u64> {
        let now = Instant::now();
        let mut map = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        if !map.contains_key(key) && map.len() >= MAX_LIMITER_KEYS {
            let window = self.window;
            map.retain(|_, (start, _)| now.saturating_duration_since(*start) < window);
            if map.len() >= MAX_LIMITER_KEYS {
                return Err(window.as_secs().max(1));
            }
        }
        let entry = map.entry(key.clone()).or_insert((now, 0));
        if now.saturating_duration_since(entry.0) >= self.window {
            *entry = (now, 0);
        }
        if entry.1 >= self.limit {
            return Err(self.retry_after(entry.0, now));
        }
        entry.1 += 1;
        Ok(())
    }
}

/// Which listener a request arrived on.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Listener {
    /// The agent listener: requester principals only (`agent:`, `sa:`).
    Agent,
    /// The admin listener: operator principals only.
    Admin,
}

impl Listener {
    pub fn as_str(self) -> &'static str {
        match self {
            Listener::Agent => "agent",
            Listener::Admin => "admin",
        }
    }
}

struct ServiceAccountAuth {
    reviewer: Arc<dyn TokenReviewer>,
    audience: String,
}

/// Authentication for both listeners. Each listener has its own failed-authentication counter, so a
/// flood on the agent listener cannot lock operators out of the admin listener.
pub struct Authenticator {
    agents: TokenTable,
    operators: TokenTable,
    serviceaccount: Option<ServiceAccountAuth>,
    agent_failures: WindowLimiter<String>,
    admin_failures: WindowLimiter<String>,
    requests: WindowLimiter<Principal>,
}

impl Authenticator {
    pub fn new(agents: TokenTable, operators: TokenTable) -> Self {
        Authenticator::with_limits(
            agents,
            operators,
            REQUESTS_PER_MINUTE,
            FAILED_AUTH_PER_MINUTE,
            Duration::from_secs(60),
        )
    }

    /// As [`Authenticator::new`] with other limits (tests).
    pub fn with_limits(
        agents: TokenTable,
        operators: TokenTable,
        requests_per_window: u32,
        failures_per_window: u32,
        window: Duration,
    ) -> Self {
        Authenticator {
            agents,
            operators,
            serviceaccount: None,
            agent_failures: WindowLimiter::new(failures_per_window, window),
            admin_failures: WindowLimiter::new(failures_per_window, window),
            requests: WindowLimiter::new(requests_per_window, window),
        }
    }

    /// Accept ServiceAccount tokens with this audience on the agent listener.
    pub fn with_serviceaccount(
        mut self,
        reviewer: Arc<dyn TokenReviewer>,
        audience: impl Into<String>,
    ) -> Self {
        self.serviceaccount = Some(ServiceAccountAuth {
            reviewer,
            audience: audience.into(),
        });
        self
    }

    /// Build from the server configuration: read both tokens files (an absent file is an empty table)
    /// and, when `auth.serviceaccount.enabled`, require a TokenReview client.
    pub fn from_config(
        cfg: &crate::config::ServerConfig,
        reviewer: Option<Arc<dyn TokenReviewer>>,
    ) -> Result<Self, AuthError> {
        let agents = match &cfg.tokens.agents_file {
            Some(p) => TokenTable::load(p, TokenClass::Agent)?,
            None => TokenTable::default(),
        };
        let operators = match &cfg.tokens.operators_file {
            Some(p) => TokenTable::load(p, TokenClass::Operator)?,
            None => TokenTable::default(),
        };
        let auth = Authenticator::new(agents, operators);
        if cfg.auth.serviceaccount.enabled {
            let reviewer = reviewer.ok_or(AuthError::NoTokenReviewer)?;
            Ok(auth.with_serviceaccount(reviewer, cfg.auth.serviceaccount.audience.clone()))
        } else {
            Ok(auth)
        }
    }

    fn failures(&self, listener: Listener) -> &WindowLimiter<String> {
        match listener {
            Listener::Agent => &self.agent_failures,
            Listener::Admin => &self.admin_failures,
        }
    }

    /// Count a failed authentication from `peer` on `listener` (also used by the approval page for a
    /// bad one-time code or session).
    pub fn record_failure(&self, listener: Listener, peer: Option<IpAddr>) {
        let _ = self.failures(listener).hit(&peer_key(peer));
    }

    /// `Err(RateLimited)` when `peer` has used its failed-authentication limit on `listener`.
    pub fn check_failures(&self, listener: Listener, peer: Option<IpAddr>) -> Result<(), ApiError> {
        self.failures(listener)
            .check(&peer_key(peer))
            .map_err(|retry_after_seconds| ApiError::RateLimited {
                retry_after_seconds,
            })
    }

    /// Authenticate a request on a listener. A credential found in the local token tables always
    /// gets through, so unauthenticated traffic sharing the caller's address (every port-forward
    /// arrives from 127.0.0.1) cannot hold off `guard stop` or an approval. Failures are counted per
    /// source address; once that address is over its limit, failures answer 429 and no TokenReview
    /// is sent for it.
    pub async fn authenticate(
        &self,
        listener: Listener,
        headers: &HeaderMap,
        peer: Option<IpAddr>,
    ) -> Result<Principal, ApiError> {
        let result = self.authenticate_inner(listener, headers, peer).await;
        match result {
            Ok(p) => Ok(p),
            Err(ApiError::RateLimited {
                retry_after_seconds,
            }) => Err(ApiError::RateLimited {
                retry_after_seconds,
            }),
            Err(e) => {
                self.check_failures(listener, peer)?;
                self.record_failure(listener, peer);
                Err(e)
            }
        }
    }

    async fn authenticate_inner(
        &self,
        listener: Listener,
        headers: &HeaderMap,
        peer: Option<IpAddr>,
    ) -> Result<Principal, ApiError> {
        let token = bearer(headers).ok_or(ApiError::Unauthenticated)?;
        let principal = match listener {
            Listener::Agent => {
                if token.starts_with(OPERATOR_PREFIX) {
                    return Err(ApiError::WrongCredentialClass);
                }
                if token.starts_with(AGENT_PREFIX) {
                    self.agents.lookup(token).ok_or(ApiError::Unauthenticated)?
                } else if token.starts_with(GUARD_PREFIX) {
                    // Never sent to TokenReview.
                    return Err(ApiError::Unauthenticated);
                } else if let Some(sa) = &self.serviceaccount {
                    // TokenReview is the costly path: refused while this address is over its limit.
                    self.check_failures(listener, peer)?;
                    let status = sa
                        .reviewer
                        .review(token, &sa.audience)
                        .await
                        .map_err(|_| ApiError::Unauthenticated)?;
                    principal_from_review(&status, &sa.audience).ok_or(ApiError::Unauthenticated)?
                } else {
                    return Err(ApiError::Unauthenticated);
                }
            }
            Listener::Admin => {
                if token.starts_with(AGENT_PREFIX) {
                    return Err(ApiError::WrongCredentialClass);
                }
                if !token.starts_with(OPERATOR_PREFIX) {
                    return Err(ApiError::Unauthenticated);
                }
                self.operators
                    .lookup(token)
                    .ok_or(ApiError::Unauthenticated)?
            }
        };
        let right_class = match listener {
            Listener::Agent => principal.is_requester(),
            Listener::Admin => principal.is_operator(),
        };
        if right_class {
            Ok(principal)
        } else {
            Err(ApiError::WrongCredentialClass)
        }
    }

    /// The request rate limit per principal.
    pub fn check_rate(&self, principal: &Principal) -> Result<(), ApiError> {
        self.requests
            .hit(principal)
            .map_err(|retry_after_seconds| ApiError::RateLimited {
                retry_after_seconds,
            })
    }
}

fn peer_key(peer: Option<IpAddr>) -> String {
    peer.map_or_else(|| "unknown".to_string(), |ip| ip.to_string())
}

/// The bearer token of `Authorization: Bearer <token>`: exactly one header, visible ASCII, bounded.
pub fn bearer(headers: &HeaderMap) -> Option<&str> {
    let mut values = headers.get_all(http::header::AUTHORIZATION).iter();
    let value = values.next()?;
    if values.next().is_some() {
        return None;
    }
    let value = value.to_str().ok()?;
    let (scheme, token) = value.split_once(' ')?;
    if !scheme.eq_ignore_ascii_case("bearer")
        || token.is_empty()
        || token.len() > MAX_BEARER_BYTES
        || !token.bytes().all(|b| b.is_ascii_graphic())
    {
        return None;
    }
    Some(token)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn p(s: &str) -> Principal {
        Principal::parse(s).unwrap()
    }

    #[test]
    fn base32_known_vectors() {
        assert_eq!(base32(b""), "");
        assert_eq!(base32(b"f"), "my");
        assert_eq!(base32(b"fo"), "mzxq");
        assert_eq!(base32(b"foo"), "mzxw6");
        assert_eq!(base32(b"foob"), "mzxw6yq");
        assert_eq!(base32(b"fooba"), "mzxw6ytb");
        assert_eq!(base32(b"foobar"), "mzxw6ytboi");
    }

    #[test]
    fn new_tokens_have_class_prefix_and_256_bits() {
        let a = new_token("agent");
        let o = new_token("op");
        assert!(a.starts_with("ogd_agent_"));
        assert!(o.starts_with("ogd_op_"));
        // 256 bits in base32 is 52 characters.
        assert_eq!(a.len() - "ogd_agent_".len(), 52);
        assert_ne!(new_token("agent"), a);
        assert_eq!(new_token_for(&p("agent:x")).unwrap().len(), a.len());
        assert!(
            new_token_for(&p("operator:x"))
                .unwrap()
                .starts_with("ogd_op_")
        );
        assert!(new_token_for(&p("sa:ns:x")).is_none());
    }

    #[test]
    fn token_line_round_trips_through_the_table() {
        let t = new_token("agent");
        let line = token_line(&p("agent:odys"), &t);
        assert!(line.starts_with("agent:odys sha256:"));
        assert!(!line.contains(&t));
        let table =
            TokenTable::parse(&format!("# agents\n\n{line}  # odys\n"), TokenClass::Agent).unwrap();
        assert_eq!(table.len(), 1);
        assert_eq!(table.lookup(&t), Some(p("agent:odys")));
        assert_eq!(table.lookup(&new_token("agent")), None);
    }

    #[test]
    fn tokens_files_fail_closed() {
        let h = token_hash("x");
        for (text, class) in [
            (format!("operator:alice {h}"), TokenClass::Agent),
            (format!("agent:odys {h}"), TokenClass::Operator),
            (format!("sa:ns:x {h}"), TokenClass::Agent),
            ("agent:odys sha256:abc".to_string(), TokenClass::Agent),
            (
                format!("agent:odys {}", h.to_uppercase()),
                TokenClass::Agent,
            ),
            (format!("agent:odys {h} extra"), TokenClass::Agent),
            ("agent:odys".to_string(), TokenClass::Agent),
            (format!("agent:a {h}\nagent:b {h}"), TokenClass::Agent),
            (format!("Agent:odys {h}"), TokenClass::Agent),
        ] {
            assert!(TokenTable::parse(&text, class).is_err(), "{text}");
        }
    }

    #[test]
    fn constant_time_compare() {
        assert!(ct_eq(b"abc", b"abc"));
        assert!(!ct_eq(b"abc", b"abd"));
        assert!(!ct_eq(b"abc", b"abcd"));
    }

    #[test]
    fn review_mapping() {
        let ok = TokenReviewStatus {
            authenticated: true,
            username: Some("system:serviceaccount:ops:odys-brain".into()),
            audiences: vec!["odys-guard".into()],
        };
        assert_eq!(
            principal_from_review(&ok, "odys-guard"),
            Some(p("sa:ops:odys-brain"))
        );
        assert_eq!(principal_from_review(&ok, "other"), None);
        let mut not_auth = ok.clone();
        not_auth.authenticated = false;
        assert_eq!(principal_from_review(&not_auth, "odys-guard"), None);
        let mut user = ok.clone();
        user.username = Some("kubernetes-admin".into());
        assert_eq!(principal_from_review(&user, "odys-guard"), None);
        let mut bad = ok;
        bad.username = Some("system:serviceaccount:Ops:x".into());
        assert_eq!(principal_from_review(&bad, "odys-guard"), None);
    }

    #[test]
    fn window_limiter_counts_and_resets() {
        let l = WindowLimiter::new(2, Duration::from_millis(50));
        assert!(l.hit(&"a").is_ok());
        assert!(l.hit(&"a").is_ok());
        assert!(l.hit(&"a").is_err());
        assert!(l.check(&"a").is_err());
        assert!(l.check(&"b").is_ok());
        std::thread::sleep(Duration::from_millis(60));
        assert!(l.check(&"a").is_ok());
        assert!(l.hit(&"a").is_ok());
    }

    #[test]
    fn bearer_parsing() {
        let mut h = HeaderMap::new();
        assert_eq!(bearer(&h), None);
        h.insert(http::header::AUTHORIZATION, "Bearer abc".parse().unwrap());
        assert_eq!(bearer(&h), Some("abc"));
        h.insert(http::header::AUTHORIZATION, "bearer abc".parse().unwrap());
        assert_eq!(bearer(&h), Some("abc"));
        for bad in ["Basic abc", "Bearer", "Bearer ", "Bearer a b", "abc"] {
            h.insert(http::header::AUTHORIZATION, bad.parse().unwrap());
            assert_eq!(bearer(&h), None, "{bad}");
        }
        h.insert(http::header::AUTHORIZATION, "Bearer a".parse().unwrap());
        h.append(http::header::AUTHORIZATION, "Bearer b".parse().unwrap());
        assert_eq!(bearer(&h), None);
    }
}
