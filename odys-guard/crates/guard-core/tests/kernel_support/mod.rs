//! A small in-test harness that plays the shell around the kernel: every step's records are sealed
//! into a hash-chained log and applied, in order, exactly as the engine does. Shared by the
//! `kernel_*.rs` test files.
#![allow(dead_code, clippy::unwrap_used, clippy::expect_used)]

use guard_audit::{Record, RecordBody, UnixMillis};
use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::kernel::{Committed, EvalCtx, Evaluated, Kernel, Received};
use guard_core::mutation::{DryRunAnswer, ExecResult};
use guard_core::policy::{Policy, Requester, Selector};
use guard_core::principal::Principal;
use guard_core::reason::{Mode, ReasonCode, Status};
use guard_core::request::{
    ActionSel, Evidence, EvidenceCheck, Params, RequesterLabels, Signal, SignalType, SignalValue,
    TargetSel, ValidatedRequest,
};
use guard_core::resource::ActionResource;
use guard_core::snapshot::*;

pub const GUARD_NS: &str = "odys-guard";
pub const T0: i64 = 1_796_724_000_000; // 2026-12-08T10:00:00Z

pub fn agent() -> Principal {
    Principal::Agent("bot".into())
}
pub fn operator() -> Principal {
    Principal::Operator("alice".into())
}

/// The shipped defaults, with `shop` allowed and `agent:bot` listed.
pub fn policy() -> Policy {
    let mut p = Policy::builtin_default();
    p.namespaces.allow = vec!["shop".into()];
    p.requesters = vec![Requester {
        id: "agent:bot".into(),
        actions: Selector::all(),
        namespaces: Selector::all(),
        always_require_approval: false,
        budget: None,
    }];
    p
}

pub struct Shell {
    pub k: Kernel,
    pub log: Vec<Record>,
    pub now: UnixMillis,
    pub mode_floor: Mode,
    /// When set, the next anchored grant's anchor write "fails": the shell writes `unconfirmed`.
    pub fail_next_anchor: bool,
    next_id: u64,
}

impl Shell {
    pub fn new(policy: Policy) -> Shell {
        let mut s = Shell {
            k: Kernel::new(),
            log: vec![],
            now: UnixMillis(T0),
            mode_floor: Mode::Enforce,
            fail_next_anchor: false,
            next_id: 0,
        };
        s.write(Kernel::genesis("chain-1", "cluster-uid-1", s.now));
        s.load(&policy);
        s
    }

    pub fn load(&mut self, policy: &Policy) {
        let b = self
            .k
            .policy_loaded(policy, "builtin", self.mode_floor, self.now);
        self.write(b);
    }

    pub fn ctx(&self) -> EvalCtx<'static> {
        EvalCtx {
            now: self.now,
            guard_namespace: GUARD_NS,
            mode_floor: self.mode_floor,
        }
    }

    pub fn advance(&mut self, ms: i64) {
        self.now = UnixMillis(self.now.0 + ms);
    }

    pub fn new_id(&mut self) -> String {
        self.next_id += 1;
        format!("act_{:026}", self.next_id)
    }

    /// Seal, append and apply one record.
    pub fn write(&mut self, body: RecordBody) -> Record {
        let r = guard_audit::chain::seal(body, self.log.last()).expect("seal");
        self.log.push(r.clone());
        self.k.apply(&r).expect("apply");
        r
    }

    /// Write a grant whose anchor write may fail: on failure the shell writes `unconfirmed` too.
    pub fn write_grant(&mut self, body: RecordBody) -> Record {
        let r = self.write(body);
        if std::mem::take(&mut self.fail_next_anchor) {
            let u = self.k.unconfirmed(r.seq, "anchor_write_failed", self.now);
            self.write(u);
        }
        r
    }

    pub fn resource(&self, id: &str) -> ActionResource {
        self.k.resource(id).expect("resource")
    }

    pub fn status(&self, id: &str) -> Option<Status> {
        self.k.resource(id).map(|r| r.status)
    }

    pub fn codes(&self, id: &str) -> Vec<ReasonCode> {
        self.k
            .resource(id)
            .map(|r| r.reasons.iter().map(|x| x.code).collect())
            .unwrap_or_default()
    }

    /// The whole submit path as the engine runs it. Returns the action id answered.
    pub fn submit_with(
        &mut self,
        req: &ValidatedRequest,
        idem: Option<&str>,
        snap: &SnapshotResult,
        stop: StopRead,
        exec: ExecResult,
    ) -> String {
        let id = self.new_id();
        match self.k.receive(&id, req, idem, self.now) {
            Received::Replay { action_id } | Received::DuplicatePending { action_id } => {
                return action_id;
            }
            Received::Conflict => return "conflict".into(),
            Received::Record(b) => {
                self.write(*b);
            }
        }
        let snapshot = self.k.snapshot_request(&id).map(|_| snap.clone());
        match self.k.evaluate(&id, snapshot.as_ref(), stop, &self.ctx()) {
            Evaluated::Records(rs) => {
                for b in rs {
                    self.write(b);
                }
            }
            Evaluated::Commit(b) => {
                self.write(*b);
                self.commit(&id, snap, stop, exec);
            }
            Evaluated::DryRun { record, .. } => {
                self.write(*record);
                let ans = DryRunAnswer {
                    http_status: Some(200),
                    status_reason: None,
                    causes: vec![],
                    would_select: None,
                };
                let b = self.k.finish_dry_run(&id, &ans, self.now);
                self.write(b);
            }
        }
        id
    }

    pub fn submit(&mut self, req: &ValidatedRequest, snap: &SnapshotResult) -> String {
        self.submit_with(
            req,
            None,
            snap,
            StopRead::Absent,
            ExecResult::Ok { attempts: 1 },
        )
    }

    /// Commit under the lock, then the result. Returns whether an execution started.
    pub fn commit(
        &mut self,
        id: &str,
        snap: &SnapshotResult,
        stop: StopRead,
        exec: ExecResult,
    ) -> bool {
        match self.k.commit(id, snap, stop, &self.ctx()) {
            Committed::Start { record, .. } => {
                self.write(*record);
                let b = self.k.applied(id, &exec, self.now);
                self.write(b);
                true
            }
            Committed::Close(b) => {
                self.write(*b);
                false
            }
        }
    }

    /// An operator decision; on approval the commit follows. Returns the refusal, if any.
    pub fn decide(
        &mut self,
        id: &str,
        who: &Principal,
        approve: bool,
        snap: &SnapshotResult,
    ) -> Result<bool, guard_core::kernel::DecideRefusal> {
        let hash = self
            .k
            .state()
            .actions
            .get(id)
            .map(|e| e.action_hash.clone());
        let hash = hash.unwrap_or_default();
        self.decide_hash(id, who, approve, &hash, snap)
    }

    pub fn decide_hash(
        &mut self,
        id: &str,
        who: &Principal,
        approve: bool,
        hash: &str,
        snap: &SnapshotResult,
    ) -> Result<bool, guard_core::kernel::DecideRefusal> {
        match self.k.decide(id, who, approve, hash, None, self.now) {
            Ok(b) => {
                let failed = self.fail_next_anchor && approve;
                self.write_grant(b);
                if approve && !failed {
                    Ok(self.commit(id, snap, StopRead::Absent, ExecResult::Ok { attempts: 1 }))
                } else {
                    Ok(false)
                }
            }
            Err(e) => {
                let b = self.k.decide_rejected(id, who, &e, self.now);
                self.write(b);
                Err(e)
            }
        }
    }

    pub fn tick(&mut self) {
        for b in self.k.tick(self.now) {
            self.write(b);
        }
    }

    /// Replay the log so far and compare with the live state.
    pub fn assert_replay_matches(&self) {
        let replayed = Kernel::replay(&self.log, None).expect("replay");
        let a = serde_json::to_value(self.k.state()).unwrap();
        let b = serde_json::to_value(replayed.state()).unwrap();
        assert_eq!(a, b, "replay differs from the live state");
        assert_eq!(
            self.k.state().policy.as_deref(),
            replayed.state().policy.as_deref()
        );
    }
}

// ---- requests ----

pub fn evidence(now: i64) -> EvidenceCheck {
    EvidenceCheck::Valid {
        evidence: Evidence {
            observed_at: UnixMillis(now),
            signals: vec![Signal {
                ty: SignalType::PodsCrashlooping,
                name: None,
                source: "kubernetes".into(),
                observed_at: UnixMillis(now),
                value: Some(SignalValue::Int(2)),
                unit: Some("pods".into()),
                query: None,
            }],
            summary: Some("2 of 3 pods crash-looping".into()),
            links: vec![],
        },
    }
}

pub fn request(
    who: Principal,
    action: ActionName,
    target: Target,
    params: Params,
    now: i64,
) -> ValidatedRequest {
    let raw = params.to_json();
    ValidatedRequest {
        principal: who,
        action: ActionSel::Known { name: action },
        target: TargetSel::Known { target },
        params: Ok(params),
        raw_params: raw,
        labels: RequesterLabels::default(),
        reason: Some("pods are crash-looping".into()),
        evidence: evidence(now),
        decision_ref: None,
        dry_run: false,
    }
}

pub fn deploy_target(name: &str) -> Target {
    Target {
        namespace: Some("shop".into()),
        kind: TargetKind::Deployment,
        name: name.into(),
    }
}

pub fn restart(name: &str, now: i64) -> ValidatedRequest {
    request(
        agent(),
        ActionName::Restart,
        deploy_target(name),
        Params::Restart,
        now,
    )
}

pub fn scale(name: &str, replicas: i64, now: i64) -> ValidatedRequest {
    request(
        agent(),
        ActionName::Scale,
        deploy_target(name),
        Params::Scale { replicas },
        now,
    )
}

pub fn rollback(name: &str, now: i64) -> ValidatedRequest {
    request(
        agent(),
        ActionName::Rollback,
        deploy_target(name),
        Params::Rollback { to_revision: None },
        now,
    )
}

// ---- snapshots ----

pub fn workload(name: &str, desired: i64, healthy: bool) -> WorkloadFacts {
    WorkloadFacts {
        kind: TargetKind::Deployment,
        namespace: "shop".into(),
        name: name.into(),
        uid: format!("uid-{name}"),
        generation: 4,
        observed_generation: Some(4),
        desired,
        ready: if healthy { desired } else { 1 },
        updated: desired,
        available: if healthy { desired } else { 1 },
        available_condition: Some(healthy),
        rollout: RolloutState::Complete,
        rollout_completed_at: Some(UnixMillis(T0 - 3_600_000)),
        paused: false,
        revision: Some(3),
        history: vec![
            RevisionInfo {
                revision: 2,
                replicaset: format!("{name}-2"),
                replicaset_uid: "rs-2".into(),
                template_hash: "hash2".into(),
                template: serde_json::json!({"metadata": {}, "spec": {}}),
            },
            RevisionInfo {
                revision: 3,
                replicaset: format!("{name}-3"),
                replicaset_uid: "rs-3".into(),
                template_hash: "hash3".into(),
                template: serde_json::json!({"metadata": {}, "spec": {}}),
            },
        ],
        revision_history_limit: Some(10),
        current_template_hash: Some("hash3".into()),
        template_has_annotations: true,
        restarted_at: None,
        problems: PodProblems {
            crashlooping: if healthy { 0 } else { 2 },
            oom_killed_recent: 0,
            restarted_recent: if healthy { 0 } else { 2 },
            not_ready_pods: if healthy { 0 } else { 2 },
            restarts: 0,
            pod_set: None,
        },
        hpa: false,
        gitops: GitopsOwner::None,
        pdbs: vec![],
        on_delete: false,
        partition: 0,
        ordered_ready: false,
    }
}

pub fn snap_of(w: WorkloadFacts, now: i64) -> SnapshotResult {
    SnapshotResult::Complete {
        snapshot: Snapshot {
            read_at: UnixMillis(now),
            namespace: Some(NamespaceState::Active),
            target: TargetState::Workload(Box::new(w)),
        },
    }
}

/// An unhealthy Deployment `name` with 3 replicas.
pub fn sick(name: &str, now: i64) -> SnapshotResult {
    snap_of(workload(name, 3, false), now)
}

/// A healthy Deployment `name` with `desired` replicas.
pub fn well(name: &str, desired: i64, now: i64) -> SnapshotResult {
    snap_of(workload(name, desired, true), now)
}
