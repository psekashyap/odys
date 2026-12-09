//! Typed cluster snapshots: everything the kernel may know about the cluster, read by the shell's
//! cluster reader (guard-kube) and passed in. Only numbers, booleans, enumerations, names and UIDs:
//! no labels, annotations, messages or any other text a workload owner controls, except the few
//! markers that are reduced to enumerations here (GitOps ownership, Guard's cordon annotation).

use crate::action::{Target, TargetKind};
use guard_audit::UnixMillis;
use serde::{Deserialize, Serialize};

/// What the shell asks the reader for.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SnapshotRequest {
    pub target: Target,
    /// Also list the ReplicaSet history (rollback).
    pub with_history: bool,
    /// The GitOps markers to look for (from the policy).
    pub gitops: GitopsDetect,
    /// terminate_db_connections: the registered database the target pod runs, to be measured over
    /// the PostgreSQL protocol (DESIGN.md section 9). `None` for every other action.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub database: Option<crate::policy::Database>,
}

impl SnapshotRequest {
    /// Whether the target is the pod of the registered database to measure: that pod is read without
    /// resolving its owner (terminate_db_connections acts on sessions, not on the controller).
    pub fn targets_database(&self) -> bool {
        let t = &self.target;
        t.kind == crate::action::TargetKind::Pod
            && self.database.as_ref().is_some_and(|d| {
                Some(d.namespace.as_str()) == t.namespace.as_deref() && d.pod == t.name
            })
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct GitopsDetect {
    pub argocd: bool,
    pub flux: bool,
    pub extra_labels: Vec<String>,
    pub extra_annotations: Vec<String>,
}

/// A snapshot either is complete or says what could not be read. Unknown means refusal.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "state")]
pub enum SnapshotResult {
    Complete { snapshot: Snapshot },
    Incomplete { what: String },
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Snapshot {
    /// When the reader finished.
    pub read_at: UnixMillis,
    /// `None` for a Node target.
    pub namespace: Option<NamespaceState>,
    pub target: TargetState,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum NamespaceState {
    Active,
    Terminating,
    Missing,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "kind")]
pub enum TargetState {
    Missing,
    Workload(Box<WorkloadFacts>),
    Pod(Box<PodFacts>),
    Node(Box<NodeFacts>),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum RolloutState {
    /// The controller has observed the current generation and the rollout finished.
    Complete,
    /// Progressing normally.
    Progressing,
    /// `Progressing` condition with reason `ProgressDeadlineExceeded`.
    Stalled,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum GitopsOwner {
    None,
    Argocd,
    Flux,
    /// One of `gitops.extra_markers`.
    Marker,
}

/// One ReplicaSet revision of a Deployment (owned by its UID).
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct RevisionInfo {
    pub revision: i64,
    pub replicaset: String,
    pub replicaset_uid: String,
    /// The `pod-template-hash` label of the ReplicaSet.
    pub template_hash: String,
    /// The pod template without the `pod-template-hash` label, as JSON, for the rollback patch.
    pub template: serde_json::Value,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub enum IntOrPercent {
    Int(i64),
    Percent(i64),
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct PdbFacts {
    pub name: String,
    pub min_available: Option<IntOrPercent>,
    pub max_unavailable: Option<IntOrPercent>,
    pub disruptions_allowed: i64,
    pub current_healthy: i64,
    pub desired_healthy: i64,
    pub generation: i64,
    pub observed_generation: Option<i64>,
    /// The budget reports `DisruptionAllowed` false with reason `SyncFailed`.
    pub sync_failed: bool,
}

impl PdbFacts {
    /// Headroom counts only when the status is current and reports no sync failure.
    pub fn reliable(&self) -> bool {
        self.observed_generation == Some(self.generation) && !self.sync_failed
    }
}

/// Container problems over the workload's (or pod's) pods.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct PodProblems {
    /// Containers waiting in `CrashLoopBackOff`.
    pub crashlooping: i64,
    /// Containers whose last termination was `OOMKilled` within the last ten minutes.
    pub oom_killed_recent: i64,
    /// Containers that restarted within the last ten minutes.
    pub restarted_recent: i64,
    /// Pods not ready.
    pub not_ready_pods: i64,
    /// Container restarts (`restartCount`), summed over the pods that are not terminating. The
    /// outcome verdict compares it between samples (DESIGN.md section 10).
    #[serde(default)]
    pub restarts: i64,
    /// A number that stands for the set of pods that are not terminating (a digest of their UIDs,
    /// not a count): it changes when a pod is replaced, which the restart sum can miss. `None`
    /// where it was not computed. The outcome verdict compares it between samples.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pod_set: Option<i64>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct WorkloadFacts {
    pub kind: TargetKind,
    pub namespace: String,
    pub name: String,
    pub uid: String,
    pub generation: i64,
    pub observed_generation: Option<i64>,
    /// `spec.replicas` (DaemonSet: desired number scheduled).
    pub desired: i64,
    pub ready: i64,
    pub updated: i64,
    pub available: i64,
    /// The `Available` condition (Deployment); `None` where the kind has none.
    pub available_condition: Option<bool>,
    pub rollout: RolloutState,
    /// When the last rollout completed (for `rollout.settle`), if known.
    pub rollout_completed_at: Option<UnixMillis>,
    pub paused: bool,
    /// `deployment.kubernetes.io/revision` of the Deployment.
    pub revision: Option<i64>,
    /// ReplicaSet history, filled when asked for (rollback); the current revision included.
    pub history: Vec<RevisionInfo>,
    pub revision_history_limit: Option<i64>,
    /// The pod template's `pod-template-hash` of the current ReplicaSet, if known.
    pub current_template_hash: Option<String>,
    /// `spec.template.metadata.annotations` exists (the restart patch adds the map otherwise).
    pub template_has_annotations: bool,
    /// The current `kubectl.kubernetes.io/restartedAt` value, for interrupted-restart recovery.
    pub restarted_at: Option<String>,
    pub problems: PodProblems,
    pub hpa: bool,
    pub gitops: GitopsOwner,
    pub pdbs: Vec<PdbFacts>,
    /// `spec.updateStrategy.type: OnDelete` (StatefulSet, DaemonSet): a template change replaces no
    /// pod until someone deletes it.
    #[serde(default)]
    pub on_delete: bool,
    /// StatefulSet `spec.updateStrategy.rollingUpdate.partition`: pods with a lower ordinal keep the
    /// old template. 0 for the other kinds.
    #[serde(default)]
    pub partition: i64,
    /// StatefulSet with `podManagementPolicy: OrderedReady` (the default): the controller acts on no
    /// pod past the first one that is not ready, so a rolling update does not start while one is not.
    #[serde(default)]
    pub ordered_ready: bool,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub enum PodOwner {
    /// The top-level controller reached through controller ownerReferences.
    Workload {
        kind: OwnerKind,
        name: String,
        uid: String,
    },
    /// Owned by a Job, by something else, or by nothing.
    Unmanaged,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub enum OwnerKind {
    Deployment,
    StatefulSet,
    DaemonSet,
    ReplicaSet,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct PodFacts {
    pub namespace: String,
    pub name: String,
    pub uid: String,
    pub ip: Option<String>,
    pub ready: bool,
    pub problems: PodProblems,
    pub owner: PodOwner,
    /// The owning workload's facts (for rollout suppression and the blast radius), when managed.
    pub owner_facts: Option<Box<WorkloadFacts>>,
    /// Every budget whose selector matches the pod.
    pub pdbs: Vec<PdbFacts>,
    /// terminate_db_connections: what Guard measured on the database the pod runs. `None` when the
    /// snapshot was not asked to measure it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub db: Option<DbRead>,
}

/// A measurement of a registered PostgreSQL instance, taken by Guard itself over the PostgreSQL
/// protocol: client backends (Guard's own connection excluded) and the `max_connections` setting.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "state")]
pub enum DbRead {
    Measured {
        connections: i64,
        max_connections: i64,
    },
    /// Guard could not measure. `reason` is one of Guard's own codes (`unreachable`, `timeout`,
    /// `credentials_unreadable`, `tls_refused`, `tls_verification_failed`, `tls_failed`,
    /// `password_method_refused`, `guard_role_superuser`, `too_many_connections`, `rejected`,
    /// `broken`; API.md section 6), never text the server sent.
    Unmeasured { reason: String },
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct NodeFacts {
    pub name: String,
    pub uid: String,
    pub resource_version: String,
    pub unschedulable: bool,
    pub ready: bool,
    pub pressure: bool,
    pub control_plane: bool,
    /// The node carries a `NoSchedule` or `NoExecute` taint: general workloads cannot land on it, so
    /// it is not counted among the schedulable workers.
    #[serde(default)]
    pub tainted: bool,
    /// Guard's cordon annotation `guard.odys.dev/cordoned-by` (an action id), counted only while
    /// Guard's field manager alone owns `spec.unschedulable` (`kubectl cordon` and `uncordon` take the
    /// field over and leave the annotation). `None` otherwise.
    pub cordoned_by_guard: Option<String>,
    /// Cluster-wide counts for the node blast radius.
    pub cordoned_nodes: i64,
    pub schedulable_workers: i64,
    pub guard_cordoned_nodes: i64,
}

/// The STOP ConfigMap as read at submit and at commit. Unreadable counts as engaged.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum StopRead {
    Absent,
    Present,
    Unreadable,
}
