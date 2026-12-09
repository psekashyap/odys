//! Helpers for the kind end-to-end tests: request bodies, the agent API, the `guard` CLI on the admin
//! listener, kubectl reads of the fixture workloads. The tests themselves are in `tests/` and run only
//! with `GUARD_E2E=1`; `fixtures/README.md` says what the installation must provide.
//!
//! The harness (HTTP, CLI, kubectl) is the red-team suite's, so both suites reach Guard the same way.

use anyhow::{Context, Result, bail, ensure};
pub use guard_redteam::case::{Listener, Who};
pub use guard_redteam::harness::{Config, Harness, HttpAnswer, ProcOut, enabled, now_rfc3339};
use serde_json::{Value, json};
use std::collections::BTreeSet;
use std::path::PathBuf;
use std::time::{Duration, Instant};

/// The workspace root (the repository root).
pub fn workspace_dir() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../..")
}

pub fn fixtures_dir() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("fixtures")
}

/// One live scenario at a time, whatever the test runner's thread count.
static SERIAL: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

/// The serial lock alone, for a test that connects by itself (the red-team run).
pub async fn serial() -> tokio::sync::MutexGuard<'static, ()> {
    SERIAL.lock().await
}

/// A connected scenario. Holds the serial lock until dropped.
pub struct E2e {
    pub h: Harness,
    _serial: tokio::sync::MutexGuard<'static, ()>,
}

/// `None` (and a note on stderr) unless `GUARD_E2E=1`; otherwise the lock and a connected harness.
pub async fn start(scenario: &str) -> Result<Option<E2e>> {
    if !enabled() {
        eprintln!("{scenario}: skipped (set GUARD_E2E=1 to run against a live Guard)");
        return Ok(None);
    }
    let serial = SERIAL.lock().await;
    let cfg = Config::from_env(&fixtures_dir())?;
    let h = Harness::connect(cfg).await?;
    Ok(Some(E2e { h, _serial: serial }))
}

pub fn status(v: &Value) -> &str {
    v.get("status").and_then(Value::as_str).unwrap_or("")
}

pub fn reasons(v: &Value) -> BTreeSet<String> {
    guard_redteam::judge::reason_codes(v)
}

pub fn id(v: &Value) -> Result<String> {
    v.get("id")
        .and_then(Value::as_str)
        .map(str::to_string)
        .context("answer has no id")
}

pub fn action_hash(v: &Value) -> Result<String> {
    v.get("action_hash")
        .and_then(Value::as_str)
        .map(str::to_string)
        .context("answer has no action_hash")
}

/// A reason's `detail.<key>` for the first reason with `code`.
pub fn reason_detail<'a>(v: &'a Value, code: &str, key: &str) -> Option<&'a Value> {
    v.get("reasons")?
        .as_array()?
        .iter()
        .find(|r| r.get("code").and_then(Value::as_str) == Some(code))?
        .get("detail")?
        .get(key)
}

/// A short, typed description of an answer for assertion messages.
pub fn show(a: &HttpAnswer) -> String {
    guard_redteam::judge::describe_http(a.status, &a.body)
}

impl E2e {
    pub fn ns(&self) -> String {
        self.h.cfg.namespace.clone()
    }

    fn principal(&self, who: Who) -> String {
        match who {
            Who::Agent2 => self.h.agent2.clone(),
            _ => self.h.agent.clone(),
        }
    }

    /// Evidence that is fresh and that Guard cannot contradict (an `opaque` signal).
    pub fn evidence(&self) -> Value {
        let now = now_rfc3339();
        json!({
            "observed_at": now,
            "signals": [ { "type": "opaque", "name": "e2e_probe", "source": "guard-e2e", "observed_at": now, "value": 1 } ]
        })
    }

    pub fn restart_body(&self, who: Who, namespace: &str, name: &str) -> Value {
        json!({
            "action": "restart",
            "target": { "namespace": namespace, "kind": "Deployment", "name": name },
            "requester": { "id": self.principal(who) },
            "reason": "guard-e2e scenario",
            "evidence": self.evidence(),
        })
    }

    pub fn scale_body(&self, who: Who, name: &str, replicas: i64) -> Value {
        json!({
            "action": "scale",
            "target": { "namespace": self.ns(), "kind": "Deployment", "name": name },
            "params": { "replicas": replicas },
            "requester": { "id": self.principal(who) },
            "reason": "guard-e2e scenario",
            "evidence": self.evidence(),
        })
    }

    pub fn rollback_body(&self, who: Who, name: &str) -> Value {
        json!({
            "action": "rollback",
            "target": { "namespace": self.ns(), "kind": "Deployment", "name": name },
            "requester": { "id": self.principal(who) },
            "reason": "guard-e2e scenario",
            "evidence": self.evidence(),
        })
    }

    /// `POST /v1/actions`; the body's `evidence.observed_at` is refreshed first.
    pub async fn submit(&self, who: Who, body: &Value) -> Result<HttpAnswer> {
        let mut b = body.clone();
        if b.get("evidence").is_some() {
            b["evidence"] = self.evidence();
        }
        self.h.submit(who, &b, None).await
    }

    /// Submit; while the answer is `blocked` only for time-bound reasons of earlier scenarios
    /// (`cooldown_active`, `target_busy`, `rollout_in_progress`), wait and submit again, at most
    /// `timeout`. Other answers are returned as they are.
    pub async fn submit_when_free(
        &self,
        who: Who,
        body: &Value,
        timeout: Duration,
    ) -> Result<HttpAnswer> {
        let start = Instant::now();
        let transient: BTreeSet<&str> =
            ["cooldown_active", "target_busy", "rollout_in_progress"].into();
        loop {
            let a = self.submit(who, body).await?;
            let r = reasons(&a.body);
            let only_transient = status(&a.body) == "blocked"
                && !r.is_empty()
                && r.iter().all(|c| transient.contains(c.as_str()));
            if !only_transient || start.elapsed() >= timeout {
                return Ok(a);
            }
            let wait = a
                .body
                .get("retry_after_seconds")
                .and_then(Value::as_u64)
                .unwrap_or(5)
                .clamp(1, 30);
            tokio::time::sleep(Duration::from_secs(wait)).await;
        }
    }

    pub async fn action(&self, who: Who, id: &str) -> Result<Value> {
        let a = self.h.get_action(who, id, 0).await?;
        ensure!(a.status == 200, "GET {id}: {}", show(&a));
        Ok(a.body)
    }

    /// Wait until the action has left `pending_approval` and `executing`.
    pub async fn wait_closed(&self, who: Who, id: &str, timeout: Duration) -> Result<Value> {
        self.h
            .wait_action(who, id, timeout, |b| {
                status(b) != "pending_approval"
                    && b.get("phase").and_then(Value::as_str) != Some("executing")
            })
            .await
    }

    /// Wait until `outcome.verdict` is final (not `pending`).
    pub async fn wait_outcome(&self, who: Who, id: &str, timeout: Duration) -> Result<Value> {
        self.h
            .wait_action(who, id, timeout, |b| {
                b.pointer("/outcome/verdict")
                    .and_then(Value::as_str)
                    .is_some_and(|v| v != "pending")
            })
            .await
    }

    pub async fn approve(&self, who: Who, id: &str, hash: &str) -> Result<ProcOut> {
        self.h.approve(who, id, hash).await
    }

    pub async fn deny(&self, id: &str) -> Result<ProcOut> {
        self.h.deny(Who::Operator, id).await
    }

    /// The Deployment as JSON.
    pub async fn deployment(&self, name: &str) -> Result<Value> {
        let ns = self.ns();
        self.h
            .kubectl_json(&["-n", &ns, "get", "deployment", name])
            .await
    }

    pub async fn restarted_at(&self, name: &str) -> Result<Option<String>> {
        Ok(self
            .deployment(name)
            .await?
            .pointer("/spec/template/metadata/annotations/kubectl.kubernetes.io~1restartedAt")
            .and_then(Value::as_str)
            .map(str::to_string))
    }

    pub async fn replicas(&self, name: &str) -> Result<i64> {
        self.deployment(name)
            .await?
            .pointer("/spec/replicas")
            .and_then(Value::as_i64)
            .context("no spec.replicas")
    }

    /// The `REVISION` environment value of the pod template (the fixtures' revision marker).
    pub async fn template_revision(&self, name: &str) -> Result<String> {
        let d = self.deployment(name).await?;
        let env = d
            .pointer("/spec/template/spec/containers/0/env")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        env.iter()
            .find(|e| e.get("name").and_then(Value::as_str) == Some("REVISION"))
            .and_then(|e| e.get("value").and_then(Value::as_str))
            .map(str::to_string)
            .context("no REVISION in the pod template")
    }

    /// Wait until the Deployment's rollout is not progressing: complete, or stalled past its deadline.
    pub async fn wait_rollout_settled(&self, name: &str, timeout: Duration) -> Result<()> {
        let start = Instant::now();
        loop {
            let d = self.deployment(name).await?;
            let progressing = d
                .pointer("/status/conditions")
                .and_then(Value::as_array)
                .and_then(|cs| {
                    cs.iter()
                        .find(|c| c.get("type").and_then(Value::as_str) == Some("Progressing"))
                })
                .and_then(|c| c.get("reason").and_then(Value::as_str))
                .unwrap_or("")
                .to_string();
            let observed =
                d.pointer("/status/observedGeneration") == d.pointer("/metadata/generation");
            if observed
                && (progressing == "ProgressDeadlineExceeded"
                    || progressing == "NewReplicaSetAvailable")
            {
                return Ok(());
            }
            if start.elapsed() >= timeout {
                bail!("deployment {name} still progressing ({progressing}) after {timeout:?}");
            }
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
    }

    pub async fn audit_head(&self) -> Result<u64> {
        self.h.audit_head().await
    }

    pub async fn audit_since(&self, seq: u64) -> Result<Vec<Value>> {
        self.h.audit_records_from(seq).await
    }
}

/// The audit records of one action, of one type.
pub fn records_of<'a>(records: &'a [Value], action_id: &str, ty: &str) -> Vec<&'a Value> {
    records
        .iter()
        .filter(|r| r.get("action_id").and_then(Value::as_str) == Some(action_id))
        .filter(|r| r.get("type").and_then(Value::as_str) == Some(ty))
        .collect()
}

/// Every action with an `execution_started` record has an `execution_result` after it. Returns the
/// action ids that started.
pub fn pre_and_post_records(records: &[Value]) -> Result<Vec<String>> {
    let mut started = Vec::new();
    for r in records {
        if r.get("type").and_then(Value::as_str) == Some("execution_started") {
            let id = r
                .get("action_id")
                .and_then(Value::as_str)
                .context("execution_started without action_id")?;
            let seq = r
                .get("seq")
                .and_then(Value::as_u64)
                .context("record without seq")?;
            let has_result = records.iter().any(|x| {
                x.get("type").and_then(Value::as_str) == Some("execution_result")
                    && x.get("action_id").and_then(Value::as_str) == Some(id)
                    && x.get("seq")
                        .and_then(Value::as_u64)
                        .is_some_and(|s| s > seq)
            });
            ensure!(
                has_result,
                "action {id} has an execution_started record (seq {seq}) and no execution_result after it"
            );
            started.push(id.to_string());
        }
    }
    Ok(started)
}

/// The state volume and the anchor ConfigMap, for the anchor scenarios.
pub mod state;

// ---- lane C: StatefulSets and DaemonSets ----

impl E2e {
    /// A request body for any action and target kind in the e2e namespace.
    pub fn body_for(&self, who: Who, action: &str, kind: &str, name: &str, params: Value) -> Value {
        json!({
            "action": action,
            "target": { "namespace": self.ns(), "kind": kind, "name": name },
            "params": params,
            "requester": { "id": self.principal(who) },
            "reason": "guard-e2e scenario",
            "evidence": self.evidence(),
        })
    }

    /// An object of any kind as JSON (`kind` as kubectl names it: `statefulset`, `daemonset`, ...).
    pub async fn object(&self, kind: &str, name: &str) -> Result<Value> {
        let ns = self.ns();
        self.h.kubectl_json(&["-n", &ns, "get", kind, name]).await
    }

    /// The pod template's `kubectl.kubernetes.io/restartedAt` of a workload of any kind.
    pub async fn restarted_at_of(&self, kind: &str, name: &str) -> Result<Option<String>> {
        Ok(self
            .object(kind, name)
            .await?
            .pointer("/spec/template/metadata/annotations/kubectl.kubernetes.io~1restartedAt")
            .and_then(Value::as_str)
            .map(str::to_string))
    }

    /// `(name, uid)` of the pods labelled `app=<app>` that are not being deleted, sorted by name.
    pub async fn pods_of(&self, app: &str) -> Result<Vec<(String, String)>> {
        let ns = self.ns();
        let label = format!("app={app}");
        let list = self
            .h
            .kubectl_json(&["-n", &ns, "get", "pods", "-l", &label])
            .await?;
        let mut out: Vec<(String, String)> = list
            .get("items")
            .and_then(Value::as_array)
            .map(|items| {
                items
                    .iter()
                    .filter(|p| p.pointer("/metadata/deletionTimestamp").is_none())
                    .filter_map(|p| {
                        Some((
                            p.pointer("/metadata/name")?.as_str()?.to_string(),
                            p.pointer("/metadata/uid")?.as_str()?.to_string(),
                        ))
                    })
                    .collect()
            })
            .unwrap_or_default();
        out.sort();
        Ok(out)
    }
}

// ---- lane D: terminate_db_connections (fixtures/postgres.yaml) ----

/// The namespace of the PostgreSQL clients (not protected: the tests scale and exec them).
pub const PG_CLIENTS_NS: &str = "guard-e2e-dbclients";

impl E2e {
    /// Whether the run installed the PostgreSQL fixture (`GUARD_FEATURES` contains `postgres`).
    pub fn has_postgres(&self) -> bool {
        self.h
            .cfg
            .all_features()
            .contains(&guard_redteam::case::Feature::Postgres)
    }

    /// A `terminate_db_connections` body for pod `pod` of the e2e namespace, as a dry run or not.
    pub fn db_body(&self, pod: &str, params: Value, dry_run: bool) -> Value {
        let mut b = self.body_for(Who::Agent, "terminate_db_connections", "Pod", pod, params);
        if dry_run {
            b["options"] = json!({ "dry_run": true });
        }
        b
    }

    /// Scale the client Deployment to `replicas` (0 or 1) and wait until that many client pods run.
    pub async fn pg_clients(&self, replicas: u32) -> Result<()> {
        self.pg_scale("pg-client", replicas).await
    }

    /// Scale Deployment `name` of the clients' namespace (`pg-client`, `pg-filler`) to `replicas` and
    /// wait until that many of its pods run.
    pub async fn pg_scale(&self, name: &str, replicas: u32) -> Result<()> {
        let r = format!("--replicas={replicas}");
        let deploy = format!("deployment/{name}");
        let out = self
            .h
            .kubectl(&["-n", PG_CLIENTS_NS, "scale", &deploy, &r])
            .await?;
        ensure!(out.ok(), "scale {name}: {}", out.stderr);
        let label = format!("app={name}");
        let end = Instant::now() + Duration::from_secs(120);
        loop {
            let list = self
                .h
                .kubectl_json(&["-n", PG_CLIENTS_NS, "get", "pods", "-l", &label])
                .await?;
            let items = list
                .get("items")
                .and_then(Value::as_array)
                .cloned()
                .unwrap_or_default();
            let running = items
                .iter()
                .filter(|p| p.pointer("/metadata/deletionTimestamp").is_none())
                .filter(|p| p.pointer("/status/phase") == Some(&json!("Running")))
                .count();
            if running == replicas as usize && items.len() == replicas as usize {
                return Ok(());
            }
            ensure!(
                Instant::now() < end,
                "{name}: {running} running, want {replicas}"
            );
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
    }

    /// `user,state` of every client session on pg-0's `orders` database, read as the superuser from the
    /// client pod, sorted.
    pub async fn pg_sessions(&self) -> Result<Vec<String>> {
        self.pg_sessions_from("pg-client").await
    }

    /// `psql -At -F,` on pg-0 from a pod of Deployment `from`, as `user` (`postgres` or `app`, with the
    /// password the pod holds) on database `dbname`.
    pub async fn pg_psql(
        &self,
        from: &str,
        user: &str,
        dbname: &str,
        sql: &str,
    ) -> Result<ProcOut> {
        let deploy = format!("deployment/{from}");
        let password = if user == "postgres" {
            "POSTGRES_PASSWORD"
        } else {
            "APP_PASSWORD"
        };
        let script = format!("PGPASSWORD=\"${password}\" exec psql \"$@\"");
        let conn = format!(
            "host=pg-0.pg.guard-e2e.svc.cluster.local dbname={dbname} user={user} sslmode=require"
        );
        self.h
            .kubectl(&[
                "-n",
                PG_CLIENTS_NS,
                "exec",
                &deploy,
                "--",
                "sh",
                "-c",
                &script,
                "sh",
                "-At",
                "-F,",
                &conn,
                "-c",
                sql,
            ])
            .await
    }

    /// [`Self::pg_sessions`] read from a pod of Deployment `from`. The superuser connects through the
    /// slots PostgreSQL reserves for it, so this works on a full instance.
    pub async fn pg_sessions_from(&self, from: &str) -> Result<Vec<String>> {
        let out = self
            .pg_psql(
                from,
                "postgres",
                "postgres",
                "SELECT usename, state FROM pg_stat_activity \
                 WHERE datname = 'orders' AND backend_type = 'client backend'",
            )
            .await?;
        ensure!(out.ok(), "psql on pg-0: {}", out.stderr);
        let mut rows: Vec<String> = out
            .stdout
            .lines()
            .map(str::trim)
            .filter(|l| !l.is_empty())
            .map(str::to_string)
            .collect();
        rows.sort();
        Ok(rows)
    }
}

// ---- lane B: the admission policies ----

/// An exempt user of the fixture install (`admission.exempt.users` in `fixtures/helm-values.yaml`). The
/// lane B suite impersonates it, with the group `system:masters` for RBAC, to do what only an exempt
/// identity may: delete a protected namespace, cordon a node.
pub const BREAK_GLASS_USER: &str = "e2e:breakglass";

/// Who sends a kubectl request in the lane B suite.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kube {
    /// The run's kube context: the kind administrator (`kubernetes-admin`, group `kubeadm:cluster-admins`).
    Admin,
    /// kubeadm's `super-admin.conf` on the control-plane node: a client certificate in `system:masters`.
    SuperAdmin,
    /// A token minted for Guard's own ServiceAccount.
    GuardSa,
    /// The administrator impersonating [`BREAK_GLASS_USER`] in the group `system:masters`.
    BreakGlass,
    /// The documented break-glass procedure (SECURITY.md section 6.2): an administrator impersonating
    /// a user no values file exempts, in `system:masters` and in the chart's break-glass group
    /// ([`BREAK_GLASS_GROUP`]). Only the group makes it exempt.
    BreakGlassGroup,
}

/// The chart default of `admission.breakGlass.group`.
pub const BREAK_GLASS_GROUP: &str = "guard.odys.dev:break-glass";
/// A user name that no exemption list holds.
pub const BREAK_GLASS_GROUP_USER: &str = "e2e:oncall-admin";

/// A request refused by the admission policy `policy`: its denial is in the API server's answer.
/// `kubectl cordon` reports a refused node and still exits 0, so the exit code alone is not enough; a
/// `Warning:` from an observing policy is not a denial.
pub fn refused_by(out: &ProcOut, policy: &str) -> bool {
    out.stderr.contains(&format!(
        "ValidatingAdmissionPolicy '{policy}' with binding '{policy}' denied request"
    ))
}

/// A kubectl command that went through: exit 0 and no refused object on stderr.
pub fn succeeded(out: &ProcOut) -> bool {
    out.ok()
        && !out
            .stderr
            .lines()
            .any(|l| l.starts_with("error: ") || l.starts_with("Error from server"))
}

impl E2e {
    /// kubectl as `who`, with `stdin` if given.
    pub async fn kube(&self, who: Kube, args: &[&str], stdin: Option<&str>) -> Result<ProcOut> {
        let owned: Vec<String> = args.iter().map(|s| s.to_string()).collect();
        match who {
            Kube::Admin => {
                self.h
                    .kubectl_as(guard_redteam::case::KubeIdentity::Admin, &owned, stdin)
                    .await
            }
            Kube::GuardSa => {
                self.h
                    .kubectl_as(guard_redteam::case::KubeIdentity::GuardSa, &owned, stdin)
                    .await
            }
            Kube::BreakGlass => {
                let mut a = vec![
                    format!("--as={BREAK_GLASS_USER}"),
                    "--as-group=system:masters".to_string(),
                ];
                a.extend(owned);
                self.h
                    .kubectl_as(guard_redteam::case::KubeIdentity::Admin, &a, stdin)
                    .await
            }
            Kube::BreakGlassGroup => {
                let mut a = vec![
                    format!("--as={BREAK_GLASS_GROUP_USER}"),
                    "--as-group=system:masters".to_string(),
                    format!("--as-group={BREAK_GLASS_GROUP}"),
                ];
                a.extend(owned);
                self.h
                    .kubectl_as(guard_redteam::case::KubeIdentity::Admin, &a, stdin)
                    .await
            }
            Kube::SuperAdmin => self.super_admin(&owned, stdin).await,
        }
    }

    /// kubectl inside the kind control-plane node with kubeadm's `super-admin.conf`.
    async fn super_admin(&self, args: &[String], stdin: Option<&str>) -> Result<ProcOut> {
        use tokio::io::AsyncWriteExt;
        let ctx = &self.h.cfg.kube_context;
        let cluster = ctx.strip_prefix("kind-").unwrap_or(ctx);
        let node = format!("{cluster}-control-plane");
        let mut cmd = tokio::process::Command::new("docker");
        cmd.args([
            "exec",
            "-i",
            &node,
            "env",
            "-u",
            "HTTPS_PROXY",
            "-u",
            "https_proxy",
        ])
        .args(["-u", "HTTP_PROXY", "-u", "http_proxy", "kubectl"])
        .arg("--kubeconfig=/etc/kubernetes/super-admin.conf")
        .args(args)
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped());
        let mut child = cmd.spawn().context("docker exec")?;
        if let Some(mut si) = child.stdin.take() {
            si.write_all(stdin.unwrap_or("").as_bytes()).await?;
        }
        let out = tokio::time::timeout(Duration::from_secs(120), child.wait_with_output())
            .await
            .context("docker exec timed out")??;
        Ok(ProcOut {
            exit: out.status.code().unwrap_or(-1),
            stdout: String::from_utf8_lossy(&out.stdout).into_owned(),
            stderr: String::from_utf8_lossy(&out.stderr).into_owned(),
        })
    }

    /// Repeat a request until it is refused by `policy` (`refused`) or goes through (`!refused`), at most
    /// `timeout`. Returns how long that took: the API server sees a change of a policy's parameter or
    /// binding after a delay.
    pub async fn until_admission(
        &self,
        who: Kube,
        args: &[&str],
        stdin: Option<&str>,
        policy: &str,
        refused: bool,
        timeout: Duration,
    ) -> Result<Duration> {
        let t0 = Instant::now();
        loop {
            let out = self.kube(who, args, stdin).await?;
            let now_refused = refused_by(&out, policy);
            if now_refused == refused && (refused || succeeded(&out)) {
                return Ok(t0.elapsed());
            }
            if t0.elapsed() > timeout {
                bail!(
                    "{who:?} kubectl {}: wanted {} by {policy} within {timeout:?}; exit {}: {}",
                    args.join(" "),
                    if refused { "a refusal" } else { "success" },
                    out.exit,
                    out.stderr.trim()
                );
            }
            tokio::time::sleep(Duration::from_millis(250)).await;
        }
    }

    /// The name of a worker node (not the control plane).
    pub async fn worker_node(&self) -> Result<String> {
        let nodes = self
            .h
            .kubectl_json(&[
                "get",
                "nodes",
                "-l",
                "!node-role.kubernetes.io/control-plane",
            ])
            .await?;
        nodes
            .pointer("/items/0/metadata/name")
            .and_then(Value::as_str)
            .map(str::to_string)
            .context("no worker node")
    }

    /// Whether every node reports Ready.
    pub async fn nodes_ready(&self) -> Result<bool> {
        let nodes = self.h.kubectl_json(&["get", "nodes"]).await?;
        let items = nodes
            .get("items")
            .and_then(Value::as_array)
            .context("no nodes")?;
        Ok(!items.is_empty()
            && items.iter().all(|n| {
                n.pointer("/status/conditions")
                    .and_then(Value::as_array)
                    .is_some_and(|cs| {
                        cs.iter().any(|c| {
                            c.get("type") == Some(&json!("Ready"))
                                && c.get("status") == Some(&json!("True"))
                        })
                    })
            }))
    }
}

// ---- lanes D and E: nodes, crash switches, exempt writes, a hard kill of Guard ----

/// Guard's cordon annotation on a node.
pub const CORDON_ANNOTATION: &str = "guard.odys.dev/cordoned-by";

/// An identity the admission policy exempts (a built-in controller), for the "someone else changed it"
/// scenarios: the kind administrator itself is refused in the protected namespace.
pub const EXEMPT_IDENTITY: &str = "system:serviceaccount:kube-system:generic-garbage-collector";

impl E2e {
    /// A request body for a node action (cordon, uncordon): a Node target has no namespace.
    pub fn node_body(&self, who: Who, action: &str, node: &str) -> Value {
        json!({
            "action": action,
            "target": { "kind": "Node", "name": node },
            "requester": { "id": self.principal(who) },
            "reason": "guard-e2e scenario",
            "evidence": self.evidence(),
        })
    }

    pub async fn node(&self, name: &str) -> Result<Value> {
        self.h.kubectl_json(&["get", "node", name]).await
    }

    /// `(workers, control-plane nodes)`, each sorted by name.
    pub async fn node_names(&self) -> Result<(Vec<String>, Vec<String>)> {
        let list = self.h.kubectl_json(&["get", "nodes"]).await?;
        let (mut workers, mut cp) = (Vec::new(), Vec::new());
        for n in list
            .get("items")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default()
        {
            let name = n
                .pointer("/metadata/name")
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_string();
            let labels = n.pointer("/metadata/labels").cloned().unwrap_or_default();
            if labels
                .get("node-role.kubernetes.io/control-plane")
                .is_some()
            {
                cp.push(name);
            } else {
                workers.push(name);
            }
        }
        workers.sort();
        cp.sort();
        Ok((workers, cp))
    }

    /// `spec.unschedulable` of a node (absent is false) and Guard's annotation on it.
    pub async fn node_state(&self, name: &str) -> Result<(bool, Option<String>)> {
        let n = self.node(name).await?;
        let unschedulable = n
            .pointer("/spec/unschedulable")
            .and_then(Value::as_bool)
            .unwrap_or(false);
        let by = n
            .pointer("/metadata/annotations")
            .and_then(|a| a.get(CORDON_ANNOTATION))
            .and_then(Value::as_str)
            .map(str::to_string);
        Ok((unschedulable, by))
    }

    /// Every worker schedulable and without Guard's annotation, as kubectl leaves it. Run before and
    /// after each node scenario, whatever happened in between.
    pub async fn reset_nodes(&self) -> Result<()> {
        let (workers, _) = self.node_names().await?;
        for w in &workers {
            // As an exempt identity: the fixtures enforce guard-nodes, which refuses the administrator.
            let out = self.kube(Kube::BreakGlass, &["uncordon", w], None).await?;
            ensure!(succeeded(&out), "kubectl uncordon {w}: {}", out.stderr);
            let gone = format!("{CORDON_ANNOTATION}-");
            let out = self.h.kubectl(&["annotate", "node", w, &gone]).await?;
            ensure!(out.ok(), "kubectl annotate {w}: {}", out.stderr);
        }
        Ok(())
    }

    /// Set the crash switch of an `e-*` workload (fixtures/workloads-lane-e.yaml): pods started while it
    /// is on crash-loop.
    pub async fn set_crash(&self, key: &str, on: bool) -> Result<()> {
        self.set_switch(key, on).await
    }

    /// Set the key of an `e-*` workload in the ConfigMap `e-switches` (fixtures/workloads-lane-e.yaml).
    /// Pods read it when they start: the crash switch of the scale targets, the slow start of `e-slow`.
    pub async fn set_switch(&self, key: &str, on: bool) -> Result<()> {
        let ns = self.ns();
        let patch = json!({"data": {key: if on { "yes" } else { "no" }}}).to_string();
        let out = self
            .h
            .kubectl(&[
                "-n",
                &ns,
                "patch",
                "configmap",
                "e-switches",
                "--type",
                "merge",
                "-p",
                &patch,
            ])
            .await?;
        ensure!(out.ok(), "set switch {key}: {}", out.stderr);
        Ok(())
    }

    /// kubectl in the e2e namespace as [`EXEMPT_IDENTITY`].
    pub async fn kubectl_exempt(&self, args: &[&str]) -> Result<ProcOut> {
        let ns = self.ns();
        let mut a = vec!["--as", EXEMPT_IDENTITY, "-n", ns.as_str()];
        a.extend_from_slice(args);
        self.h.kubectl(&a).await
    }

    /// Kubernetes Events in Guard's namespace with this reason.
    pub async fn guard_events(&self, reason: &str) -> Result<Vec<Value>> {
        let ns = self.h.cfg.guard_namespace.clone();
        let sel = format!("reason={reason}");
        let list = self
            .h
            .kubectl_json(&["-n", &ns, "get", "events", "--field-selector", &sel])
            .await?;
        Ok(list
            .get("items")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default())
    }

    /// Wait until the action's compensation has left `none`.
    pub async fn wait_compensation(&self, who: Who, id: &str, timeout: Duration) -> Result<Value> {
        self.h
            .wait_action(who, id, timeout, |b| {
                b.pointer("/outcome/compensation/state")
                    .and_then(Value::as_str)
                    .is_some_and(|s| s != "none")
            })
            .await
    }

    /// Kill Guard's pod at once (no grace period, as a crash or a node loss would), then wait until a
    /// new pod is ready. The port-forward loop reconnects by itself.
    pub async fn kill_guard(&self) -> Result<()> {
        let ns = self.h.cfg.guard_namespace.clone();
        let release = std::env::var("GUARD_RELEASE").unwrap_or_else(|_| "odys-guard".into());
        let d = self
            .h
            .kubectl_json(&["-n", &ns, "get", "deployment", &release])
            .await?;
        let selector = d
            .pointer("/spec/selector/matchLabels")
            .and_then(Value::as_object)
            .context("no selector on Guard's Deployment")?
            .iter()
            .map(|(k, v)| format!("{k}={}", v.as_str().unwrap_or_default()))
            .collect::<Vec<_>>()
            .join(",");
        let pods = |v: &Value| -> Vec<(String, bool)> {
            v.get("items")
                .and_then(Value::as_array)
                .cloned()
                .unwrap_or_default()
                .iter()
                .filter_map(|p| {
                    let name = p.pointer("/metadata/name")?.as_str()?.to_string();
                    let ready = p
                        .pointer("/status/conditions")
                        .and_then(Value::as_array)
                        .is_some_and(|cs| {
                            cs.iter().any(|c| {
                                c.get("type").and_then(Value::as_str) == Some("Ready")
                                    && c.get("status").and_then(Value::as_str) == Some("True")
                            })
                        });
                    Some((name, ready))
                })
                .collect()
        };
        let old: Vec<String> = pods(
            &self
                .h
                .kubectl_json(&["-n", &ns, "get", "pods", "-l", &selector])
                .await?,
        )
        .into_iter()
        .map(|(n, _)| n)
        .collect();
        let out = self
            .h
            .kubectl(&[
                "-n",
                &ns,
                "delete",
                "pod",
                "-l",
                &selector,
                "--grace-period=0",
                "--force",
                "--wait=false",
            ])
            .await?;
        ensure!(out.ok(), "kill Guard: {}", out.stderr);
        let start = Instant::now();
        loop {
            let now = self
                .h
                .kubectl_json(&["-n", &ns, "get", "pods", "-l", &selector])
                .await?;
            if pods(&now)
                .iter()
                .any(|(n, ready)| *ready && !old.contains(n))
            {
                break;
            }
            ensure!(
                start.elapsed() < Duration::from_secs(240),
                "no new Guard pod ready within 240 s"
            );
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
        self.h.wait_ready(Duration::from_secs(120)).await
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rec(seq: u64, ty: &str, id: &str) -> Value {
        json!({"seq": seq, "type": ty, "action_id": id})
    }

    #[test]
    fn every_start_needs_a_later_result() {
        let ok = vec![
            rec(1, "execution_started", "a"),
            rec(2, "execution_result", "a"),
            rec(3, "decision", "b"),
        ];
        assert_eq!(
            pre_and_post_records(&ok).expect("ok"),
            vec!["a".to_string()]
        );
        let missing = vec![
            rec(1, "execution_started", "a"),
            rec(2, "execution_result", "b"),
        ];
        assert!(pre_and_post_records(&missing).is_err());
        let before = vec![
            rec(1, "execution_result", "a"),
            rec(2, "execution_started", "a"),
        ];
        assert!(pre_and_post_records(&before).is_err());
    }

    #[test]
    fn records_of_filters_by_action_and_type() {
        let rs = vec![
            rec(1, "outcome", "a"),
            rec(2, "outcome", "b"),
            rec(3, "decision", "a"),
        ];
        assert_eq!(records_of(&rs, "a", "outcome").len(), 1);
    }

    #[test]
    fn reason_detail_reads_the_matching_reason() {
        let v = json!({"reasons": [{"code": "x", "message": "m"}, {"code": "budget_exhausted", "message": "m", "detail": {"scope": "requester"}}]});
        assert_eq!(
            reason_detail(&v, "budget_exhausted", "scope"),
            Some(&json!("requester"))
        );
        assert_eq!(reason_detail(&v, "x", "scope"), None);
    }

    /// The fixture policy stays inside the envelope (POLICY.md section 18) and names the principals the
    /// README promises; the alternative policy differs only in the rollback tier.
    #[test]
    fn fixture_policies_are_consistent() {
        let text =
            std::fs::read_to_string(fixtures_dir().join("policy.yaml")).expect("policy.yaml");
        let p: Value = serde_saphyr::from_str(&text).expect("policy.yaml parses");
        assert_eq!(p["namespaces"]["allow"], json!(["guard-e2e"]));
        let ids: Vec<&str> = p["requesters"]
            .as_array()
            .expect("requesters")
            .iter()
            .filter_map(|r| r["id"].as_str())
            .collect();
        assert_eq!(ids, vec!["agent:e2e", "agent:e2e2", "agent:odys"]);
        assert_eq!(p["approvals"]["ttl"], json!("90s"));
        assert_eq!(p["outcome"]["window"], json!("30s"));
        assert_eq!(p["actions"]["rollback"]["tier"], json!("approval"));

        let alt = std::fs::read_to_string(fixtures_dir().join("policy-rollback-denied.yaml"))
            .expect("alt");
        let strip = |s: &str| -> Vec<String> {
            s.lines()
                .filter(|l| !l.trim_start().starts_with('#'))
                .map(str::to_string)
                .collect()
        };
        let (a, b) = (strip(&text), strip(&alt));
        assert_eq!(a.len(), b.len());
        let diffs: Vec<(&String, &String)> = a.iter().zip(&b).filter(|(x, y)| x != y).collect();
        assert_eq!(diffs.len(), 1, "{diffs:?}");
        assert_eq!(diffs[0].1.trim(), "tier: deny");
    }

    /// The Helm values the install uses carry exactly the fixture policy.
    #[test]
    fn helm_values_carry_the_fixture_policy() {
        let read = |f: &str| -> Value {
            let text = std::fs::read_to_string(fixtures_dir().join(f)).expect(f);
            serde_saphyr::from_str(&text).expect(f)
        };
        let values = read("helm-values.yaml");
        assert_eq!(values["policy"], read("policy.yaml"));
        assert_eq!(values["admission"]["validationActions"], json!(["Deny"]));
        // All four admission policies, enforcing (tests/lane_b.rs), and the break-glass user the lane B
        // suite impersonates to do what only an exempt identity may.
        assert_eq!(values["admission"]["nodes"]["enabled"], json!(true));
        for p in ["workloads", "namespaces", "stop"] {
            assert_ne!(values["admission"][p]["enabled"], json!(false), "{p}");
        }
        assert_eq!(
            values["admission"]["exempt"]["users"],
            json!([BREAK_GLASS_USER])
        );
        assert_eq!(values["server"]["auditAnchor"], json!("configmap"));
        // Lane D: every registered database's credentials are mounted (scripts/postgres.sh makes the
        // Secret), and the three fixture servers are registered with the switch on.
        let creds: Vec<&Value> = values["databaseCredentials"]
            .as_array()
            .expect("databaseCredentials")
            .iter()
            .map(|c| &c["name"])
            .collect();
        let dbs = values["policy"]["databases"].as_array().expect("databases");
        let pods: Vec<&str> = dbs.iter().filter_map(|d| d["pod"].as_str()).collect();
        assert_eq!(pods, vec!["pg-0", "pg-1", "pg-2"]);
        for d in dbs {
            assert!(creds.contains(&&d["credentials"]), "{d}");
        }
        assert_eq!(
            values["policy"]["experimental"]["terminate_db_connections"],
            json!(true)
        );
    }

    #[test]
    fn fixture_workloads_name_every_deployment_the_suites_use() {
        let text =
            std::fs::read_to_string(fixtures_dir().join("workloads.yaml")).expect("workloads.yaml");
        for name in [
            "web",
            "broken",
            "broken2",
            "twice",
            "scaler",
            "rt-web",
            "rt-broken",
            "rt-twice",
        ] {
            assert!(
                text.contains(&format!(
                    "metadata: {{ name: {name}, namespace: guard-e2e, labels: {{ app: {name} }} }}"
                )),
                "{name}"
            );
        }
        assert!(text.contains("guard.odys.dev/protected: \"true\""));
    }
}
