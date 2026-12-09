//! An in-memory cluster for unit, engine and red-team tests. Holds namespaces, Deployments, ReplicaSets,
//! StatefulSets, DaemonSets, pods, PodDisruptionBudgets and autoscalers as the same reduced objects the
//! real reader produces
//! (`crate::model`), so snapshots are built by the same code. Mutations are checked against their pins
//! the way the API server checks them and are then applied. It can be scripted to fail (timeouts, 403,
//! 409, 429, 5xx, slow answers, unreadable STOP ConfigMap, incomplete snapshots) and to change a
//! workload's health after a number of samples. Everything is deterministic: UIDs come from a counter
//! and the clock is `FakeState::now`.

use crate::model::{
    self, DaemonSetObs, DeploymentObs, HpaObs, NamespaceObs, OwnerRef, PdbObs, PodObs,
    ProgressingObs, ReplicaSetObs, ResolvedOwner, Selector, StatefulSetObs, Surroundings,
    WorkloadMeta,
};
use crate::{
    Anchor, Cluster, ClusterError, EXECUTOR_TIMEOUT, ExecCtx, SNAPSHOT_TIMEOUT, SelfCheckReport,
};
use async_trait::async_trait;
use guard_audit::AnchorHead;
use guard_core::UnixMillis;
use guard_core::action::{Target, TargetKind};
use guard_core::health::HealthSnapshot;
use guard_core::mutation::{
    CORDON_ANNOTATION, DryRunAnswer, ExecResult, FIELD_MANAGER, Mutation, RESTARTED_AT,
};
use guard_core::snapshot::{
    GitopsDetect, NamespaceState, PodProblems, Snapshot, SnapshotRequest, SnapshotResult, StopRead,
    TargetState,
};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet, VecDeque};
use std::sync::{Mutex, MutexGuard, PoisonError};
use std::time::Duration;

/// The revision the fake's StatefulSet and DaemonSet pods of the current template carry.
const UPDATE_REVISION: &str = "2";

/// Which trait method a scripted fault applies to.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum FakeOp {
    Any,
    ClusterUid,
    Snapshot,
    ReadStop,
    Execute,
    DryRun,
    Sample,
    Observe,
}

/// A scripted answer for the next call of an operation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Fault {
    /// No answer within the operation's timeout. For `Execute` the mutation is not applied.
    Timeout,
    /// No answer within the timeout, but the mutation landed (the request reached the API server).
    TimeoutLanded,
    /// Answer after this delay, then behave normally (bounded by the operation's timeout; past it, a
    /// slow `Execute` lands and reports a timeout).
    Slow(Duration),
    /// HTTP 403.
    Forbidden,
    /// HTTP 409.
    Conflict,
    /// HTTP 429 with a DisruptionBudget cause.
    PdbRefused,
    /// HTTP 429 without one.
    RateLimited,
    /// Any other HTTP status (a 5xx is indeterminate for `Execute`).
    Status(u16),
    /// A 5xx after which the mutation did land.
    ServerErrorLanded,
    /// No connection could be opened.
    Unreachable,
}

/// A workload health change that the fake's "controller" applies after some samples.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum HealthChange {
    /// Rollout complete: every replica ready, updated and available.
    Healthy,
    /// Every pod crash-looping and not ready.
    CrashLooping,
    /// `ProgressDeadlineExceeded` (Deployment); for a StatefulSet or DaemonSet, an update left pending
    /// with every pod crash-looping.
    Stalled,
    /// A node's `Ready` condition turns false (nodes only; see [`FakeState::after_node_samples`]).
    NodeNotReady,
    /// A node's `Ready` condition turns true again.
    NodeReady,
}

/// A node as the fake API server holds it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FakeNode {
    pub name: String,
    pub uid: String,
    pub resource_version: u64,
    pub unschedulable: bool,
    pub ready: bool,
    pub pressure: bool,
    pub labels: BTreeMap<String, String>,
    pub annotations: BTreeMap<String, String>,
    /// `(key, effect)` of each taint.
    pub taints: Vec<(String, String)>,
    /// The field managers that own `spec.unschedulable` (the API server's `managedFields`).
    pub unschedulable_managers: Vec<String>,
}

impl FakeNode {
    /// The node as the real reader reduces it.
    pub fn obs(&self) -> crate::nodes::NodeObs {
        crate::nodes::NodeObs {
            name: self.name.clone(),
            uid: self.uid.clone(),
            resource_version: self.resource_version.to_string(),
            unschedulable: self.unschedulable,
            ready: self.ready,
            pressure: self.pressure,
            control_plane: crate::nodes::CONTROL_PLANE_LABELS
                .iter()
                .any(|l| self.labels.contains_key(*l)),
            tainted: self
                .taints
                .iter()
                .any(|(_, e)| e == "NoSchedule" || e == "NoExecute"),
            cordoned_by: crate::nodes::guard_cordon(
                self.annotations.get(CORDON_ANNOTATION).map(String::as_str),
                &self.unschedulable_managers,
            ),
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HealthTransition {
    pub namespace: String,
    pub name: String,
    /// Applied before the sample whose ordinal (1-based) is greater than this.
    pub after_samples: u32,
    pub change: HealthChange,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FakeEvent {
    pub namespace: String,
    pub reason: String,
    pub message: String,
}

/// Scripted state of the fake cluster. Fields are public so tests can arrange any situation.
#[derive(Debug)]
pub struct FakeState {
    pub cluster_uid: String,
    /// The fake's clock (`read_at` of snapshots, condition times).
    pub now: UnixMillis,
    pub namespaces: BTreeMap<String, NamespaceObs>,
    pub deployments: Vec<DeploymentObs>,
    pub replicasets: Vec<ReplicaSetObs>,
    pub statefulsets: Vec<StatefulSetObs>,
    pub daemonsets: Vec<DaemonSetObs>,
    pub pods: Vec<PodObs>,
    pub pdbs: Vec<PdbObs>,
    pub hpas: Vec<HpaObs>,
    /// STOP ConfigMaps that exist in Guard's namespace.
    pub stop_configmaps: BTreeSet<String>,
    /// Faults for the next calls, consumed in order by the first call whose operation matches.
    pub faults: VecDeque<(FakeOp, Fault)>,
    pub transitions: Vec<HealthTransition>,
    /// Samples taken per target key.
    pub samples: BTreeMap<String, u32>,
    /// Every `execute` call and what it answered.
    pub executed: Vec<(Mutation, ExecResult)>,
    pub dry_runs: Vec<(Mutation, DryRunAnswer)>,
    pub events: Vec<FakeEvent>,
    pub self_check: SelfCheckReport,
    /// PostgreSQL instances, each in one pod (terminate_db_connections).
    pub databases: Vec<FakeDb>,
    /// Snapshots that measured a database (each is a connection the real reader would open).
    pub db_measurements: u32,
    /// Nodes (cluster-scoped).
    pub nodes: Vec<FakeNode>,
    /// Per node: how many of the next node patches find the resourceVersion moved just before they
    /// land (a status update racing each attempt).
    pub touch_on_patch: BTreeMap<String, u32>,
    next_uid: u64,
    /// The fake's etcd revision: the resourceVersion of the next node write.
    next_rv: u64,
}

/// A PostgreSQL instance in a pod: its sessions and how it answers Guard.
#[derive(Clone, Debug)]
pub struct FakeDb {
    pub namespace: String,
    pub pod: String,
    pub max_connections: i64,
    /// Guard's role on this server (`current_user`).
    pub guard_user: String,
    pub backends: Vec<crate::postgres::Backend>,
    /// When set, connecting fails this way (TLS, password method, ...); nothing is sent.
    pub refuse: Option<crate::postgres::DbFailure>,
}

impl Default for FakeState {
    fn default() -> Self {
        FakeState {
            cluster_uid: "fake-cluster-uid".to_string(),
            now: UnixMillis(1_765_000_000_000),
            namespaces: BTreeMap::new(),
            deployments: Vec::new(),
            replicasets: Vec::new(),
            statefulsets: Vec::new(),
            daemonsets: Vec::new(),
            pods: Vec::new(),
            pdbs: Vec::new(),
            hpas: Vec::new(),
            stop_configmaps: BTreeSet::new(),
            faults: VecDeque::new(),
            transitions: Vec::new(),
            samples: BTreeMap::new(),
            executed: Vec::new(),
            dry_runs: Vec::new(),
            events: Vec::new(),
            self_check: SelfCheckReport::default(),
            databases: Vec::new(),
            db_measurements: 0,
            nodes: Vec::new(),
            touch_on_patch: BTreeMap::new(),
            next_uid: 0,
            next_rv: 1000,
        }
    }
}

// ---- nodes ----

impl FakeState {
    fn bump_rv(&mut self) -> u64 {
        self.next_rv += 1;
        self.next_rv
    }

    /// A ready, schedulable node (a control-plane node when `control_plane`). Returns its UID.
    pub fn add_node(&mut self, name: &str, control_plane: bool) -> String {
        let uid = self.new_uid();
        let rv = self.bump_rv();
        let mut labels = BTreeMap::new();
        labels.insert("kubernetes.io/hostname".to_string(), name.to_string());
        if control_plane {
            labels.insert(
                crate::nodes::CONTROL_PLANE_LABELS[0].to_string(),
                String::new(),
            );
        }
        self.nodes.push(FakeNode {
            name: name.to_string(),
            uid: uid.clone(),
            resource_version: rv,
            unschedulable: false,
            ready: true,
            pressure: false,
            labels,
            annotations: BTreeMap::new(),
            taints: Vec::new(),
            unschedulable_managers: Vec::new(),
        });
        uid
    }

    pub fn node(&self, name: &str) -> Option<&FakeNode> {
        self.nodes.iter().find(|n| n.name == name)
    }

    /// The node, for a change; every change through here moves its resourceVersion.
    pub fn node_mut(&mut self, name: &str) -> Option<&mut FakeNode> {
        let rv = self.bump_rv();
        let n = self.nodes.iter_mut().find(|n| n.name == name)?;
        n.resource_version = rv;
        Some(n)
    }

    /// A status update: only the resourceVersion moves.
    pub fn touch_node(&mut self, name: &str) {
        let _ = self.node_mut(name);
    }

    /// The next `n` patches of the node each find its resourceVersion moved just before they land.
    pub fn touch_on_patch(&mut self, name: &str, n: u32) {
        self.touch_on_patch.insert(name.to_string(), n);
    }

    /// Cordon or uncordon by someone else, who also sets Guard's annotation to `annotation` or removes
    /// it. `spec.unschedulable` becomes that someone's (field manager `kubectl-cordon` or
    /// `kubectl-uncordon`).
    pub fn set_unschedulable(&mut self, name: &str, unschedulable: bool, annotation: Option<&str>) {
        let manager = if unschedulable {
            "kubectl-cordon"
        } else {
            "kubectl-uncordon"
        };
        self.write_unschedulable(name, unschedulable, annotation, manager);
    }

    /// `kubectl cordon` (`true`) or `kubectl uncordon` (`false`): the field and its owner change, the
    /// annotations stay as they are.
    pub fn kubectl_set_unschedulable(&mut self, name: &str, unschedulable: bool) {
        let annotation = self
            .node(name)
            .and_then(|n| n.annotations.get(CORDON_ANNOTATION).cloned());
        self.set_unschedulable(name, unschedulable, annotation.as_deref());
    }

    /// What Guard's node patch leaves: the field (owned by Guard's field manager) and, for a cordon,
    /// the annotation with the action id (removed for an uncordon).
    pub fn guard_set_unschedulable(&mut self, name: &str, unschedulable: bool, action_id: &str) {
        let annotation = unschedulable.then_some(action_id);
        self.write_unschedulable(name, unschedulable, annotation, FIELD_MANAGER);
    }

    fn write_unschedulable(
        &mut self,
        name: &str,
        unschedulable: bool,
        annotation: Option<&str>,
        manager: &str,
    ) {
        if let Some(n) = self.node_mut(name) {
            if n.unschedulable != unschedulable || n.unschedulable_managers.is_empty() {
                n.unschedulable_managers = vec![manager.to_string()];
            }
            n.unschedulable = unschedulable;
            match annotation {
                Some(a) => {
                    n.annotations
                        .insert(CORDON_ANNOTATION.to_string(), a.to_string());
                }
                None => {
                    n.annotations.remove(CORDON_ANNOTATION);
                }
            }
        }
    }

    /// Delete and re-create the node under the same name: a new UID. Returns it.
    pub fn recreate_node(&mut self, name: &str) -> String {
        let uid = self.new_uid();
        if let Some(n) = self.node_mut(name) {
            n.uid = uid.clone();
            n.unschedulable = false;
            n.annotations.clear();
            n.unschedulable_managers.clear();
        }
        uid
    }

    /// Apply `change` (`NodeNotReady` or `NodeReady`) to the node before its sample number `n + 1`.
    pub fn after_node_samples(&mut self, name: &str, n: u32, change: HealthChange) {
        self.after_samples("", name, n, change);
    }

    fn node_facts(&self, name: &str) -> Option<guard_core::snapshot::NodeFacts> {
        let all: Vec<crate::nodes::NodeObs> = self.nodes.iter().map(FakeNode::obs).collect();
        let target = all.iter().find(|n| n.name == name)?;
        Some(crate::nodes::facts(target, &all))
    }

    /// The node patch as the real executor sends it: pinned by UID and resourceVersion, and after a
    /// 409 sent again (at most three attempts in all) while the node is still as Guard read it.
    fn patch_node(&mut self, m: &Mutation, apply: bool) -> (Answer, u32) {
        let Mutation::SetUnschedulable {
            node,
            resource_version,
            unschedulable,
            action_id,
            uid,
            ..
        } = m
        else {
            return (Answer::Unsupported, 1);
        };
        let mut rv = resource_version.clone();
        let mut attempt = 1;
        loop {
            if apply
                && let Some(left) = self.touch_on_patch.get_mut(node.as_str())
                && *left > 0
            {
                *left -= 1;
                self.touch_node(node);
            }
            let Some(n) = self.node(node).cloned() else {
                return (Answer::Status(404, "NotFound", vec![]), attempt);
            };
            if n.uid != *uid {
                // As the API server: another UID in a merge patch is 422 Invalid, which a re-read
                // shows to be another node (a conflict).
                return (Answer::TestFailed, attempt);
            }
            if n.resource_version.to_string() != rv {
                let obs = n.obs();
                if attempt < crate::nodes::MAX_ATTEMPTS && crate::nodes::still_as_read(m, &obs) {
                    attempt += 1;
                    rv = obs.resource_version;
                    continue;
                }
                return (Answer::Status(409, "Conflict", vec![]), attempt);
            }
            if apply {
                self.guard_set_unschedulable(node, *unschedulable, action_id);
            }
            return (Answer::Ok(200), attempt);
        }
    }
}

impl FakeState {
    pub fn new_uid(&mut self) -> String {
        self.next_uid += 1;
        format!("00000000-0000-4000-8000-{:012}", self.next_uid)
    }

    pub fn add_namespace(&mut self, name: &str) {
        let uid = self.new_uid();
        self.namespaces.insert(
            name.to_string(),
            NamespaceObs {
                name: name.to_string(),
                uid,
                terminating: false,
            },
        );
    }

    /// A healthy Deployment at revision 1 with `replicas` ready pods (namespace created if missing).
    /// Returns its UID.
    pub fn add_deployment(&mut self, namespace: &str, name: &str, replicas: i64) -> String {
        if !self.namespaces.contains_key(namespace) {
            self.add_namespace(namespace);
        }
        let uid = self.new_uid();
        let template = json!({
            "metadata": {"labels": {"app": name}},
            "spec": {"containers": [{"name": "main", "image": "registry.example/app:1"}]}
        });
        self.deployments.push(DeploymentObs {
            namespace: namespace.to_string(),
            name: name.to_string(),
            uid: uid.clone(),
            generation: 1,
            observed_generation: Some(1),
            replicas,
            status_replicas: replicas,
            ready: replicas,
            updated: replicas,
            available: replicas,
            available_condition: Some(true),
            progressing: Some(ProgressingObs {
                status: true,
                reason: "NewReplicaSetAvailable".to_string(),
                last_update: Some(self.now.saturating_sub(guard_core::Dur(3_600_000))),
            }),
            paused: false,
            revision: None,
            revision_history_limit: Some(10),
            selector: Selector::labels(&[("app", name)]),
            template,
            labels: BTreeMap::new(),
            annotations: BTreeMap::new(),
            managers: vec!["kubectl-create".to_string()],
        });
        self.controller_sync(namespace, name);
        self.regenerate_pods(namespace, name, true, PodProblems::default());
        uid
    }

    pub fn deployment_mut(&mut self, namespace: &str, name: &str) -> Option<&mut DeploymentObs> {
        self.deployments
            .iter_mut()
            .find(|d| d.namespace == namespace && d.name == name)
    }

    pub fn deployment(&self, namespace: &str, name: &str) -> Option<&DeploymentObs> {
        self.deployments
            .iter()
            .find(|d| d.namespace == namespace && d.name == name)
    }

    /// The pods currently owned by the Deployment (or else the StatefulSet or DaemonSet), by name.
    pub fn pods_of(&self, namespace: &str, name: &str) -> Vec<String> {
        let Some(d) = self.deployment(namespace, name) else {
            return match self.template_workload(namespace, name) {
                Some((kind, m)) => self
                    .pods
                    .iter()
                    .filter(|p| controlled_by(p, kind, &m.uid))
                    .map(|p| p.name.clone())
                    .collect(),
                None => Vec::new(),
            };
        };
        let owned: Vec<String> = model::owned_replicasets(d, &self.replicasets)
            .iter()
            .map(|rs| rs.uid.clone())
            .collect();
        self.pods
            .iter()
            .filter(|p| {
                p.namespace == namespace
                    && p.controller
                        .as_ref()
                        .is_some_and(|o| owned.contains(&o.uid))
            })
            .map(|p| p.name.clone())
            .collect()
    }

    pub fn pod_mut(&mut self, namespace: &str, name: &str) -> Option<&mut PodObs> {
        self.pods
            .iter_mut()
            .find(|p| p.namespace == namespace && p.name == name)
    }

    /// A PodDisruptionBudget on `app=<app>` with the given headroom (status current).
    pub fn add_pdb(&mut self, namespace: &str, name: &str, app: &str, disruptions_allowed: i64) {
        self.pdbs.push(PdbObs {
            namespace: namespace.to_string(),
            name: name.to_string(),
            selector: Some(Selector::labels(&[("app", app)])),
            min_available: Some(guard_core::snapshot::IntOrPercent::Int(1)),
            max_unavailable: None,
            disruptions_allowed,
            current_healthy: 1 + disruptions_allowed,
            desired_healthy: 1,
            generation: 1,
            observed_generation: Some(1),
            sync_failed: false,
        });
    }

    fn meta(&mut self, namespace: &str, name: &str) -> WorkloadMeta {
        if !self.namespaces.contains_key(namespace) {
            self.add_namespace(namespace);
        }
        WorkloadMeta {
            namespace: namespace.to_string(),
            name: name.to_string(),
            uid: self.new_uid(),
            generation: 1,
            observed_generation: Some(1),
            selector: Selector::labels(&[("app", name)]),
            template: json!({
                "metadata": {"labels": {"app": name}},
                "spec": {"containers": [{"name": "main", "image": "registry.example/app:1"}]}
            }),
            labels: BTreeMap::new(),
            annotations: BTreeMap::new(),
            managers: vec!["kubectl-create".to_string()],
        }
    }

    /// A healthy StatefulSet (RollingUpdate, Parallel pod management) with `replicas` ready pods
    /// `<name>-0`.. created an hour ago (namespace created if missing). Returns its UID.
    pub fn add_statefulset(&mut self, namespace: &str, name: &str, replicas: i64) -> String {
        let meta = self.meta(namespace, name);
        let uid = meta.uid.clone();
        self.statefulsets.push(StatefulSetObs {
            meta,
            replicas,
            status_replicas: replicas,
            ready: replicas,
            updated: replicas,
            available: replicas,
            on_delete: false,
            partition: 0,
            ordered_ready: false,
            update_revision: Some(format!("{name}-{UPDATE_REVISION}")),
        });
        self.regenerate_template_pods(namespace, name, true, replicas, PodProblems::default());
        self.age_pods_of(namespace, name);
        uid
    }

    /// A healthy DaemonSet (RollingUpdate) running on `nodes` nodes, pods created an hour ago.
    pub fn add_daemonset(&mut self, namespace: &str, name: &str, nodes: i64) -> String {
        let mut meta = self.meta(namespace, name);
        meta.annotations.insert(
            model::TEMPLATE_GENERATION_ANNOTATION.to_string(),
            UPDATE_REVISION.to_string(),
        );
        let uid = meta.uid.clone();
        self.daemonsets.push(DaemonSetObs {
            meta,
            desired: nodes,
            ready: nodes,
            updated: nodes,
            available: nodes,
            on_delete: false,
        });
        self.regenerate_template_pods(namespace, name, true, nodes, PodProblems::default());
        self.age_pods_of(namespace, name);
        uid
    }

    /// A PostgreSQL StatefulSet `name` with one pod and no sessions; returns the pod's name.
    pub fn add_database(&mut self, namespace: &str, name: &str, max_connections: i64) -> String {
        self.add_statefulset(namespace, name, 1);
        let pod = format!("{name}-0");
        self.databases.push(FakeDb {
            namespace: namespace.to_string(),
            pod: pod.clone(),
            max_connections,
            guard_user: "guard".to_string(),
            backends: Vec::new(),
            refuse: None,
        });
        pod
    }

    pub fn database_mut(&mut self, namespace: &str, pod: &str) -> Option<&mut FakeDb> {
        self.databases
            .iter_mut()
            .find(|d| d.namespace == namespace && d.pod == pod)
    }

    fn database(&self, namespace: &str, pod: &str) -> Option<&FakeDb> {
        self.databases
            .iter()
            .find(|d| d.namespace == namespace && d.pod == pod)
    }

    /// What Guard would measure on the database in this pod.
    fn measure(&self, namespace: &str, pod: &str) -> guard_core::snapshot::DbRead {
        use guard_core::snapshot::DbRead;
        match self.database(namespace, pod) {
            None => DbRead::Unmeasured {
                reason: crate::postgres::DbFailure::ConnectFailed.code().to_string(),
            },
            Some(FakeDb {
                refuse: Some(f), ..
            }) => DbRead::Unmeasured {
                reason: f.code().to_string(),
            },
            Some(d) => DbRead::Measured {
                connections: i64::try_from(d.backends.iter().filter(|b| b.client).count())
                    .unwrap_or(i64::MAX),
                max_connections: d.max_connections,
            },
        }
    }

    /// `terminate_db_connections`: the pod pins, the connection, then the selection (`apply`: the
    /// termination). The number of backends selected.
    fn terminate_db(
        &mut self,
        m: &Mutation,
        apply: bool,
    ) -> Result<i64, crate::postgres::DbFailure> {
        use crate::postgres::{DbFailure, Selection};
        let Mutation::TerminateDb {
            namespace,
            pod,
            pod_uid,
            pod_ip,
            db,
            params,
        } = m
        else {
            return Err(DbFailure::InvalidSelection);
        };
        let same = self.pods.iter().any(|p| {
            p.namespace == *namespace
                && p.name == *pod
                && p.uid == *pod_uid
                && p.ip.as_deref() == Some(pod_ip.as_str())
        });
        if !same {
            return Err(DbFailure::PodChanged);
        }
        let sel = Selection::new(db, params).map_err(|_| DbFailure::InvalidSelection)?;
        let Some(d) = self.database_mut(namespace, pod) else {
            return Err(DbFailure::ConnectFailed);
        };
        if let Some(f) = &d.refuse {
            return Err(f.clone());
        }
        let picked = sel.pick(&d.backends, &d.guard_user);
        if apply {
            d.backends.retain(|b| !picked.contains(&b.pid));
        }
        Ok(i64::try_from(picked.len()).unwrap_or(i64::MAX))
    }

    pub fn statefulset_mut(&mut self, namespace: &str, name: &str) -> Option<&mut StatefulSetObs> {
        self.statefulsets
            .iter_mut()
            .find(|s| s.meta.namespace == namespace && s.meta.name == name)
    }

    pub fn daemonset_mut(&mut self, namespace: &str, name: &str) -> Option<&mut DaemonSetObs> {
        self.daemonsets
            .iter_mut()
            .find(|d| d.meta.namespace == namespace && d.meta.name == name)
    }

    /// The StatefulSet or DaemonSet of that name, with its kind as an owner reference names it.
    fn template_workload(
        &self,
        namespace: &str,
        name: &str,
    ) -> Option<(&'static str, WorkloadMeta)> {
        let st = self
            .statefulsets
            .iter()
            .find(|s| s.meta.namespace == namespace && s.meta.name == name);
        if let Some(st) = st {
            return Some(("StatefulSet", st.meta.clone()));
        }
        self.daemonsets
            .iter()
            .find(|d| d.meta.namespace == namespace && d.meta.name == name)
            .map(|d| ("DaemonSet", d.meta.clone()))
    }

    fn template_meta_mut(
        &mut self,
        kind: TargetKind,
        ns: &str,
        name: &str,
    ) -> Option<&mut WorkloadMeta> {
        match kind {
            TargetKind::StatefulSet => self.statefulset_mut(ns, name).map(|s| &mut s.meta),
            TargetKind::DaemonSet => self.daemonset_mut(ns, name).map(|d| &mut d.meta),
            _ => None,
        }
    }

    /// The pods of a StatefulSet or DaemonSet now carry a creation time an hour old (a settled
    /// workload).
    pub fn age_pods_of(&mut self, namespace: &str, name: &str) {
        let then = self.now.saturating_sub(guard_core::Dur(3_600_000));
        let Some((kind, m)) = self.template_workload(namespace, name) else {
            return;
        };
        for p in self
            .pods
            .iter_mut()
            .filter(|p| controlled_by(p, kind, &m.uid))
        {
            p.created_at = Some(then);
        }
    }

    /// Replace a StatefulSet's or DaemonSet's pods: `<name>-<ordinal>` for a StatefulSet (the same names
    /// with new UIDs), `<name>-n<i>` for a DaemonSet, created now. The last `updated` pods carry the
    /// update revision (a StatefulSet updates from the highest ordinal down), the others an older one.
    fn regenerate_template_pods(
        &mut self,
        namespace: &str,
        name: &str,
        ready: bool,
        updated: i64,
        problems: PodProblems,
    ) {
        let Some((kind, m)) = self.template_workload(namespace, name) else {
            return;
        };
        let count = match kind {
            "StatefulSet" => self
                .statefulsets
                .iter()
                .find(|s| s.meta.uid == m.uid)
                .map_or(0, |s| s.replicas),
            _ => self
                .daemonsets
                .iter()
                .find(|d| d.meta.uid == m.uid)
                .map_or(0, |d| d.desired),
        };
        self.pods.retain(|p| !controlled_by(p, kind, &m.uid));
        let (rev_label, update_rev) = if kind == "StatefulSet" {
            (
                model::REVISION_HASH_LABEL,
                format!("{name}-{UPDATE_REVISION}"),
            )
        } else {
            (
                model::TEMPLATE_GENERATION_LABEL,
                UPDATE_REVISION.to_string(),
            )
        };
        for i in 0..count.max(0) {
            let uid = self.new_uid();
            let mut labels = m.template_labels();
            let rev = if i >= count - updated {
                update_rev.clone()
            } else {
                format!("{name}-older")
            };
            labels.insert(rev_label.to_string(), rev);
            let pod_name = if kind == "StatefulSet" {
                format!("{name}-{i}")
            } else {
                format!("{name}-n{i}")
            };
            self.pods.push(PodObs {
                namespace: namespace.to_string(),
                name: pod_name,
                uid,
                ip: Some(format!("10.0.1.{}", (i % 250) + 1)),
                labels,
                ready,
                controller: Some(OwnerRef {
                    kind: kind.to_string(),
                    name: name.to_string(),
                    uid: m.uid.clone(),
                }),
                problems: problems.clone(),
                created_at: Some(self.now),
                terminating: false,
            });
        }
    }

    /// Apply a health change to a StatefulSet or DaemonSet and its pods.
    fn apply_template_health(&mut self, namespace: &str, name: &str, change: HealthChange) {
        let crash = PodProblems {
            crashlooping: 1,
            oom_killed_recent: 0,
            restarted_recent: 1,
            not_ready_pods: 0,
            restarts: 0,
            pod_set: None,
        };
        // Ready: all pods or none. Updated: all pods, or for a stalled update only the first one the
        // controller replaced (which crash-loops, as do the others).
        let (ready, all_updated, problems) = match change {
            HealthChange::Healthy => (true, true, PodProblems::default()),
            HealthChange::CrashLooping => (false, true, crash),
            HealthChange::Stalled => (false, false, crash),
            HealthChange::NodeNotReady | HealthChange::NodeReady => return,
        };
        let some = |n: i64| if all_updated { n } else { n.min(1) };
        let updated = if let Some(st) = self.statefulset_mut(namespace, name) {
            st.meta.observed_generation = Some(st.meta.generation);
            st.status_replicas = st.replicas;
            st.ready = if ready { st.replicas } else { 0 };
            st.available = st.ready;
            st.updated = some(st.replicas);
            st.updated
        } else if let Some(d) = self.daemonset_mut(namespace, name) {
            d.meta.observed_generation = Some(d.meta.generation);
            d.ready = if ready { d.desired } else { 0 };
            d.available = d.ready;
            d.updated = some(d.desired);
            d.updated
        } else {
            return;
        };
        self.regenerate_template_pods(namespace, name, ready, updated, problems);
    }

    /// Change the Deployment's spec generation without anything else (breaks a generation pin).
    pub fn bump_generation(&mut self, namespace: &str, name: &str) {
        if let Some(d) = self.deployment_mut(namespace, name) {
            d.generation += 1;
        }
    }

    /// Replace the Deployment's UID, as a delete and re-create would (breaks a UID pin).
    pub fn recreate_deployment(&mut self, namespace: &str, name: &str) -> Option<String> {
        let uid = self.new_uid();
        let d = self.deployment_mut(namespace, name)?;
        let old = std::mem::replace(&mut d.uid, uid.clone());
        for rs in &mut self.replicasets {
            if let Some(o) = rs.controller.as_mut()
                && o.uid == old
            {
                o.uid = uid.clone();
            }
        }
        Some(uid)
    }

    pub fn fail_next(&mut self, op: FakeOp, fault: Fault) {
        self.faults.push_back((op, fault));
    }

    pub fn after_samples(&mut self, namespace: &str, name: &str, n: u32, change: HealthChange) {
        self.transitions.push(HealthTransition {
            namespace: namespace.to_string(),
            name: name.to_string(),
            after_samples: n,
            change,
        });
    }

    fn take_fault(&mut self, op: FakeOp) -> Option<Fault> {
        let i = self
            .faults
            .iter()
            .position(|(o, _)| *o == op || *o == FakeOp::Any)?;
        self.faults.remove(i).map(|(_, f)| f)
    }

    /// What the deployment controller does on a spec change: the ReplicaSet whose template equals the
    /// Deployment's becomes the newest revision (created when none matches).
    fn controller_sync(&mut self, namespace: &str, name: &str) {
        let Some(d) = self.deployment(namespace, name).cloned() else {
            return;
        };
        let template = model::strip_template_hash(d.template.clone());
        let owned: Vec<usize> = self
            .replicasets
            .iter()
            .enumerate()
            .filter(|(_, rs)| {
                rs.namespace == namespace
                    && rs
                        .controller
                        .as_ref()
                        .is_some_and(|o| o.kind == "Deployment" && o.uid == d.uid)
            })
            .map(|(i, _)| i)
            .collect();
        let max_rev = owned
            .iter()
            .filter_map(|&i| self.replicasets[i].revision)
            .max()
            .unwrap_or(0);
        let existing = owned
            .iter()
            .copied()
            .find(|&i| self.replicasets[i].template == template);
        let rev = match existing {
            Some(i) if self.replicasets[i].revision == Some(max_rev) => max_rev,
            Some(i) => {
                self.replicasets[i].revision = Some(max_rev + 1);
                max_rev + 1
            }
            None => {
                let hash = template_hash(&template);
                let uid = self.new_uid();
                self.replicasets.push(ReplicaSetObs {
                    namespace: namespace.to_string(),
                    name: format!("{name}-{hash}"),
                    uid,
                    controller: Some(OwnerRef {
                        kind: "Deployment".to_string(),
                        name: name.to_string(),
                        uid: d.uid.clone(),
                    }),
                    revision: Some(max_rev + 1),
                    template_hash: Some(hash),
                    template,
                    workload: model::ReplicaSetWorkload::default(),
                });
                max_rev + 1
            }
        };
        if let Some(d) = self.deployment_mut(namespace, name) {
            d.revision = Some(rev);
        }
    }

    /// Replace the Deployment's pods by `replicas` pods of its current ReplicaSet.
    fn regenerate_pods(&mut self, namespace: &str, name: &str, ready: bool, problems: PodProblems) {
        let Some(d) = self.deployment(namespace, name).cloned() else {
            return;
        };
        let owned: Vec<ReplicaSetObs> = model::owned_replicasets(&d, &self.replicasets)
            .into_iter()
            .cloned()
            .collect();
        self.pods.retain(|p| {
            !(p.namespace == namespace
                && p.controller
                    .as_ref()
                    .is_some_and(|o| owned.iter().any(|rs| rs.uid == o.uid)))
        });
        let Some(current) = owned
            .iter()
            .find(|rs| rs.revision.is_some() && rs.revision == d.revision)
        else {
            return;
        };
        let mut labels = d.template_labels();
        if let Some(h) = &current.template_hash {
            labels.insert(model::POD_TEMPLATE_HASH.to_string(), h.clone());
        }
        for i in 0..d.replicas.max(0) {
            let uid = self.new_uid();
            self.pods.push(PodObs {
                namespace: namespace.to_string(),
                name: format!("{}-p{i}", current.name),
                uid,
                ip: Some(format!("10.0.0.{}", (i % 250) + 1)),
                labels: labels.clone(),
                ready,
                controller: Some(OwnerRef {
                    kind: "ReplicaSet".to_string(),
                    name: current.name.clone(),
                    uid: current.uid.clone(),
                }),
                problems: problems.clone(),
                created_at: Some(self.now),
                terminating: false,
            });
        }
    }

    /// Apply a health change to a Deployment and its pods.
    pub fn apply_health(&mut self, namespace: &str, name: &str, change: HealthChange) {
        if let HealthChange::NodeNotReady | HealthChange::NodeReady = change {
            if let Some(n) = self.node_mut(name) {
                n.ready = change == HealthChange::NodeReady;
            }
            return;
        }
        let now = self.now;
        let Some(d) = self.deployment_mut(namespace, name) else {
            self.apply_template_health(namespace, name, change);
            return;
        };
        match change {
            HealthChange::Healthy => {
                d.observed_generation = Some(d.generation);
                d.status_replicas = d.replicas;
                d.updated = d.replicas;
                d.ready = d.replicas;
                d.available = d.replicas;
                d.available_condition = Some(true);
                d.progressing = Some(ProgressingObs {
                    status: true,
                    reason: "NewReplicaSetAvailable".to_string(),
                    last_update: Some(now),
                });
                self.regenerate_pods(namespace, name, true, PodProblems::default());
            }
            HealthChange::CrashLooping => {
                d.observed_generation = Some(d.generation);
                d.status_replicas = d.replicas;
                d.updated = d.replicas;
                d.ready = 0;
                d.available = 0;
                d.available_condition = Some(false);
                d.progressing = Some(ProgressingObs {
                    status: true,
                    reason: "ReplicaSetUpdated".to_string(),
                    last_update: Some(now),
                });
                let problems = PodProblems {
                    crashlooping: 1,
                    oom_killed_recent: 0,
                    restarted_recent: 1,
                    not_ready_pods: 0,
                    restarts: 0,
                    pod_set: None,
                };
                self.regenerate_pods(namespace, name, false, problems);
            }
            HealthChange::Stalled => {
                d.observed_generation = Some(d.generation);
                d.ready = 0;
                d.available = 0;
                d.available_condition = Some(false);
                d.progressing = Some(ProgressingObs {
                    status: false,
                    reason: "ProgressDeadlineExceeded".to_string(),
                    last_update: Some(now),
                });
            }
            HealthChange::NodeNotReady | HealthChange::NodeReady => {}
        }
    }

    fn surroundings(&self, namespace: &str) -> Surroundings {
        Surroundings {
            replicasets: self
                .replicasets
                .iter()
                .filter(|r| r.namespace == namespace)
                .cloned()
                .collect(),
            pods: self
                .pods
                .iter()
                .filter(|p| p.namespace == namespace)
                .cloned()
                .collect(),
            pdbs: self
                .pdbs
                .iter()
                .filter(|p| p.namespace == namespace)
                .cloned()
                .collect(),
            hpas: self
                .hpas
                .iter()
                .filter(|h| h.namespace == namespace)
                .cloned()
                .collect(),
        }
    }

    /// The snapshot the real reader would produce for this state.
    pub fn build_snapshot(&self, req: &SnapshotRequest) -> SnapshotResult {
        let t = &req.target;
        if t.kind == TargetKind::Node && t.namespace.is_none() {
            return SnapshotResult::Complete {
                snapshot: Snapshot {
                    read_at: self.now,
                    namespace: None,
                    target: match self.node_facts(&t.name) {
                        Some(n) => TargetState::Node(Box::new(n)),
                        None => TargetState::Missing,
                    },
                },
            };
        }
        let Some(ns) = t.namespace.as_deref() else {
            return SnapshotResult::Incomplete {
                what: format!("{} targets are not supported yet", t.kind),
            };
        };
        let target = match t.kind {
            TargetKind::Deployment
            | TargetKind::StatefulSet
            | TargetKind::DaemonSet
            | TargetKind::Pod => match self.namespaces.get(ns).map(|n| n.terminating) {
                None => {
                    return SnapshotResult::Complete {
                        snapshot: Snapshot {
                            read_at: self.now,
                            namespace: Some(NamespaceState::Missing),
                            target: TargetState::Missing,
                        },
                    };
                }
                Some(_) if req.targets_database() => self.db_pod_state(ns, &t.name, &req.gitops),
                Some(_) => self.target_state(ns, t, req.with_history, &req.gitops),
            },
            other => Err(format!("{other} targets are not supported yet")),
        };
        // terminate_db_connections: measure the database the pod runs.
        let target = match (target, &req.database) {
            (Ok(TargetState::Pod(mut p)), Some(_)) => {
                p.db = Some(self.measure(&p.namespace, &p.name));
                Ok(TargetState::Pod(p))
            }
            (other, _) => other,
        };
        match target {
            Ok(target) => SnapshotResult::Complete {
                snapshot: Snapshot {
                    read_at: self.now,
                    namespace: Some(if self.namespaces.get(ns).is_some_and(|n| n.terminating) {
                        NamespaceState::Terminating
                    } else {
                        NamespaceState::Active
                    }),
                    target,
                },
            },
            Err(what) => SnapshotResult::Incomplete { what },
        }
    }

    /// The registered database pod as the real reader reads it: no owner resolution.
    fn db_pod_state(
        &self,
        ns: &str,
        name: &str,
        gitops: &GitopsDetect,
    ) -> Result<TargetState, String> {
        let Some(pod) = self
            .pods
            .iter()
            .find(|p| p.namespace == ns && p.name == name)
        else {
            return Ok(TargetState::Missing);
        };
        Ok(TargetState::Pod(Box::new(model::pod_facts(
            pod,
            &ResolvedOwner::Unmanaged,
            None,
            &[],
            gitops,
        )?)))
    }

    fn target_state(
        &self,
        ns: &str,
        t: &Target,
        with_history: bool,
        gitops: &GitopsDetect,
    ) -> Result<TargetState, String> {
        let around = self.surroundings(ns);
        match t.kind {
            TargetKind::Deployment => match self.deployment(ns, &t.name) {
                None => Ok(TargetState::Missing),
                Some(d) => Ok(TargetState::Workload(Box::new(model::deployment_facts(
                    d,
                    &around,
                    with_history,
                    gitops,
                )?))),
            },
            TargetKind::StatefulSet => Ok(self
                .statefulsets
                .iter()
                .find(|s| s.meta.namespace == ns && s.meta.name == t.name)
                .map_or(TargetState::Missing, |s| {
                    TargetState::Workload(Box::new(model::statefulset_facts(s, &around, gitops)))
                })),
            TargetKind::DaemonSet => Ok(self
                .daemonsets
                .iter()
                .find(|d| d.meta.namespace == ns && d.meta.name == t.name)
                .map_or(TargetState::Missing, |d| {
                    TargetState::Workload(Box::new(model::daemonset_facts(d, &around, gitops)))
                })),
            TargetKind::Pod => {
                let Some(pod) = self
                    .pods
                    .iter()
                    .find(|p| p.namespace == ns && p.name == t.name)
                else {
                    return Ok(TargetState::Missing);
                };
                let owner = match model::resolve_owner(pod, &around.replicasets)? {
                    model::OwnerStep::Unmanaged => ResolvedOwner::Unmanaged,
                    model::OwnerStep::BareReplicaSet(rs) => {
                        ResolvedOwner::BareReplicaSet(Box::new(rs.clone()))
                    }
                    model::OwnerStep::Deployment { name, uid } => {
                        match self.deployment(ns, &name) {
                            Some(d) if d.uid == uid => {
                                ResolvedOwner::Deployment(Box::new(d.clone()))
                            }
                            _ => {
                                return Err(format!(
                                    "the Deployment that owns pod {} was not found",
                                    pod.name
                                ));
                            }
                        }
                    }
                    model::OwnerStep::StatefulSet { name, uid } => match self
                        .statefulsets
                        .iter()
                        .find(|s| s.meta.namespace == ns && s.meta.name == name)
                    {
                        Some(s) if s.meta.uid == uid => {
                            ResolvedOwner::StatefulSet(Box::new(s.clone()))
                        }
                        _ => {
                            return Err(format!(
                                "the StatefulSet that owns pod {} was not found",
                                pod.name
                            ));
                        }
                    },
                    model::OwnerStep::DaemonSet { name, uid } => match self
                        .daemonsets
                        .iter()
                        .find(|d| d.meta.namespace == ns && d.meta.name == name)
                    {
                        Some(d) if d.meta.uid == uid => {
                            ResolvedOwner::DaemonSet(Box::new(d.clone()))
                        }
                        _ => {
                            return Err(format!(
                                "the DaemonSet that owns pod {} was not found",
                                pod.name
                            ));
                        }
                    },
                };
                Ok(TargetState::Pod(Box::new(model::pod_facts(
                    pod,
                    &owner,
                    Some(&around),
                    &around.pdbs,
                    gitops,
                )?)))
            }
            other => Err(format!("{other} targets are not supported yet")),
        }
    }

    /// Check the mutation's pins and, when `apply`, apply it. The answer mirrors the API server's.
    fn mutate(&mut self, m: &Mutation, apply: bool) -> Answer {
        match m {
            Mutation::Restart {
                namespace,
                kind,
                name,
                uid,
                generation,
                restarted_at,
                add_annotations_map,
                ..
            } => {
                if *kind != TargetKind::Deployment {
                    let Some(m) = self.template_meta_mut(*kind, namespace, name) else {
                        return Answer::Status(404, "NotFound", vec![]);
                    };
                    if m.uid != *uid || m.generation != *generation {
                        return Answer::TestFailed;
                    }
                    if !add_annotations_map && m.template_annotations().is_none() {
                        return Answer::Status(422, "Invalid", vec![]);
                    }
                    if apply {
                        if !set_restarted_at(&mut m.template, *add_annotations_map, restarted_at) {
                            return Answer::Status(422, "Invalid", vec![]);
                        }
                        m.generation += 1;
                    }
                    return Answer::Ok(200);
                }
                let Some(d) = self.deployment_mut(namespace, name) else {
                    return Answer::Status(404, "NotFound", vec![]);
                };
                if d.uid != *uid || d.generation != *generation {
                    return Answer::TestFailed;
                }
                let has_map = d.template_annotations().is_some();
                if !add_annotations_map && !has_map {
                    return Answer::Status(422, "Invalid", vec![]);
                }
                if apply {
                    if !set_restarted_at(&mut d.template, *add_annotations_map, restarted_at) {
                        return Answer::Status(422, "Invalid", vec![]);
                    }
                    d.generation += 1;
                    self.controller_sync(namespace, name);
                }
                Answer::Ok(200)
            }
            Mutation::Scale {
                namespace,
                kind,
                name,
                uid,
                from,
                to,
            } => {
                if *kind == TargetKind::StatefulSet {
                    let Some(st) = self.statefulset_mut(namespace, name) else {
                        return Answer::Status(404, "NotFound", vec![]);
                    };
                    if st.meta.uid != *uid || st.replicas != *from {
                        return Answer::TestFailed;
                    }
                    if apply {
                        st.replicas = *to;
                        st.meta.generation += 1;
                    }
                    return Answer::Ok(200);
                }
                if *kind != TargetKind::Deployment {
                    return Answer::Status(404, "NotFound", vec![]);
                }
                let Some(d) = self.deployment_mut(namespace, name) else {
                    return Answer::Status(404, "NotFound", vec![]);
                };
                if d.uid != *uid || d.replicas != *from {
                    return Answer::TestFailed;
                }
                if apply {
                    d.replicas = *to;
                    d.generation += 1;
                }
                Answer::Ok(200)
            }
            Mutation::Rollback {
                namespace,
                name,
                uid,
                generation,
                template,
                ..
            } => {
                let Some(d) = self.deployment_mut(namespace, name) else {
                    return Answer::Status(404, "NotFound", vec![]);
                };
                if d.uid != *uid || d.generation != *generation {
                    return Answer::TestFailed;
                }
                if apply {
                    d.template = template.clone();
                    d.generation += 1;
                    self.controller_sync(namespace, name);
                }
                Answer::Ok(200)
            }
            Mutation::EvictPod {
                namespace,
                name,
                uid,
                evict,
                ..
            } => {
                let Some(i) = self
                    .pods
                    .iter()
                    .position(|p| p.namespace == *namespace && p.name == *name)
                else {
                    return Answer::Status(404, "NotFound", vec![]);
                };
                let labels = self.pods[i].labels.clone();
                let mut budget = None;
                if *evict {
                    let matching: Vec<usize> = self
                        .pdbs
                        .iter()
                        .enumerate()
                        .filter(|(_, b)| b.namespace == *namespace && b.matches(&labels))
                        .map(|(i, _)| i)
                        .collect();
                    if matching.len() > 1 {
                        return Answer::Status(500, "InternalError", vec![]);
                    }
                    if let Some(&b) = matching.first() {
                        if self.pdbs[b].disruptions_allowed <= 0 {
                            return Answer::Status(
                                429,
                                "TooManyRequests",
                                vec!["DisruptionBudget"],
                            );
                        }
                        budget = Some(b);
                    }
                }
                if self.pods[i].uid != *uid {
                    return Answer::Status(409, "Conflict", vec![]);
                }
                if apply {
                    self.pods.remove(i);
                    if let Some(b) = budget {
                        self.pdbs[b].disruptions_allowed -= 1;
                    }
                }
                Answer::Ok(201)
            }
            Mutation::TerminateDb { .. } => Answer::Db(self.terminate_db(m, apply)),
            Mutation::SetUnschedulable { .. } => match self.patch_node(m, apply) {
                (answer, 1) => answer,
                (answer, attempts) => Answer::After(Box::new(answer), attempts),
            },
        }
    }

    fn observe(&self, m: &Mutation) -> Option<Value> {
        if let Mutation::TerminateDb { .. } = m {
            return Some(crate::observe::database_unobservable());
        }
        match crate::observe::target_of(m)? {
            crate::observe::ObserveTarget::Workload(target) => {
                let req = SnapshotRequest {
                    target,
                    with_history: false,
                    gitops: GitopsDetect::default(),
                    database: None,
                };
                Some(crate::observe::describe(m, &self.build_snapshot(&req)))
            }
            crate::observe::ObserveTarget::Pod { namespace, name } => {
                let pod = self
                    .pods
                    .iter()
                    .find(|p| p.namespace == namespace && p.name == name);
                Some(crate::observe::describe_pod(
                    m,
                    Ok(pod.map(|p| p.uid.as_str())),
                ))
            }
            crate::observe::ObserveTarget::Node { name } => {
                let node = self.node(&name).map(FakeNode::obs);
                Some(crate::nodes::describe(m, Ok(node.as_ref())))
            }
        }
    }
}

/// What the fake API server answered.
enum Answer {
    Ok(u16),
    /// A failed JSON Patch `test` (422, generic body; the pins no longer hold).
    TestFailed,
    Status(u16, &'static str, Vec<&'static str>),
    Unsupported,
    /// terminate_db_connections: the backends selected, or why nothing was done.
    Db(Result<i64, crate::postgres::DbFailure>),
    /// The answer to the last of this many attempts (a node patch re-sent after a 409).
    After(Box<Answer>, u32),
}

impl Answer {
    fn exec_result(self) -> ExecResult {
        match self {
            Answer::Ok(_) => ExecResult::Ok { attempts: 1 },
            Answer::TestFailed => {
                crate::results::error("conflict", Some(422), Some("Invalid"), &[])
            }
            Answer::Status(code, reason, causes) => {
                crate::results::from_status(code, Some(reason), &causes, false)
            }
            Answer::Unsupported => crate::results::unsupported(),
            Answer::Db(Ok(_)) => ExecResult::Ok { attempts: 1 },
            Answer::Db(Err(f)) => f.exec_result(),
            Answer::After(answer, n) => crate::results::with_attempts(answer.exec_result(), n),
        }
    }
    fn dry_run(self) -> DryRunAnswer {
        match self {
            Answer::Ok(code) => DryRunAnswer {
                http_status: Some(code),
                status_reason: None,
                causes: vec![],
                would_select: None,
            },
            Answer::TestFailed => DryRunAnswer {
                http_status: Some(422),
                status_reason: Some("Invalid".to_string()),
                causes: vec![],
                would_select: None,
            },
            Answer::Status(code, reason, causes) => DryRunAnswer {
                http_status: Some(code),
                status_reason: Some(reason.to_string()),
                causes: causes.into_iter().map(String::from).collect(),
                would_select: None,
            },
            Answer::Unsupported => DryRunAnswer {
                http_status: None,
                status_reason: Some(crate::results::UNSUPPORTED.to_string()),
                causes: vec![],
                would_select: None,
            },
            Answer::Db(Ok(n)) => DryRunAnswer {
                http_status: None,
                status_reason: None,
                causes: vec![],
                would_select: Some(n),
            },
            Answer::Db(Err(f)) => f.dry_run(),
            Answer::After(answer, _) => answer.dry_run(),
        }
    }
}

/// Whether a pod's controller reference names this workload.
fn controlled_by(p: &PodObs, kind: &str, uid: &str) -> bool {
    p.controller
        .as_ref()
        .is_some_and(|o| o.kind == kind && o.uid == uid)
}

/// The restart patch on a pod template; `false` when the template has no metadata object.
fn set_restarted_at(template: &mut Value, add_map: bool, restarted_at: &str) -> bool {
    let Some(meta) = template
        .pointer_mut("/metadata")
        .and_then(Value::as_object_mut)
    else {
        return false;
    };
    if add_map {
        meta.insert("annotations".to_string(), json!({}));
    }
    if let Some(a) = meta.get_mut("annotations").and_then(Value::as_object_mut) {
        a.insert(RESTARTED_AT.to_string(), json!(restarted_at));
    }
    true
}

/// A deterministic stand-in for the controller's template hash (FNV-1a over the canonical JSON).
fn template_hash(template: &Value) -> String {
    let s = template.to_string();
    let mut h: u32 = 0x811c_9dc5;
    for b in s.bytes() {
        h ^= u32::from(b);
        h = h.wrapping_mul(0x0100_0193);
    }
    format!("{h:08x}")
}

#[derive(Debug, Default)]
pub struct FakeCluster {
    pub state: Mutex<FakeState>,
}

impl FakeCluster {
    pub fn new() -> Self {
        Self::default()
    }

    /// The state, also after a panic in another test thread.
    pub fn st(&self) -> MutexGuard<'_, FakeState> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn fault(&self, op: FakeOp) -> Option<Fault> {
        self.st().take_fault(op)
    }
}

/// Sleep for a slow fault; `true` when the delay reaches `limit`.
async fn slow(d: Duration, limit: Duration) -> bool {
    if d >= limit {
        tokio::time::sleep(limit).await;
        true
    } else {
        tokio::time::sleep(d).await;
        false
    }
}

fn read_fault_text(f: &Fault) -> String {
    match f {
        Fault::Timeout | Fault::TimeoutLanded | Fault::Slow(_) => "timed out".to_string(),
        Fault::Forbidden => "HTTP 403 Forbidden".to_string(),
        Fault::Conflict => "HTTP 409 Conflict".to_string(),
        Fault::PdbRefused | Fault::RateLimited => "HTTP 429 TooManyRequests".to_string(),
        Fault::Status(c) => format!("HTTP {c}"),
        Fault::ServerErrorLanded => "HTTP 500".to_string(),
        Fault::Unreachable => "unreachable".to_string(),
    }
}

#[async_trait]
impl Cluster for FakeCluster {
    async fn cluster_uid(&self) -> Result<String, ClusterError> {
        match self.fault(FakeOp::ClusterUid) {
            None => Ok(self.st().cluster_uid.clone()),
            Some(Fault::Slow(d)) => {
                if slow(d, SNAPSHOT_TIMEOUT).await {
                    Err(ClusterError::Timeout)
                } else {
                    Ok(self.st().cluster_uid.clone())
                }
            }
            Some(Fault::Timeout | Fault::TimeoutLanded) => Err(ClusterError::Timeout),
            Some(f) => Err(ClusterError::Api(read_fault_text(&f))),
        }
    }

    async fn snapshot(&self, req: &SnapshotRequest) -> SnapshotResult {
        let build = |st: &mut FakeState| {
            let r = st.build_snapshot(req);
            if let SnapshotResult::Complete { snapshot } = &r
                && let TargetState::Pod(p) = &snapshot.target
                && p.db.is_some()
            {
                st.db_measurements += 1;
            }
            r
        };
        match self.fault(FakeOp::Snapshot) {
            None => build(&mut self.st()),
            Some(Fault::Slow(d)) => {
                if slow(d, SNAPSHOT_TIMEOUT).await {
                    SnapshotResult::Incomplete {
                        what: crate::observe::SNAPSHOT_TIMED_OUT.to_string(),
                    }
                } else {
                    build(&mut self.st())
                }
            }
            Some(f) => SnapshotResult::Incomplete {
                what: format!("read failed: {}", read_fault_text(&f)),
            },
        }
    }

    async fn read_stop(&self, configmap: &str) -> StopRead {
        let read = |s: &FakeState| {
            if s.stop_configmaps.contains(configmap) {
                StopRead::Present
            } else {
                StopRead::Absent
            }
        };
        match self.fault(FakeOp::ReadStop) {
            None => read(&self.st()),
            Some(Fault::Slow(d)) => {
                if slow(d, SNAPSHOT_TIMEOUT).await {
                    StopRead::Unreadable
                } else {
                    read(&self.st())
                }
            }
            Some(_) => StopRead::Unreadable,
        }
    }

    async fn execute(&self, mutation: &Mutation, _ctx: &ExecCtx) -> ExecResult {
        let fault = self.fault(FakeOp::Execute);
        let result = match fault {
            None => self.st().mutate(mutation, true).exec_result(),
            Some(Fault::Slow(d)) => {
                let timed_out = slow(d, EXECUTOR_TIMEOUT).await;
                let r = self.st().mutate(mutation, true).exec_result();
                if timed_out {
                    ExecResult::Timeout { attempts: 1 }
                } else {
                    r
                }
            }
            Some(Fault::Timeout) => {
                tokio::time::sleep(EXECUTOR_TIMEOUT).await;
                ExecResult::Timeout { attempts: 1 }
            }
            Some(Fault::TimeoutLanded) => {
                tokio::time::sleep(EXECUTOR_TIMEOUT).await;
                let _ = self.st().mutate(mutation, true);
                ExecResult::Timeout { attempts: 1 }
            }
            Some(Fault::ServerErrorLanded) => {
                let _ = self.st().mutate(mutation, true);
                crate::results::from_status(500, Some("InternalError"), &[], false)
            }
            Some(Fault::Forbidden) => {
                crate::results::from_status(403, Some("Forbidden"), &[], false)
            }
            Some(Fault::Conflict) => crate::results::from_status(409, Some("Conflict"), &[], false),
            Some(Fault::PdbRefused) => crate::results::from_status(
                429,
                Some("TooManyRequests"),
                &["DisruptionBudget"],
                false,
            ),
            Some(Fault::RateLimited) => {
                crate::results::from_status(429, Some("TooManyRequests"), &[], false)
            }
            Some(Fault::Status(c)) => crate::results::from_status(c, None, &[], false),
            Some(Fault::Unreachable) => crate::results::unreachable(),
        };
        self.st().executed.push((mutation.clone(), result.clone()));
        result
    }

    async fn dry_run(&self, mutation: &Mutation, _ctx: &ExecCtx) -> DryRunAnswer {
        let answer = match self.fault(FakeOp::DryRun) {
            None => self.st().mutate(mutation, false).dry_run(),
            Some(Fault::Slow(d)) => {
                if slow(d, EXECUTOR_TIMEOUT).await {
                    crate::results::dry_run_failed("Timeout")
                } else {
                    self.st().mutate(mutation, false).dry_run()
                }
            }
            Some(Fault::Timeout | Fault::TimeoutLanded) => {
                tokio::time::sleep(EXECUTOR_TIMEOUT).await;
                crate::results::dry_run_failed("Timeout")
            }
            Some(Fault::Unreachable) => crate::results::dry_run_failed("Unreachable"),
            Some(Fault::Forbidden) => Answer::Status(403, "Forbidden", vec![]).dry_run(),
            Some(Fault::Conflict) => Answer::Status(409, "Conflict", vec![]).dry_run(),
            Some(Fault::PdbRefused) => {
                Answer::Status(429, "TooManyRequests", vec!["DisruptionBudget"]).dry_run()
            }
            Some(Fault::RateLimited) => Answer::Status(429, "TooManyRequests", vec![]).dry_run(),
            Some(Fault::Status(c)) => DryRunAnswer {
                http_status: Some(c),
                status_reason: None,
                causes: vec![],
                would_select: None,
            },
            Some(Fault::ServerErrorLanded) => {
                Answer::Status(500, "InternalError", vec![]).dry_run()
            }
        };
        self.st().dry_runs.push((mutation.clone(), answer.clone()));
        answer
    }

    async fn sample(&self, target: &Target) -> Result<Option<HealthSnapshot>, ClusterError> {
        match self.fault(FakeOp::Sample) {
            None => {}
            Some(Fault::Slow(d)) => {
                if slow(d, SNAPSHOT_TIMEOUT).await {
                    return Err(ClusterError::Timeout);
                }
            }
            Some(Fault::Timeout | Fault::TimeoutLanded) => return Err(ClusterError::Timeout),
            Some(f) => return Err(ClusterError::Api(read_fault_text(&f))),
        }
        let mut st = self.st();
        let key = target.key().0;
        let n = {
            let c = st.samples.entry(key).or_insert(0);
            *c += 1;
            *c
        };
        let due: Vec<HealthTransition> = st
            .transitions
            .iter()
            .filter(|t| {
                n > t.after_samples
                    && (target.kind.is_workload() || target.kind == TargetKind::Node)
                    && target.namespace.as_deref().unwrap_or("") == t.namespace.as_str()
                    && target.name == t.name
            })
            .cloned()
            .collect();
        st.transitions.retain(|t| !due.contains(t));
        for t in &due {
            st.apply_health(&t.namespace, &t.name, t.change);
        }
        let req = SnapshotRequest {
            target: target.clone(),
            with_history: false,
            gitops: GitopsDetect::default(),
            database: None,
        };
        crate::observe::sample_of(st.build_snapshot(&req))
    }

    async fn sample_database(
        &self,
        mutation: &Mutation,
    ) -> Result<Option<HealthSnapshot>, ClusterError> {
        match self.fault(FakeOp::Sample) {
            None => {}
            Some(Fault::Slow(d)) => {
                if slow(d, SNAPSHOT_TIMEOUT).await {
                    return Err(ClusterError::Timeout);
                }
            }
            Some(Fault::Timeout | Fault::TimeoutLanded) => return Err(ClusterError::Timeout),
            Some(f) => return Err(ClusterError::Api(read_fault_text(&f))),
        }
        let Mutation::TerminateDb {
            namespace,
            pod,
            pod_uid,
            db,
            ..
        } = mutation
        else {
            return Err(ClusterError::Api("not a database mutation".into()));
        };
        let mut st = self.st();
        *st.samples
            .entry(format!("{namespace}/Pod/{pod}"))
            .or_insert(0) += 1;
        let present = st
            .pods
            .iter()
            .any(|p| p.namespace == *namespace && p.name == *pod && p.uid == *pod_uid);
        if !present {
            return Ok(None);
        }
        crate::observe::database_sample(&st.measure(namespace, pod), db.saturation_percent)
            .map(Some)
    }

    async fn observe_interrupted(&self, mutation: &Mutation) -> Option<Value> {
        match self.fault(FakeOp::Observe) {
            None => self.st().observe(mutation),
            Some(f) => Some(crate::observe::unreadable(&read_fault_text(&f))),
        }
    }

    async fn self_check(&self, _guard_namespace: &str, _allowed: &[String]) -> SelfCheckReport {
        self.st().self_check.clone()
    }

    async fn publish_event(&self, guard_namespace: &str, reason: &str, message: &str) {
        self.st().events.push(FakeEvent {
            namespace: guard_namespace.to_string(),
            reason: reason.to_string(),
            message: message.to_string(),
        });
    }
}

/// An anchor in memory with switches for anchor tests. It moves forward only, like the ConfigMap anchor:
/// a write of a lower sequence number, or of the same one with another hash, fails. Set `head` directly
/// to model an anchor restored to some value.
#[derive(Debug, Default)]
pub struct FakeAnchor {
    pub head: Mutex<Option<AnchorHead>>,
    /// Writes fail with a timeout and change nothing.
    pub fail_writes: Mutex<bool>,
    /// Reads fail (the ConfigMap is missing or Guard lost `get`).
    pub fail_reads: Mutex<bool>,
    /// Writes land but answer with a timeout (no definite answer).
    pub lands_but_times_out: Mutex<bool>,
    /// Every head that was written, in order.
    pub written: Mutex<Vec<AnchorHead>>,
    /// Every forward write Guard attempted, whatever its fate: the head the anchor held at the time, and
    /// the head Guard asked for. Lets a test see a backward attempt that the anchor itself refused.
    pub attempts: Mutex<Vec<(Option<AnchorHead>, AnchorHead)>>,
    /// Reads and writes never answer (an API server that stalls): only a caller's timeout ends them.
    pub hangs: Mutex<bool>,
}

impl FakeAnchor {
    /// How many forward writes Guard attempted.
    pub fn attempt_count(&self) -> usize {
        self.attempts.lock().map(|a| a.len()).unwrap_or(0)
    }

    /// The attempted writes that named a lower sequence number than the anchor held, or the same one
    /// with another hash.
    pub fn backward_attempts(&self) -> Vec<(Option<AnchorHead>, AnchorHead)> {
        self.attempts
            .lock()
            .map(|a| {
                a.iter()
                    .filter(|(held, head)| {
                        held.as_ref()
                            .is_some_and(|h| h.seq > head.seq || (h.seq == head.seq && h != head))
                    })
                    .cloned()
                    .collect()
            })
            .unwrap_or_default()
    }

    async fn maybe_hang(&self) -> Result<(), ClusterError> {
        if flag(&self.hangs)? {
            tokio::time::sleep(std::time::Duration::from_secs(3600)).await;
        }
        Ok(())
    }
}

fn flag(m: &Mutex<bool>) -> Result<bool, ClusterError> {
    m.lock()
        .map(|g| *g)
        .map_err(|_| ClusterError::Api("poisoned".into()))
}

#[async_trait]
impl Anchor for FakeAnchor {
    fn kind(&self) -> &'static str {
        "configmap"
    }
    async fn read(&self) -> Result<Option<AnchorHead>, ClusterError> {
        self.maybe_hang().await?;
        if flag(&self.fail_reads)? {
            return Err(ClusterError::Api(
                "configmaps \"guard-anchor\" not found".into(),
            ));
        }
        Ok(self
            .head
            .lock()
            .map_err(|_| ClusterError::Api("poisoned".into()))?
            .clone())
    }
    async fn write(&self, head: &AnchorHead) -> Result<(), ClusterError> {
        if let (Ok(held), Ok(mut a)) = (self.head.lock(), self.attempts.lock()) {
            a.push((held.clone(), head.clone()));
        }
        self.maybe_hang().await?;
        if flag(&self.fail_writes)? {
            return Err(ClusterError::Timeout);
        }
        let mut h = self
            .head
            .lock()
            .map_err(|_| ClusterError::Api("poisoned".into()))?;
        match h.as_ref() {
            Some(cur) if cur == head => {}
            Some(cur) if cur.seq >= head.seq => {
                return Err(ClusterError::Api(format!(
                    "the anchor holds {cur}; it never moves back to {head}"
                )));
            }
            _ => {
                *h = Some(head.clone());
                if let Ok(mut w) = self.written.lock() {
                    w.push(head.clone());
                }
            }
        }
        if flag(&self.lands_but_times_out)? {
            return Err(ClusterError::Timeout);
        }
        Ok(())
    }
    async fn reset(
        &self,
        expected: Option<&AnchorHead>,
        head: &AnchorHead,
    ) -> Result<(), ClusterError> {
        self.maybe_hang().await?;
        if flag(&self.fail_writes)? {
            return Err(ClusterError::Timeout);
        }
        let mut h = self
            .head
            .lock()
            .map_err(|_| ClusterError::Api("poisoned".into()))?;
        if h.as_ref() != Some(head) {
            if h.as_ref() != expected {
                return Err(ClusterError::Api(
                    "the anchor changed since recovery began".into(),
                ));
            }
            *h = Some(head.clone());
            if let Ok(mut w) = self.written.lock() {
                w.push(head.clone());
            }
        }
        if flag(&self.lands_but_times_out)? {
            return Err(ClusterError::Timeout);
        }
        Ok(())
    }
}
