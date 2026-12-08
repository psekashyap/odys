//! The record envelope (DESIGN.md section 7).

use crate::time::UnixMillis;
use serde::{Deserialize, Serialize};

pub const RECORD_VERSION: u32 = 1;

/// Every record type the log can hold. Serialised in snake_case as the `type` field.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum RecordType {
    Genesis,
    Startup,
    Recovered,
    Unconfirmed,
    StateReset,
    PolicyLoaded,
    PolicyRejected,
    RequestReceived,
    RequestRejected,
    Decision,
    ApprovalRequested,
    ApprovalDecided,
    ApprovalExpired,
    ExecutionStarted,
    ExecutionResult,
    Outcome,
    StopSet,
    StopCleared,
    FreezeSet,
    FreezeCleared,
    Read,
    Anchor,
}

impl RecordType {
    /// The seven anchored types: they grant, consume or restrict something, and take effect only after
    /// their `{seq, hash}` is in the in-cluster anchor (DESIGN.md section 7).
    pub fn is_anchored(self) -> bool {
        matches!(
            self,
            RecordType::ExecutionStarted
                | RecordType::ApprovalDecided
                | RecordType::StopSet
                | RecordType::StopCleared
                | RecordType::FreezeSet
                | RecordType::FreezeCleared
                | RecordType::StateReset
        )
    }

    pub fn as_str(self) -> &'static str {
        match self {
            RecordType::Genesis => "genesis",
            RecordType::Startup => "startup",
            RecordType::Recovered => "recovered",
            RecordType::Unconfirmed => "unconfirmed",
            RecordType::StateReset => "state_reset",
            RecordType::PolicyLoaded => "policy_loaded",
            RecordType::PolicyRejected => "policy_rejected",
            RecordType::RequestReceived => "request_received",
            RecordType::RequestRejected => "request_rejected",
            RecordType::Decision => "decision",
            RecordType::ApprovalRequested => "approval_requested",
            RecordType::ApprovalDecided => "approval_decided",
            RecordType::ApprovalExpired => "approval_expired",
            RecordType::ExecutionStarted => "execution_started",
            RecordType::ExecutionResult => "execution_result",
            RecordType::Outcome => "outcome",
            RecordType::StopSet => "stop_set",
            RecordType::StopCleared => "stop_cleared",
            RecordType::FreezeSet => "freeze_set",
            RecordType::FreezeCleared => "freeze_cleared",
            RecordType::Read => "read",
            RecordType::Anchor => "anchor",
        }
    }
}

/// A record as the kernel produces it, before the writer assigns `seq`, `prev` and `hash`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct RecordBody {
    pub ty: RecordType,
    pub ts: UnixMillis,
    pub action_id: Option<String>,
    pub policy_sha256: Option<String>,
    /// True when agent free text in `data` had credential-shaped strings replaced.
    pub redacted: bool,
    pub data: serde_json::Value,
}

impl RecordBody {
    pub fn new(ty: RecordType, ts: UnixMillis, data: serde_json::Value) -> Self {
        RecordBody {
            ty,
            ts,
            action_id: None,
            policy_sha256: None,
            redacted: false,
            data,
        }
    }
    pub fn with_action(mut self, id: impl Into<String>) -> Self {
        self.action_id = Some(id.into());
        self
    }
    pub fn with_policy(mut self, sha: impl Into<String>) -> Self {
        self.policy_sha256 = Some(sha.into());
        self
    }
}

/// A written record: one line of the log.
///
/// `hash = SHA-256(canonical JSON of the record without its "hash" field)`, `prev` is the `hash` of the
/// record before it, and the first record (`genesis`) has `prev` = [`crate::ZERO_HASH`].
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Record {
    pub v: u32,
    pub seq: u64,
    pub ts: UnixMillis,
    #[serde(rename = "type")]
    pub ty: RecordType,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub action_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub policy_sha256: Option<String>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub redacted: bool,
    pub data: serde_json::Value,
    pub prev: String,
    pub hash: String,
}

impl Record {
    pub fn head(&self) -> AnchorHead {
        AnchorHead {
            seq: self.seq,
            hash: self.hash.clone(),
        }
    }
    /// Decode `data` into a typed payload from [`crate::payload`].
    pub fn payload<T: serde::de::DeserializeOwned>(&self) -> Result<T, serde_json::Error> {
        serde_json::from_value(self.data.clone())
    }
}

/// `{seq, hash}` of one record: what the in-cluster anchor holds and what is published.
#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct AnchorHead {
    pub seq: u64,
    pub hash: String,
}

impl std::fmt::Display for AnchorHead {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}:{}", self.seq, self.hash)
    }
}
