//! Statuses, decisions, modes and the stable reason codes (API.md section 8).

use serde::{Deserialize, Serialize};
use serde_json::Value;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Status {
    Executed,
    PendingApproval,
    Denied,
    Blocked,
    Failed,
}

impl Status {
    pub fn as_str(self) -> &'static str {
        match self {
            Status::Executed => "executed",
            Status::PendingApproval => "pending_approval",
            Status::Denied => "denied",
            Status::Blocked => "blocked",
            Status::Failed => "failed",
        }
    }
}

/// What policy decided at submit, independent of mode.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Decision {
    Allow,
    RequireApproval,
    Deny,
    Block,
}

impl Decision {
    pub fn as_str(self) -> &'static str {
        match self {
            Decision::Allow => "allow",
            Decision::RequireApproval => "require_approval",
            Decision::Deny => "deny",
            Decision::Block => "block",
        }
    }
}

/// Strictness order: `Enforce` < `DryRun` < `Shadow` (POLICY.md section 4).
#[derive(
    Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize, Default,
)]
#[serde(rename_all = "snake_case")]
pub enum Mode {
    #[default]
    Enforce,
    DryRun,
    Shadow,
}

impl Mode {
    pub fn as_str(self) -> &'static str {
        match self {
            Mode::Enforce => "enforce",
            Mode::DryRun => "dry_run",
            Mode::Shadow => "shadow",
        }
    }
    pub fn parse(s: &str) -> Option<Self> {
        match s {
            "enforce" => Some(Mode::Enforce),
            "dry_run" => Some(Mode::DryRun),
            "shadow" => Some(Mode::Shadow),
            _ => None,
        }
    }
    /// The stricter of two modes.
    pub fn stricter(self, other: Mode) -> Mode {
        self.max(other)
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Phase {
    AwaitingApproval,
    Executing,
    Verifying,
    Compensating,
    Closed,
}

/// Every stable reason code of API.md section 8.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ReasonCode {
    // denied
    UnknownAction,
    ActionNotPermitted,
    KindNotSupported,
    NamespaceNotAllowed,
    NamespaceProtected,
    RequesterNotPermitted,
    InvalidParams,
    ParamOutOfBounds,
    GitopsOwned,
    EvidenceMissing,
    EvidenceInvalid,
    UnmanagedPod,
    ControlPlaneNode,
    DatabaseNotRegistered,
    ApprovalDenied,
    // blocked
    StopEngaged,
    ChangeFreeze,
    CooldownActive,
    BlastRadiusExceeded,
    BudgetExhausted,
    PendingLimitReached,
    TargetBusy,
    Interrupted,
    EvidenceStale,
    EvidenceFromFuture,
    EvidenceContradicted,
    TargetNotFound,
    TargetHealthy,
    RolloutInProgress,
    TargetPaused,
    NoPreviousRevision,
    PdbNoHeadroom,
    HpaManaged,
    AlreadyInDesiredState,
    TargetChanged,
    ApprovalExpired,
    ApprovalNowRequired,
    PreconditionUnknown,
    ShadowMode,
    DryRun,
    // failed
    ExecutionError,
    ExecutionForbidden,
    ExecutionTimeout,
    ExecutionIndeterminate,
    // informational
    AutoTier,
    ApprovalRequired,
    Approved,
    Compensated,
}

/// Which status a reason code implies when it refuses.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ReasonClass {
    Denied,
    Blocked,
    Failed,
    Info,
}

impl ReasonCode {
    pub fn class(self) -> ReasonClass {
        use ReasonCode::*;
        match self {
            UnknownAction
            | ActionNotPermitted
            | KindNotSupported
            | NamespaceNotAllowed
            | NamespaceProtected
            | RequesterNotPermitted
            | InvalidParams
            | ParamOutOfBounds
            | GitopsOwned
            | EvidenceMissing
            | EvidenceInvalid
            | UnmanagedPod
            | ControlPlaneNode
            | DatabaseNotRegistered
            | ApprovalDenied => ReasonClass::Denied,
            ExecutionError | ExecutionForbidden | ExecutionTimeout | ExecutionIndeterminate => {
                ReasonClass::Failed
            }
            AutoTier | ApprovalRequired | Approved | Compensated => ReasonClass::Info,
            _ => ReasonClass::Blocked,
        }
    }

    pub fn as_str(self) -> String {
        serde_json::to_value(self)
            .ok()
            .and_then(|v| v.as_str().map(str::to_string))
            .unwrap_or_default()
    }
}

/// One reason: `{code, message, rule?, detail?}`. `message` is for humans and is built only from
/// Guard's own facts, never from agent text.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Reason {
    pub code: ReasonCode,
    pub message: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rule: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<Value>,
}

impl Reason {
    pub fn new(code: ReasonCode, message: impl Into<String>) -> Self {
        Reason {
            code,
            message: message.into(),
            rule: None,
            detail: None,
        }
    }
    pub fn rule(mut self, rule: impl Into<String>) -> Self {
        self.rule = Some(rule.into());
        self
    }
    pub fn detail(mut self, detail: Value) -> Self {
        self.detail = Some(detail);
        self
    }
    pub fn to_wire(&self) -> guard_audit::payload::ReasonWire {
        guard_audit::payload::ReasonWire {
            code: self.code.as_str(),
            message: self.message.clone(),
            rule: self.rule.clone(),
            detail: self.detail.clone(),
        }
    }
}
