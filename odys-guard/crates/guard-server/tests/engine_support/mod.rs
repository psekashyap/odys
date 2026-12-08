//! A harness that runs the real engine against the fake cluster, the fake anchor and a manual clock.
//! Shared by the `engine_*.rs` test files.
//!
//! The clock is the fake cluster's own `now`, so the engine, the snapshots and the evidence the
//! "agent" writes all agree on the time; `advance` moves all of them.
#![allow(dead_code, clippy::unwrap_used, clippy::expect_used, clippy::panic)]

use guard_audit::{Dur, Record, RecordType, UnixMillis};
use guard_core::policy::{Policy, load_policy_str};
use guard_core::principal::Principal;
use guard_core::reason::{ReasonCode, Status};
use guard_core::request::ValidatedRequest;
use guard_core::resource::{ActionResource, VerdictView};
use guard_kube::fake::{FakeAnchor, FakeCluster, HealthChange};
use guard_kube::{Anchor, Cluster};
use guard_server::api::{ApiError, GuardApi, Submitted};
use guard_server::engine::{Clock, Engine, EngineOptions};
use guard_server::notifier::{NotificationEvent, Notify};
use serde_json::{Value, json};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::Duration;

pub const NS: &str = "shop";
pub const GUARD_NS: &str = "odys-guard";

/// The policy of most tests: `shop` allowed, two agents, short TTLs, no namespace cooldown, outcome
/// window at its 30 s minimum.
pub const POLICY: &str = r#"apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces:
  allow: [shop]
requesters:
  - id: "agent:bot"
  - id: "agent:other"
approvals:
  ttl: 1m
cooldowns:
  namespace: 0s
rollout:
  settle: 0s
outcome:
  window: 30s
"#;

pub fn agent() -> Principal {
    Principal::Agent("bot".into())
}
pub fn other_agent() -> Principal {
    Principal::Agent("other".into())
}
pub fn operator() -> Principal {
    Principal::Operator("alice".into())
}

/// The fake cluster's clock, used as the engine's clock.
pub struct FakeClock(pub Arc<FakeCluster>);

impl Clock for FakeClock {
    fn now(&self) -> UnixMillis {
        self.0.st().now
    }
}

/// Every notification the engine sent.
#[derive(Default)]
pub struct Recorder(pub Mutex<Vec<NotificationEvent>>);

impl Notify for Recorder {
    fn notify(&self, event: NotificationEvent) {
        self.0.lock().unwrap().push(event);
    }
}

impl Recorder {
    pub fn kinds(&self) -> Vec<String> {
        self.0
            .lock()
            .unwrap()
            .iter()
            .map(|e| {
                let v = serde_json::to_value(e).unwrap();
                match v.get("kind").and_then(Value::as_str) {
                    Some(k) => format!("{}:{k}", v["event"].as_str().unwrap_or("")),
                    None => v["event"].as_str().unwrap_or("").to_string(),
                }
            })
            .collect()
    }
}

pub struct H {
    pub tmp: Arc<tempfile::TempDir>,
    pub dir: PathBuf,
    pub cluster: Arc<FakeCluster>,
    pub anchor: Arc<FakeAnchor>,
    pub notes: Arc<Recorder>,
    pub policy_yaml: String,
    pub engine: Engine,
}

pub fn policy_of(yaml: &str) -> Policy {
    load_policy_str(yaml, GUARD_NS).expect("policy")
}

pub fn opts(dir: &Path) -> EngineOptions {
    let mut o = EngineOptions::new(dir);
    o.guard_namespace = GUARD_NS.into();
    o.sample_interval = Dur(20);
    o.tick_interval = Duration::from_millis(20);
    o
}

impl H {
    /// A fresh Guard over a cluster with an unhealthy (crash-looping) Deployment `web` of 2 replicas.
    pub async fn new() -> H {
        H::with_policy(POLICY).await
    }

    pub async fn with_policy(yaml: &str) -> H {
        let cluster = Arc::new(FakeCluster::new());
        {
            let mut st = cluster.st();
            st.add_deployment(NS, "web", 2);
        }
        make_sick(&cluster, "web");
        H::on(cluster, yaml).await
    }

    /// A fresh Guard over the given cluster.
    pub async fn on(cluster: Arc<FakeCluster>, yaml: &str) -> H {
        let tmp = Arc::new(tempfile::tempdir().expect("tempdir"));
        let dir = tmp.path().join("state");
        let anchor = Arc::new(FakeAnchor::default());
        let notes = Arc::new(Recorder::default());
        let engine = start(&dir, yaml, &cluster, &anchor, &notes).await;
        assert_eq!(engine.ready(), Ok(()), "a fresh Guard is ready");
        H {
            tmp,
            dir,
            cluster,
            anchor,
            notes,
            policy_yaml: yaml.into(),
            engine,
        }
    }

    /// Drop this engine and start a new one on the same state directory, cluster and anchor.
    pub async fn restart(self) -> H {
        let H {
            tmp,
            dir,
            cluster,
            anchor,
            notes,
            policy_yaml,
            engine,
        } = self;
        drop(engine);
        let engine = start(&dir, &policy_yaml, &cluster, &anchor, &notes).await;
        H {
            tmp,
            dir,
            cluster,
            anchor,
            notes,
            policy_yaml,
            engine,
        }
    }

    pub fn now(&self) -> UnixMillis {
        self.cluster.st().now
    }

    pub fn advance(&self, d: Dur) {
        let mut st = self.cluster.st();
        st.now = st.now.saturating_add(d);
    }

    /// A request as an agent would send it, validated as the HTTP layer does.
    pub fn req(&self, p: &Principal, body: Value) -> ValidatedRequest {
        guard_core::request::validate(&body, p).expect("valid request")
    }

    /// Fresh evidence (an opaque signal observed now).
    pub fn evidence(&self) -> Value {
        let t = self.now().to_rfc3339_secs();
        json!({
            "observed_at": t,
            "signals": [{"type": "opaque", "name": "errors", "source": "test", "observed_at": t, "value": 3}],
            "summary": "pods failing"
        })
    }

    pub fn body(&self, p: &Principal, action: &str, name: &str, params: Value) -> Value {
        json!({
            "action": action,
            "target": {"namespace": NS, "kind": "Deployment", "name": name},
            "params": params,
            "requester": {"id": p.to_string()},
            "reason": "test",
            "evidence": self.evidence(),
        })
    }

    pub async fn submit_as(
        &self,
        p: &Principal,
        action: &str,
        name: &str,
        params: Value,
        key: Option<&str>,
    ) -> Result<Submitted, ApiError> {
        let r = self.req(p, self.body(p, action, name, params));
        self.engine.submit(r, key.map(str::to_owned)).await
    }

    /// Submit as `agent:bot`; panics on an API error.
    pub async fn submit(&self, action: &str, name: &str, params: Value) -> ActionResource {
        self.submit_as(&agent(), action, name, params, None)
            .await
            .expect("submit")
            .resource
    }

    pub async fn restart_web(&self) -> ActionResource {
        self.submit("restart", "web", json!({})).await
    }

    pub async fn get(&self, id: &str) -> ActionResource {
        self.engine
            .get(&operator(), id, None)
            .await
            .expect("resource")
    }

    pub async fn approve(&self, id: &str) -> Result<ActionResource, ApiError> {
        let hash = self.get(id).await.action_hash;
        self.engine.decide(&operator(), id, true, &hash, None).await
    }

    pub fn executed(&self) -> usize {
        self.cluster.st().executed.len()
    }

    pub fn samples(&self, ns: &str, name: &str) -> u32 {
        self.cluster
            .st()
            .samples
            .get(&format!("{ns}/Deployment/{name}"))
            .copied()
            .unwrap_or(0)
    }

    /// Wait (real time) until `f` holds, or panic after `limit`.
    pub async fn until(&self, what: &str, limit: Duration, mut f: impl FnMut(&H) -> bool) {
        let end = tokio::time::Instant::now() + limit;
        while !f(self) {
            if tokio::time::Instant::now() > end {
                panic!("timed out waiting for {what}");
            }
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    }

    /// Let the watcher of `id` take at least `n` more samples of `web`, then end its window.
    pub async fn finish_window(&self, id: &str, n: u32) -> ActionResource {
        let start = self.samples(NS, "web");
        self.until("samples", Duration::from_secs(3), |h| {
            h.samples(NS, "web") >= start + n
        })
        .await;
        self.advance(Dur::secs(31));
        self.engine
            .wait_outcome(id, Duration::from_secs(3))
            .await
            .expect("resource")
    }

    pub fn records(&self) -> Vec<Record> {
        guard_audit::reader::read_log(&self.dir)
            .expect("log reads")
            .records
    }

    pub fn records_of(&self, id: &str) -> Vec<RecordType> {
        self.records()
            .into_iter()
            .filter(|r| r.action_id.as_deref() == Some(id))
            .map(|r| r.ty)
            .collect()
    }

    pub async fn verify(&self) {
        let head = self.anchor.read().await.expect("anchor");
        guard_audit::reader::verify_dir(&self.dir, head.as_ref()).expect("audit log verifies");
    }
}

pub async fn start(
    dir: &Path,
    yaml: &str,
    cluster: &Arc<FakeCluster>,
    anchor: &Arc<FakeAnchor>,
    notes: &Arc<Recorder>,
) -> Engine {
    let c: Arc<dyn Cluster> = cluster.clone();
    let a: Arc<dyn Anchor> = anchor.clone();
    let n: Arc<dyn Notify> = notes.clone();
    Engine::start(
        opts(dir),
        policy_of(yaml),
        c,
        a,
        Some(n),
        Arc::new(FakeClock(cluster.clone())),
    )
    .await
    .expect("engine starts")
}

pub fn codes(r: &ActionResource) -> Vec<ReasonCode> {
    r.reasons.iter().map(|x| x.code).collect()
}

pub fn has(r: &ActionResource, code: ReasonCode) -> bool {
    r.reasons.iter().any(|x| x.code == code)
}

pub fn verdict(r: &ActionResource) -> Option<VerdictView> {
    r.outcome.as_ref().map(|o| o.verdict)
}

pub fn assert_status(r: &ActionResource, s: Status) {
    assert_eq!(r.status, s, "{:?} {:?}", r.status, codes(r));
}

/// Pods of a settled Deployment start crash-looping (no rollout in progress: the last rollout completed
/// an hour ago).
pub fn make_sick(cluster: &FakeCluster, name: &str) {
    let mut st = cluster.st();
    st.apply_health(NS, name, HealthChange::CrashLooping);
    let then = st.now.saturating_sub(Dur::hours(1));
    if let Some(d) = st.deployment_mut(NS, name) {
        d.progressing = Some(guard_kube::model::ProgressingObs {
            status: true,
            reason: "NewReplicaSetAvailable".into(),
            last_update: Some(then),
        });
    }
}
