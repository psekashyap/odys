//! An in-memory cluster for unit, engine and red-team tests. Holds workloads, pods and nodes as typed
//! facts, applies mutations to them, and can be scripted to fail (timeouts, 403, 409, 5xx, unreadable
//! STOP ConfigMap, incomplete snapshots).

use crate::{Anchor, Cluster, ClusterError, ExecCtx, SelfCheckReport};
use async_trait::async_trait;
use guard_audit::AnchorHead;
use guard_core::action::Target;
use guard_core::health::HealthSnapshot;
use guard_core::mutation::{DryRunAnswer, ExecResult, Mutation};
use guard_core::snapshot::{SnapshotRequest, SnapshotResult, StopRead};
use std::sync::Mutex;

/// Scripted state of the fake cluster. Fields are public so tests can arrange any situation.
#[derive(Debug, Default)]
pub struct FakeState {
    // lane kube: namespaces, workloads, pods, nodes, stop configmap, scripted failures, executed log.
}

#[derive(Debug, Default)]
pub struct FakeCluster {
    pub state: Mutex<FakeState>,
}

#[async_trait]
impl Cluster for FakeCluster {
    async fn cluster_uid(&self) -> Result<String, ClusterError> {
        Ok("fake-cluster-uid".to_string())
    }
    async fn snapshot(&self, req: &SnapshotRequest) -> SnapshotResult {
        let _ = req;
        unimplemented!("lane kube: fake snapshot")
    }
    async fn read_stop(&self, configmap: &str) -> StopRead {
        let _ = configmap;
        unimplemented!("lane kube: fake stop")
    }
    async fn execute(&self, mutation: &Mutation, ctx: &ExecCtx) -> ExecResult {
        let _ = (mutation, ctx);
        unimplemented!("lane kube: fake execute")
    }
    async fn dry_run(&self, mutation: &Mutation, ctx: &ExecCtx) -> DryRunAnswer {
        let _ = (mutation, ctx);
        unimplemented!("lane kube: fake dry run")
    }
    async fn sample(&self, target: &Target) -> Result<Option<HealthSnapshot>, ClusterError> {
        let _ = target;
        unimplemented!("lane kube: fake sample")
    }
    async fn observe_interrupted(&self, mutation: &Mutation) -> Option<serde_json::Value> {
        let _ = mutation;
        None
    }
    async fn self_check(&self, _guard_namespace: &str, _allowed: &[String]) -> SelfCheckReport {
        SelfCheckReport::default()
    }
    async fn publish_event(&self, _guard_namespace: &str, _reason: &str, _message: &str) {}
}

/// An anchor in memory, with a switch to make writes fail (for anchor tests).
#[derive(Debug, Default)]
pub struct FakeAnchor {
    pub head: Mutex<Option<AnchorHead>>,
    pub fail_writes: Mutex<bool>,
}

#[async_trait]
impl Anchor for FakeAnchor {
    fn kind(&self) -> &'static str {
        "configmap"
    }
    async fn read(&self) -> Result<Option<AnchorHead>, ClusterError> {
        Ok(self
            .head
            .lock()
            .map_err(|_| ClusterError::Api("poisoned".into()))?
            .clone())
    }
    async fn write(&self, head: &AnchorHead) -> Result<(), ClusterError> {
        if *self
            .fail_writes
            .lock()
            .map_err(|_| ClusterError::Api("poisoned".into()))?
        {
            return Err(ClusterError::Timeout);
        }
        let mut h = self
            .head
            .lock()
            .map_err(|_| ClusterError::Api("poisoned".into()))?;
        if h.as_ref().is_none_or(|cur| cur.seq <= head.seq) {
            *h = Some(head.clone());
        }
        Ok(())
    }
}
