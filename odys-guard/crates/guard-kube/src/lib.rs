//! Everything Guard does to and reads from the Kubernetes API, behind the [`Cluster`] and [`Anchor`]
//! traits, with [`fake::FakeCluster`] for tests. The kernel never sees this crate; the server's engine
//! calls it and passes typed facts to the kernel.

pub mod anchor;
mod convert;
pub mod fake;
pub mod kube_cluster;
pub mod model;
pub mod nodes;
pub mod observe;
pub mod postgres;
pub mod rbac;
pub mod results;
mod selfcheck;
mod wire;

use async_trait::async_trait;
use guard_audit::AnchorHead;
use guard_core::action::Target;
use guard_core::health::HealthSnapshot;
use guard_core::mutation::{DryRunAnswer, ExecResult, Mutation};
use guard_core::snapshot::{SnapshotRequest, SnapshotResult, StopRead};
use std::time::Duration;

/// Timeouts that bound the action lock (DESIGN.md section 8).
pub const SNAPSHOT_TIMEOUT: Duration = Duration::from_secs(5);
pub const ANCHOR_TIMEOUT: Duration = Duration::from_secs(5);
pub const EXECUTOR_TIMEOUT: Duration = Duration::from_secs(15);

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ClusterError {
    #[error("kubernetes API error: {0}")]
    Api(String),
    #[error("timed out")]
    Timeout,
}

/// Identification of every request: `odys-guard/<version> (<action id>)`.
#[derive(Clone, Debug, Default)]
pub struct ExecCtx {
    pub action_id: Option<String>,
}

/// The result of Guard's start-up permission self-check (DESIGN.md section 8).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SelfCheckReport {
    /// Things Guard must never be able to do but can (`get secrets`, `create pods/exec`, ...).
    pub forbidden_allowed: Vec<String>,
    /// Differences between the rules Guard holds and what the chart should have granted.
    pub unexpected: Vec<String>,
    pub missing: Vec<String>,
    /// What the check could not establish, which does not make it fail: a rules review answered
    /// `incomplete`, so that a webhook authorizer's extra grants cannot be listed (ADM-8).
    pub warnings: Vec<String>,
}

impl SelfCheckReport {
    pub fn is_clean(&self) -> bool {
        self.forbidden_allowed.is_empty() && self.unexpected.is_empty() && self.missing.is_empty()
    }
}

#[async_trait]
pub trait Cluster: Send + Sync {
    /// UID of the `kube-system` namespace: the `cluster` of the action hash.
    async fn cluster_uid(&self) -> Result<String, ClusterError>;

    /// Read the target and its surroundings (namespace, owners, pods, PDBs, HPA, GitOps markers, history).
    /// Bounded by [`SNAPSHOT_TIMEOUT`]; any read error makes the result `Incomplete`.
    async fn snapshot(&self, req: &SnapshotRequest) -> SnapshotResult;

    /// `get` of the STOP ConfigMap in Guard's namespace, never cached. Unreadable is not absent.
    async fn read_stop(&self, configmap: &str) -> StopRead;

    /// Send one mutation, pinned as DESIGN.md section 8 says, under [`EXECUTOR_TIMEOUT`] for all attempts.
    /// The client's own retries are off; the only repeat is a 409 on a `resourceVersion` pin, at most three
    /// attempts. Never repeats a request whose result is unknown.
    async fn execute(&self, mutation: &Mutation, ctx: &ExecCtx) -> ExecResult;

    /// The same request with `dryRun=All` (outside the action lock).
    async fn dry_run(&self, mutation: &Mutation, ctx: &ExecCtx) -> DryRunAnswer;

    /// One outcome sample of a target: `Ok(None)` when it is gone.
    async fn sample(&self, target: &Target) -> Result<Option<HealthSnapshot>, ClusterError>;

    /// One outcome sample of the database a `terminate_db_connections` acted on (`mutation` is its
    /// `TerminateDb`): its connection count, `Ok(None)` when the pod is gone or is another pod now.
    async fn sample_database(
        &self,
        mutation: &Mutation,
    ) -> Result<Option<HealthSnapshot>, ClusterError> {
        let _ = mutation;
        Err(ClusterError::Api(
            "this cluster does not sample databases".into(),
        ))
    }

    /// What can be observed about an interrupted mutation (for a restart: whether `restartedAt` holds the
    /// recorded value; for a cordon: Guard's annotation).
    async fn observe_interrupted(&self, mutation: &Mutation) -> Option<serde_json::Value>;

    /// SelfSubjectAccessReviews and SelfSubjectRulesReviews (DESIGN.md section 8).
    async fn self_check(
        &self,
        guard_namespace: &str,
        allowed_namespaces: &[String],
    ) -> SelfCheckReport;

    /// Publish the audit head as a Kubernetes Event in Guard's namespace (best effort).
    async fn publish_event(&self, guard_namespace: &str, reason: &str, message: &str);
}

/// The in-cluster head anchor (DESIGN.md section 7): the `guard-anchor` ConfigMap holding `{seq, hash}`.
#[async_trait]
pub trait Anchor: Send + Sync {
    /// `none` or `configmap`.
    fn kind(&self) -> &'static str;
    /// The head the anchor names; `Ok(None)` when empty.
    async fn read(&self) -> Result<Option<AnchorHead>, ClusterError>;
    /// Move the anchor forward to `head` (never backwards), under [`ANCHOR_TIMEOUT`]. A write with no
    /// definite answer is followed by a read-back before it counts as failed.
    async fn write(&self, head: &AnchorHead) -> Result<(), ClusterError>;
    /// `guard audit accept-loss` only: replace the head `expected` (what the anchor held when recovery
    /// began; `None` for empty) by `head`, also when `head` is lower: the one write that may move the
    /// anchor back. Fails, changing nothing, if the anchor no longer holds `expected`. The same timeout
    /// and read-back as [`Anchor::write`].
    async fn reset(
        &self,
        expected: Option<&AnchorHead>,
        head: &AnchorHead,
    ) -> Result<(), ClusterError>;
}

/// `audit.anchor: none`: every record counts as confirmed once fsynced.
pub struct NoAnchor;

#[async_trait]
impl Anchor for NoAnchor {
    fn kind(&self) -> &'static str {
        "none"
    }
    async fn read(&self) -> Result<Option<AnchorHead>, ClusterError> {
        Ok(None)
    }
    async fn write(&self, _head: &AnchorHead) -> Result<(), ClusterError> {
        Ok(())
    }
    async fn reset(
        &self,
        _expected: Option<&AnchorHead>,
        _head: &AnchorHead,
    ) -> Result<(), ClusterError> {
        Ok(())
    }
}

pub fn user_agent(action_id: Option<&str>) -> String {
    match action_id {
        Some(id) => format!("odys-guard/{} ({id})", guard_core::GUARD_VERSION),
        None => format!("odys-guard/{}", guard_core::GUARD_VERSION),
    }
}
