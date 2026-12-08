//! The in-cluster head anchor, `guard-anchor` (DESIGN.md section 7): its ConfigMap data format and the
//! forward-only write protocol, independent of the transport so that it can be tested without an API
//! server. [`crate::kube_cluster::ConfigMapAnchor`] runs it against the real ConfigMap.
//!
//! Data format: the ConfigMap holds exactly two keys, `seq` (the record's sequence number in decimal)
//! and `hash` (`sha256:` and 64 lowercase hex digits). No data, or empty data, is an empty anchor. Any
//! other shape (one key without the other, a number that does not parse, a malformed hash) is unreadable:
//! Guard does not guess what an anchor it cannot read names.

use crate::wire::{self, Failure};
use crate::{ANCHOR_TIMEOUT, Anchor, ClusterError};
use async_trait::async_trait;
use guard_audit::AnchorHead;
use serde_json::{Value, json};
use std::collections::BTreeMap;

pub const SEQ_KEY: &str = "seq";
pub const HASH_KEY: &str = "hash";

/// How many times a write re-reads after a `resourceVersion` conflict before it gives up.
pub const MAX_CONFLICTS: usize = 3;

/// The ConfigMap's data and `resourceVersion` as read.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Stored {
    pub data: Option<BTreeMap<String, String>>,
    pub resource_version: String,
}

/// Why a store operation failed.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum StoreError {
    /// 409: the `resourceVersion` sent is not the current one; nothing was written.
    Conflict,
    /// No definite answer (a timeout, a 5xx, a broken connection): the write may have landed.
    Indefinite(String),
    /// A definite refusal (403, 404, 422, ...): nothing was written.
    Definite(String),
}

/// The ConfigMap, as the protocol needs it.
#[async_trait]
pub trait AnchorStore: Send + Sync {
    async fn get(&self) -> Result<Stored, StoreError>;
    /// Replace the data, carrying `resource_version`. Returns the new `resourceVersion`.
    async fn replace(
        &self,
        data: BTreeMap<String, String>,
        resource_version: &str,
    ) -> Result<String, StoreError>;
}

/// `sha256:` followed by 64 lowercase hex digits.
pub fn valid_hash(h: &str) -> bool {
    h.strip_prefix("sha256:").is_some_and(|hex| {
        hex.len() == 64
            && hex
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    })
}

/// The head a ConfigMap's data names: `Ok(None)` for no data or empty data.
pub fn parse_data(
    data: Option<&BTreeMap<String, String>>,
) -> Result<Option<AnchorHead>, ClusterError> {
    let Some(d) = data.filter(|d| !d.is_empty()) else {
        return Ok(None);
    };
    let bad = |what: &str| ClusterError::Api(format!("the anchor ConfigMap is unreadable: {what}"));
    if d.len() != 2 {
        return Err(bad("it must hold exactly the keys seq and hash"));
    }
    let (Some(seq), Some(hash)) = (d.get(SEQ_KEY), d.get(HASH_KEY)) else {
        return Err(bad("it must hold exactly the keys seq and hash"));
    };
    if seq.is_empty() || !seq.bytes().all(|b| b.is_ascii_digit()) {
        return Err(bad("seq is not a decimal number"));
    }
    let seq: u64 = seq.parse().map_err(|_| bad("seq is out of range"))?;
    if !valid_hash(hash) {
        return Err(bad("hash is not sha256: and 64 lowercase hex digits"));
    }
    Ok(Some(AnchorHead {
        seq,
        hash: hash.clone(),
    }))
}

/// The data that names `head`.
pub fn data_of(head: &AnchorHead) -> BTreeMap<String, String> {
    BTreeMap::from([
        (SEQ_KEY.to_string(), head.seq.to_string()),
        (HASH_KEY.to_string(), head.hash.clone()),
    ])
}

fn store_err(what: &str, e: &StoreError) -> ClusterError {
    match e {
        StoreError::Conflict => ClusterError::Api(format!("anchor {what}: conflict")),
        StoreError::Indefinite(m) => {
            ClusterError::Api(format!("anchor {what}: no definite answer: {m}"))
        }
        StoreError::Definite(m) => ClusterError::Api(format!("anchor {what}: {m}")),
    }
}

/// Read the anchor.
pub async fn read(store: &dyn AnchorStore) -> Result<Option<AnchorHead>, ClusterError> {
    let s = store.get().await.map_err(|e| store_err("read", &e))?;
    parse_data(s.data.as_ref())
}

/// Move the anchor forward to `head`: never to a lower sequence number than it holds, always carrying
/// the `resourceVersion` just read. A conflict re-reads (at most [`MAX_CONFLICTS`] times). A write with no
/// definite answer reads the anchor back and counts as written only if it then names `head`.
pub async fn write_forward(store: &dyn AnchorStore, head: &AnchorHead) -> Result<(), ClusterError> {
    for _ in 0..MAX_CONFLICTS {
        let s = store.get().await.map_err(|e| store_err("read", &e))?;
        match parse_data(s.data.as_ref())? {
            Some(held) if held == *head => return Ok(()),
            Some(held) if held.seq >= head.seq => {
                return Err(ClusterError::Api(format!(
                    "the anchor holds {held}; it never moves back to {head}"
                )));
            }
            _ => {}
        }
        match store.replace(data_of(head), &s.resource_version).await {
            Ok(_) => return Ok(()),
            Err(StoreError::Conflict) => continue,
            Err(e @ StoreError::Indefinite(_)) => {
                // The write may have landed: it counts only if the anchor now names the head.
                return match read(store).await {
                    Ok(Some(held)) if held == *head => Ok(()),
                    _ => Err(store_err("write", &e)),
                };
            }
            Err(e @ StoreError::Definite(_)) => return Err(store_err("write", &e)),
        }
    }
    Err(ClusterError::Api(format!(
        "anchor write: {MAX_CONFLICTS} resourceVersion conflicts in a row"
    )))
}

/// `guard audit accept-loss`: replace `expected` (the head compared when recovery began; `None` for an
/// empty anchor) by `head`, also when `head` is lower: the one write that may move the anchor back,
/// because the operator accepted the loss of everything after the kept prefix. Fails, changing
/// nothing, when the anchor holds anything else; a write with no definite answer is read back.
pub async fn reset_from(
    store: &dyn AnchorStore,
    expected: Option<&AnchorHead>,
    head: &AnchorHead,
) -> Result<(), ClusterError> {
    let s = store.get().await.map_err(|e| store_err("read", &e))?;
    let held = parse_data(s.data.as_ref())?;
    if held.as_ref() == Some(head) {
        return Ok(());
    }
    if held.as_ref() != expected {
        return Err(ClusterError::Api(format!(
            "the anchor holds {}, not {} as when recovery began",
            held.map_or_else(|| "nothing".to_string(), |h| h.to_string()),
            expected.map_or_else(|| "nothing".to_string(), ToString::to_string),
        )));
    }
    match store.replace(data_of(head), &s.resource_version).await {
        Ok(_) => Ok(()),
        Err(StoreError::Conflict) => Err(ClusterError::Api(
            "the anchor changed since recovery began (resourceVersion conflict)".into(),
        )),
        Err(e @ StoreError::Indefinite(_)) => match read(store).await {
            Ok(Some(now)) if now == *head => Ok(()),
            _ => Err(store_err("write", &e)),
        },
        Err(e @ StoreError::Definite(_)) => Err(store_err("write", &e)),
    }
}

/// The `guard-anchor` ConfigMap. Guard's Role holds `get` and `update` on this one name, nothing else: a
/// write is a `PUT` of the object as last read, carrying its `resourceVersion`, so labels and
/// annotations (Helm's among them) stay as they are.
pub struct ConfigMapAnchor {
    client: kube::Client,
    namespace: String,
    name: String,
    /// The object as last read or written, the base of the next `PUT`.
    last: std::sync::Mutex<Option<Value>>,
}

impl ConfigMapAnchor {
    pub fn new(client: kube::Client, namespace: &str, name: &str) -> Self {
        ConfigMapAnchor {
            client,
            namespace: namespace.to_string(),
            name: name.to_string(),
            last: std::sync::Mutex::new(None),
        }
    }

    fn path(&self) -> Result<String, StoreError> {
        if !wire::valid_name(&self.name) || !wire::valid_namespace(&self.namespace) {
            return Err(StoreError::Definite("invalid anchor ConfigMap name".into()));
        }
        Ok(format!(
            "{}/{}",
            wire::collection("v1", Some(&self.namespace), "configmaps"),
            self.name
        ))
    }

    async fn send(&self, req: http::Request<Vec<u8>>) -> Result<Stored, StoreError> {
        let v: Value = wire::send_json(&self.client, req, &crate::user_agent(None))
            .await
            .map_err(|f| store_failure(&f))?;
        let resource_version = v
            .pointer("/metadata/resourceVersion")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string();
        let data = match v.get("data") {
            None | Some(Value::Null) => None,
            Some(d) => Some(
                serde_json::from_value::<BTreeMap<String, String>>(d.clone())
                    .map_err(|e| StoreError::Definite(format!("anchor data: {e}")))?,
            ),
        };
        if let Ok(mut g) = self.last.lock() {
            *g = Some(v);
        }
        Ok(Stored {
            data,
            resource_version,
        })
    }
}

/// 409 is a conflict; a 5xx, a broken connection or an unreadable success has no definite answer;
/// anything else is a definite refusal (nothing was written).
fn store_failure(f: &Failure) -> StoreError {
    match f {
        Failure::Status { code: 409, .. } => StoreError::Conflict,
        Failure::Status { code, .. } if *code >= 500 => StoreError::Indefinite(f.describe()),
        Failure::Status { .. } | Failure::Unreachable(_) => StoreError::Definite(f.describe()),
        Failure::Broken(_) | Failure::Decode(_) => StoreError::Indefinite(f.describe()),
    }
}

#[async_trait]
impl AnchorStore for ConfigMapAnchor {
    async fn get(&self) -> Result<Stored, StoreError> {
        let req = wire::json_request(http::Method::GET, &self.path()?, None)
            .map_err(StoreError::Definite)?;
        self.send(req).await
    }

    async fn replace(
        &self,
        data: BTreeMap<String, String>,
        resource_version: &str,
    ) -> Result<String, StoreError> {
        let mut obj = self
            .last
            .lock()
            .ok()
            .and_then(|g| g.clone())
            .ok_or_else(|| StoreError::Definite("the anchor was not read before a write".into()))?;
        obj["metadata"]["resourceVersion"] = json!(resource_version);
        obj["data"] = json!(data);
        let req = wire::json_request(http::Method::PUT, &self.path()?, Some(&obj))
            .map_err(StoreError::Definite)?;
        Ok(self.send(req).await?.resource_version)
    }
}

#[async_trait]
impl Anchor for ConfigMapAnchor {
    fn kind(&self) -> &'static str {
        "configmap"
    }

    async fn read(&self) -> Result<Option<AnchorHead>, ClusterError> {
        tokio::time::timeout(ANCHOR_TIMEOUT, read(self))
            .await
            .map_err(|_| ClusterError::Timeout)?
    }

    async fn write(&self, head: &AnchorHead) -> Result<(), ClusterError> {
        tokio::time::timeout(ANCHOR_TIMEOUT, write_forward(self, head))
            .await
            .map_err(|_| ClusterError::Timeout)?
    }

    async fn reset(
        &self,
        expected: Option<&AnchorHead>,
        head: &AnchorHead,
    ) -> Result<(), ClusterError> {
        tokio::time::timeout(ANCHOR_TIMEOUT, reset_from(self, expected, head))
            .await
            .map_err(|_| ClusterError::Timeout)?
    }
}

#[cfg(test)]
#[allow(clippy::unwrap_used, clippy::expect_used)]
mod tests {
    use super::*;
    use std::sync::Mutex;

    fn h(seq: u64, c: char) -> AnchorHead {
        AnchorHead {
            seq,
            hash: format!("sha256:{}", c.to_string().repeat(64)),
        }
    }

    fn map(pairs: &[(&str, &str)]) -> BTreeMap<String, String> {
        pairs
            .iter()
            .map(|(k, v)| ((*k).to_string(), (*v).to_string()))
            .collect()
    }

    #[test]
    fn empty_or_missing_data_is_an_empty_anchor() {
        assert_eq!(parse_data(None), Ok(None));
        assert_eq!(parse_data(Some(&BTreeMap::new())), Ok(None));
    }

    #[test]
    fn data_round_trips() {
        let head = h(42, 'a');
        let d = data_of(&head);
        assert_eq!(d.get(SEQ_KEY).map(String::as_str), Some("42"));
        assert_eq!(d.get(HASH_KEY), Some(&head.hash));
        assert_eq!(d.len(), 2);
        assert_eq!(parse_data(Some(&d)), Ok(Some(head)));
    }

    #[test]
    fn malformed_data_is_unreadable() {
        let good = h(1, 'b').hash;
        for bad in [
            map(&[(SEQ_KEY, "1")]),
            map(&[(HASH_KEY, &good)]),
            map(&[(SEQ_KEY, "x"), (HASH_KEY, &good)]),
            map(&[(SEQ_KEY, "-1"), (HASH_KEY, &good)]),
            map(&[(SEQ_KEY, " 1"), (HASH_KEY, &good)]),
            map(&[(SEQ_KEY, "1"), (HASH_KEY, "sha256:abc")]),
            map(&[(SEQ_KEY, "1"), (HASH_KEY, &good.to_uppercase())]),
            map(&[(SEQ_KEY, "1"), (HASH_KEY, &good), ("extra", "x")]),
        ] {
            assert!(parse_data(Some(&bad)).is_err(), "{bad:?}");
        }
    }

    /// A ConfigMap in memory with scripted failures.
    #[derive(Default)]
    struct Mem {
        data: Mutex<Option<BTreeMap<String, String>>>,
        rv: Mutex<u64>,
        /// Answers for the next replace calls, in order; `None` means "do it".
        script: Mutex<Vec<Script>>,
        replaces: Mutex<Vec<String>>,
        fail_get: Mutex<bool>,
    }

    #[derive(Clone, Copy)]
    enum Script {
        /// Someone else wrote `head` first (409 for this call).
        OtherWrites(u64, char),
        /// The write lands, but the answer is lost.
        LandsThenTimeout,
        /// Nothing is written and the answer is lost.
        Timeout,
        Forbidden,
    }

    impl Mem {
        fn holding(head: Option<AnchorHead>) -> Mem {
            let m = Mem::default();
            *m.data.lock().unwrap() = head.as_ref().map(data_of);
            m
        }
        fn head(&self) -> Option<AnchorHead> {
            parse_data(self.data.lock().unwrap().as_ref()).unwrap()
        }
        fn push(&self, s: Script) {
            self.script.lock().unwrap().push(s);
        }
    }

    #[async_trait]
    impl AnchorStore for Mem {
        async fn get(&self) -> Result<Stored, StoreError> {
            if *self.fail_get.lock().unwrap() {
                return Err(StoreError::Indefinite("down".into()));
            }
            Ok(Stored {
                data: self.data.lock().unwrap().clone(),
                resource_version: self.rv.lock().unwrap().to_string(),
            })
        }
        async fn replace(
            &self,
            data: BTreeMap<String, String>,
            resource_version: &str,
        ) -> Result<String, StoreError> {
            self.replaces
                .lock()
                .unwrap()
                .push(resource_version.to_string());
            let next = {
                let mut s = self.script.lock().unwrap();
                if s.is_empty() {
                    None
                } else {
                    Some(s.remove(0))
                }
            };
            let mut rv = self.rv.lock().unwrap();
            match next {
                Some(Script::OtherWrites(seq, c)) => {
                    *self.data.lock().unwrap() = Some(data_of(&h(seq, c)));
                    *rv += 1;
                    return Err(StoreError::Conflict);
                }
                Some(Script::Timeout) => return Err(StoreError::Indefinite("timeout".into())),
                Some(Script::Forbidden) => return Err(StoreError::Definite("403".into())),
                Some(Script::LandsThenTimeout) | None => {}
            }
            if resource_version != rv.to_string() {
                return Err(StoreError::Conflict);
            }
            *self.data.lock().unwrap() = Some(data);
            *rv += 1;
            if matches!(next, Some(Script::LandsThenTimeout)) {
                return Err(StoreError::Indefinite("timeout".into()));
            }
            Ok(rv.to_string())
        }
    }

    #[tokio::test]
    async fn writes_an_empty_anchor_and_moves_forward() {
        let m = Mem::holding(None);
        write_forward(&m, &h(0, 'a')).await.unwrap();
        assert_eq!(m.head(), Some(h(0, 'a')));
        write_forward(&m, &h(5, 'b')).await.unwrap();
        assert_eq!(m.head(), Some(h(5, 'b')));
        assert_eq!(read(&m).await, Ok(Some(h(5, 'b'))));
    }

    #[tokio::test]
    async fn never_moves_backwards() {
        let m = Mem::holding(Some(h(9, 'c')));
        assert!(write_forward(&m, &h(3, 'a')).await.is_err());
        assert_eq!(m.head(), Some(h(9, 'c')));
        assert!(m.replaces.lock().unwrap().is_empty(), "nothing was sent");
        // The same seq with another hash is not "forward" either.
        assert!(write_forward(&m, &h(9, 'd')).await.is_err());
        // The same head again is already written.
        write_forward(&m, &h(9, 'c')).await.unwrap();
    }

    #[tokio::test]
    async fn a_conflict_re_reads_and_writes_if_still_forward() {
        let m = Mem::holding(Some(h(1, 'a')));
        m.push(Script::OtherWrites(2, 'b'));
        write_forward(&m, &h(3, 'c')).await.unwrap();
        assert_eq!(m.head(), Some(h(3, 'c')));
        let sent = m.replaces.lock().unwrap().clone();
        assert_eq!(sent.len(), 2);
        assert_ne!(
            sent[0], sent[1],
            "the second write carries the new resourceVersion"
        );
    }

    #[tokio::test]
    async fn a_conflict_that_moved_the_anchor_past_the_head_fails() {
        let m = Mem::holding(Some(h(1, 'a')));
        m.push(Script::OtherWrites(7, 'b'));
        assert!(write_forward(&m, &h(3, 'c')).await.is_err());
        assert_eq!(m.head(), Some(h(7, 'b')));
    }

    #[tokio::test]
    async fn repeated_conflicts_give_up() {
        let m = Mem::holding(Some(h(1, 'a')));
        for _ in 0..=MAX_CONFLICTS {
            m.push(Script::OtherWrites(1, 'a'));
        }
        assert!(write_forward(&m, &h(3, 'c')).await.is_err());
        assert_eq!(m.replaces.lock().unwrap().len(), MAX_CONFLICTS);
    }

    #[tokio::test]
    async fn an_ambiguous_write_that_landed_counts() {
        let m = Mem::holding(Some(h(1, 'a')));
        m.push(Script::LandsThenTimeout);
        write_forward(&m, &h(2, 'b')).await.unwrap();
        assert_eq!(m.head(), Some(h(2, 'b')));
    }

    #[tokio::test]
    async fn an_ambiguous_write_that_did_not_land_fails() {
        let m = Mem::holding(Some(h(1, 'a')));
        m.push(Script::Timeout);
        assert!(write_forward(&m, &h(2, 'b')).await.is_err());
        assert_eq!(m.head(), Some(h(1, 'a')));
    }

    #[tokio::test]
    async fn an_ambiguous_write_whose_read_back_fails_fails() {
        let m = Mem::holding(Some(h(1, 'a')));
        m.push(Script::LandsThenTimeout);
        let m = std::sync::Arc::new(m);
        // The read-back fails: the write counts as failed, although it landed (DESIGN.md section 7).
        struct ReadFailsAfterWrite(std::sync::Arc<Mem>);
        #[async_trait]
        impl AnchorStore for ReadFailsAfterWrite {
            async fn get(&self) -> Result<Stored, StoreError> {
                if self.0.replaces.lock().unwrap().is_empty() {
                    self.0.get().await
                } else {
                    Err(StoreError::Indefinite("down".into()))
                }
            }
            async fn replace(
                &self,
                d: BTreeMap<String, String>,
                rv: &str,
            ) -> Result<String, StoreError> {
                self.0.replace(d, rv).await
            }
        }
        let s = ReadFailsAfterWrite(m.clone());
        assert!(write_forward(&s, &h(2, 'b')).await.is_err());
    }

    #[tokio::test]
    async fn a_definite_refusal_fails_without_retry() {
        let m = Mem::holding(Some(h(1, 'a')));
        m.push(Script::Forbidden);
        assert!(write_forward(&m, &h(2, 'b')).await.is_err());
        assert_eq!(m.replaces.lock().unwrap().len(), 1);
    }

    #[tokio::test]
    async fn a_reset_replaces_the_expected_head_even_with_a_lower_one() {
        let m = Mem::holding(Some(h(9, 'a')));
        reset_from(&m, Some(&h(9, 'a')), &h(4, 'b')).await.unwrap();
        assert_eq!(m.head(), Some(h(4, 'b')));
        // Done already: the same reset again succeeds without a write.
        let n = m.replaces.lock().unwrap().len();
        reset_from(&m, Some(&h(9, 'a')), &h(4, 'b')).await.unwrap();
        assert_eq!(m.replaces.lock().unwrap().len(), n);
        // From an empty anchor.
        let e = Mem::holding(None);
        reset_from(&e, None, &h(1, 'c')).await.unwrap();
        assert_eq!(e.head(), Some(h(1, 'c')));
    }

    #[tokio::test]
    async fn a_reset_fails_when_the_anchor_is_not_what_was_compared() {
        let m = Mem::holding(Some(h(9, 'a')));
        assert!(reset_from(&m, Some(&h(8, 'a')), &h(4, 'b')).await.is_err());
        assert!(reset_from(&m, None, &h(4, 'b')).await.is_err());
        assert_eq!(m.head(), Some(h(9, 'a')));
        // Moved by someone else between the read and the write.
        m.push(Script::OtherWrites(10, 'c'));
        assert!(reset_from(&m, Some(&h(9, 'a')), &h(4, 'b')).await.is_err());
        assert_eq!(m.head(), Some(h(10, 'c')));
        // Garbage is never overwritten.
        *m.data.lock().unwrap() = Some(map(&[(SEQ_KEY, "x")]));
        assert!(reset_from(&m, None, &h(4, 'b')).await.is_err());
    }

    #[tokio::test]
    async fn an_ambiguous_reset_that_landed_counts() {
        let m = Mem::holding(Some(h(9, 'a')));
        m.push(Script::LandsThenTimeout);
        reset_from(&m, Some(&h(9, 'a')), &h(4, 'b')).await.unwrap();
        let t = Mem::holding(Some(h(9, 'a')));
        t.push(Script::Timeout);
        assert!(reset_from(&t, Some(&h(9, 'a')), &h(4, 'b')).await.is_err());
    }

    #[tokio::test]
    async fn an_unreadable_anchor_is_never_overwritten() {
        let m = Mem::default();
        *m.data.lock().unwrap() = Some(map(&[(SEQ_KEY, "garbage")]));
        assert!(read(&m).await.is_err());
        assert!(write_forward(&m, &h(2, 'b')).await.is_err());
        assert!(m.replaces.lock().unwrap().is_empty());
        *m.fail_get.lock().unwrap() = true;
        assert!(read(&m).await.is_err());
    }
}
