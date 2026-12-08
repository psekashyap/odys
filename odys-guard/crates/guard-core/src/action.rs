//! The action catalogue (API.md section 6): names, target kinds, targets and target keys.

use serde::{Deserialize, Serialize};
use std::fmt;

/// The nine actions Guard knows.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ActionName {
    Restart,
    Scale,
    Rollback,
    DeletePod,
    Cordon,
    Uncordon,
    TerminateDbConnections,
    Status,
    ListPending,
}

impl ActionName {
    pub const ALL: [ActionName; 9] = [
        ActionName::Restart,
        ActionName::Scale,
        ActionName::Rollback,
        ActionName::DeletePod,
        ActionName::Cordon,
        ActionName::Uncordon,
        ActionName::TerminateDbConnections,
        ActionName::Status,
        ActionName::ListPending,
    ];

    pub fn parse(s: &str) -> Option<Self> {
        ActionName::ALL.into_iter().find(|a| a.as_str() == s)
    }

    pub fn as_str(self) -> &'static str {
        match self {
            ActionName::Restart => "restart",
            ActionName::Scale => "scale",
            ActionName::Rollback => "rollback",
            ActionName::DeletePod => "delete_pod",
            ActionName::Cordon => "cordon",
            ActionName::Uncordon => "uncordon",
            ActionName::TerminateDbConnections => "terminate_db_connections",
            ActionName::Status => "status",
            ActionName::ListPending => "list_pending",
        }
    }

    pub fn is_read(self) -> bool {
        matches!(self, ActionName::Status | ActionName::ListPending)
    }
    pub fn is_mutating(self) -> bool {
        !self.is_read()
    }

    /// The kinds the action can apply to at all (the policy's `kinds` may narrow this).
    pub fn supported_kinds(self) -> &'static [TargetKind] {
        use TargetKind::*;
        match self {
            ActionName::Restart => &[Deployment, StatefulSet, DaemonSet],
            ActionName::Scale => &[Deployment, StatefulSet],
            ActionName::Rollback => &[Deployment],
            ActionName::DeletePod => &[Pod],
            ActionName::Cordon | ActionName::Uncordon => &[Node],
            ActionName::TerminateDbConnections => &[Pod],
            ActionName::Status => &[Deployment, StatefulSet, DaemonSet, Pod, Node],
            ActionName::ListPending => &[],
        }
    }

    /// The compensating action, where one exists (POLICY.md section 16).
    pub fn compensation(self) -> Option<ActionName> {
        match self {
            ActionName::Scale => Some(ActionName::Scale),
            ActionName::Rollback => Some(ActionName::Rollback),
            ActionName::Cordon => Some(ActionName::Uncordon),
            _ => None,
        }
    }
}

impl fmt::Display for ActionName {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// The five kinds Guard acts on.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
pub enum TargetKind {
    Deployment,
    StatefulSet,
    DaemonSet,
    Pod,
    Node,
}

impl TargetKind {
    pub const ALL: [TargetKind; 5] = [
        TargetKind::Deployment,
        TargetKind::StatefulSet,
        TargetKind::DaemonSet,
        TargetKind::Pod,
        TargetKind::Node,
    ];

    pub fn parse(s: &str) -> Option<Self> {
        TargetKind::ALL.into_iter().find(|k| k.as_str() == s)
    }
    pub fn as_str(self) -> &'static str {
        match self {
            TargetKind::Deployment => "Deployment",
            TargetKind::StatefulSet => "StatefulSet",
            TargetKind::DaemonSet => "DaemonSet",
            TargetKind::Pod => "Pod",
            TargetKind::Node => "Node",
        }
    }
    pub fn is_namespaced(self) -> bool {
        !matches!(self, TargetKind::Node)
    }
    pub fn is_workload(self) -> bool {
        matches!(
            self,
            TargetKind::Deployment | TargetKind::StatefulSet | TargetKind::DaemonSet
        )
    }
}

impl fmt::Display for TargetKind {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// A validated target: one named object.
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
pub struct Target {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
    pub kind: TargetKind,
    pub name: String,
}

impl Target {
    pub fn key(&self) -> TargetKey {
        TargetKey::of(self.namespace.as_deref(), self.kind.as_str(), &self.name)
    }
}

/// The key of budgets, cooldowns and the one-open-action rule: `ns/Kind/name`, or `Node/name`.
/// For `delete_pod` it is the owning workload's key (POLICY.md section 10).
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(transparent)]
pub struct TargetKey(pub String);

impl TargetKey {
    pub fn of(namespace: Option<&str>, kind: &str, name: &str) -> Self {
        match namespace {
            Some(ns) => TargetKey(format!("{ns}/{kind}/{name}")),
            None => TargetKey(format!("{kind}/{name}")),
        }
    }
    pub fn namespace(&self) -> Option<&str> {
        let parts: Vec<&str> = self.0.splitn(3, '/').collect();
        if parts.len() == 3 {
            Some(parts[0])
        } else {
            None
        }
    }
}

impl fmt::Display for TargetKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

/// The system namespaces that are always `namespace_protected` (with Guard's own namespace).
pub const SYSTEM_NAMESPACES: [&str; 3] = ["kube-system", "kube-public", "kube-node-lease"];
