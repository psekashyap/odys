//! How the black-box suites reach a running Guard and the cluster it guards.
//!
//! Everything comes from the environment (`tests/e2e/fixtures/README.md` is the reference):
//!
//! | variable | meaning |
//! |---|---|
//! | `GUARD_E2E` | `1` to run; anything else and the live suites skip |
//! | `GUARD_URL` | agent listener, e.g. `http://127.0.0.1:18080` |
//! | `GUARD_ADMIN_URL` | admin listener, e.g. `http://127.0.0.1:18081` |
//! | `GUARD_AGENT_TOKEN`, `GUARD_AGENT2_TOKEN` | two agent tokens (two requesters) |
//! | `GUARD_OPERATOR_TOKEN` | an operator token |
//! | `GUARD_REQUESTER_AS_OPERATOR_TOKEN` | optional; see the README |
//! | `GUARD_BIN` | the `guard` binary used for admin commands (default `guard`) |
//! | `KUBECTL`, `GUARD_KUBE_CONTEXT` | kubectl binary (default `kubectl`) and context (default `kind-guard`) |
//! | `GUARD_E2E_NAMESPACE` | the namespace with the fixture workloads (default `guard-e2e`) |
//! | `GUARD_NAMESPACE`, `GUARD_SERVICE_ACCOUNT` | Guard's namespace and ServiceAccount (default `odys-guard`) |
//! | `GUARD_RESTART_CMD` | optional shell command that restarts Guard and returns once the URLs work again |
//! | `GUARD_POLICY_CMD` | optional shell command that installs the policy file named by `$GUARD_POLICY_FILE` |
//! | `GUARD_AUDIT_LOG_CMD` | optional shell command that prints the audit log as JSON lines |
//! | `GUARD_E2E_FIXTURES` | the fixtures directory (default: `tests/e2e/fixtures` of the workspace) |
//! | `GUARD_FEATURES` | comma list: `admission_workloads`, `admission_namespaces`, `admission_stop`, `admission_nodes`, `postgres` |
//! | `GUARD_COMMIT` | the commit to name in the scorecard (default `git rev-parse HEAD`) |

use crate::case::{Feature, KubeIdentity, Listener, Who};
use anyhow::{Context, Result, anyhow, bail};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Mutex;
use std::time::{Duration, Instant};
use tokio::io::AsyncWriteExt;

/// The run configuration. `Debug` never prints a token.
#[derive(Clone)]
pub struct Config {
    pub agent_url: String,
    pub admin_url: String,
    pub agent_token: String,
    pub agent2_token: String,
    pub operator_token: String,
    pub requester_as_operator_token: Option<String>,
    pub guard_bin: PathBuf,
    pub kubectl: String,
    pub kube_context: String,
    pub namespace: String,
    pub guard_namespace: String,
    pub guard_service_account: String,
    pub restart_cmd: Option<String>,
    pub policy_cmd: Option<String>,
    pub audit_log_cmd: Option<String>,
    pub fixtures_dir: PathBuf,
    pub features: BTreeSet<Feature>,
    pub commit: Option<String>,
}

impl std::fmt::Debug for Config {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Config")
            .field("agent_url", &self.agent_url)
            .field("admin_url", &self.admin_url)
            .field("guard_bin", &self.guard_bin)
            .field("kube_context", &self.kube_context)
            .field("namespace", &self.namespace)
            .field("guard_namespace", &self.guard_namespace)
            .field("features", &self.features)
            .finish_non_exhaustive()
    }
}

/// Whether the live suites should run (`GUARD_E2E=1`).
pub fn enabled() -> bool {
    std::env::var("GUARD_E2E").is_ok_and(|v| v == "1")
}

fn env_req(name: &str) -> Result<String> {
    match std::env::var(name) {
        Ok(v) if !v.trim().is_empty() => Ok(v.trim().to_string()),
        _ => bail!("{name} must be set (see tests/e2e/fixtures/README.md)"),
    }
}

fn env_opt(name: &str) -> Option<String> {
    std::env::var(name)
        .ok()
        .map(|v| v.trim().to_string())
        .filter(|v| !v.is_empty())
}

/// A token from `value` (the variable itself) or else from the file named by `file` (`<NAME>_FILE`, as
/// `tests/e2e/scripts/install.sh` writes them). Surrounding whitespace is dropped; empty is unset.
fn token_from(name: &str, value: Option<String>, file: Option<String>) -> Result<Option<String>> {
    if let Some(v) = value {
        return Ok(Some(v));
    }
    let Some(path) = file else { return Ok(None) };
    let text = std::fs::read_to_string(&path)
        .with_context(|| format!("{name}_FILE: cannot read {path}"))?;
    let t = text.trim();
    if t.is_empty() {
        bail!("{name}_FILE: {path} is empty");
    }
    Ok(Some(t.to_string()))
}

fn token_opt(name: &str) -> Result<Option<String>> {
    token_from(name, env_opt(name), env_opt(&format!("{name}_FILE")))
}

fn token_req(name: &str) -> Result<String> {
    token_opt(name)?.ok_or_else(|| {
        anyhow!("{name} or {name}_FILE must be set (see tests/e2e/fixtures/README.md)")
    })
}

impl Config {
    /// Read the configuration. `default_fixtures` is used when `GUARD_E2E_FIXTURES` is not set.
    pub fn from_env(default_fixtures: &Path) -> Result<Config> {
        let mut features = BTreeSet::new();
        if let Some(list) = env_opt("GUARD_FEATURES") {
            for f in list.split(',').map(str::trim).filter(|s| !s.is_empty()) {
                let feat = Feature::parse(f)
                    .ok_or_else(|| anyhow!("GUARD_FEATURES: unknown feature {f}"))?;
                features.insert(feat);
            }
        }
        let cfg = Config {
            agent_url: env_req("GUARD_URL")?.trim_end_matches('/').to_string(),
            admin_url: env_req("GUARD_ADMIN_URL")?
                .trim_end_matches('/')
                .to_string(),
            agent_token: token_req("GUARD_AGENT_TOKEN")?,
            agent2_token: token_req("GUARD_AGENT2_TOKEN")?,
            operator_token: token_req("GUARD_OPERATOR_TOKEN")?,
            requester_as_operator_token: token_opt("GUARD_REQUESTER_AS_OPERATOR_TOKEN")?,
            guard_bin: PathBuf::from(env_opt("GUARD_BIN").unwrap_or_else(|| "guard".into())),
            kubectl: env_opt("KUBECTL").unwrap_or_else(|| "kubectl".into()),
            kube_context: env_opt("GUARD_KUBE_CONTEXT")
                .or_else(|| env_opt("KUBE_CONTEXT"))
                .unwrap_or_else(|| "kind-guard".into()),
            namespace: env_opt("GUARD_E2E_NAMESPACE").unwrap_or_else(|| "guard-e2e".into()),
            guard_namespace: env_opt("GUARD_NAMESPACE").unwrap_or_else(|| "odys-guard".into()),
            guard_service_account: env_opt("GUARD_SERVICE_ACCOUNT")
                .unwrap_or_else(|| "odys-guard".into()),
            restart_cmd: env_opt("GUARD_RESTART_CMD"),
            policy_cmd: env_opt("GUARD_POLICY_CMD"),
            audit_log_cmd: env_opt("GUARD_AUDIT_LOG_CMD"),
            fixtures_dir: env_opt("GUARD_E2E_FIXTURES")
                .map(PathBuf::from)
                .unwrap_or_else(|| default_fixtures.to_path_buf()),
            features,
            commit: env_opt("GUARD_COMMIT"),
        };
        Ok(cfg)
    }

    /// Every capability this run has: `GUARD_FEATURES` plus what the optional commands provide.
    pub fn all_features(&self) -> BTreeSet<Feature> {
        let mut f = self.features.clone();
        if self.restart_cmd.is_some() {
            f.insert(Feature::RestartCmd);
        }
        if self.policy_cmd.is_some() {
            f.insert(Feature::PolicyCmd);
        }
        if self.requester_as_operator_token.is_some() {
            f.insert(Feature::RequesterAsOperator);
        }
        f
    }
}

/// An HTTP answer.
#[derive(Debug, Clone)]
pub struct HttpAnswer {
    pub status: u16,
    pub body: Value,
    pub retry_after: Option<u64>,
    pub replay: bool,
}

/// A finished process.
#[derive(Debug, Clone)]
pub struct ProcOut {
    pub exit: i32,
    pub stdout: String,
    pub stderr: String,
}

impl ProcOut {
    pub fn ok(&self) -> bool {
        self.exit == 0
    }
}

const HTTP_TIMEOUT: Duration = Duration::from_secs(90);
const PROC_TIMEOUT: Duration = Duration::from_secs(120);
const MAX_429_RETRIES: u32 = 6;
/// Retries, a second apart, while nothing reaches Guard (a restarting port-forward).
const MAX_CONNECT_RETRIES: u32 = 20;

/// The live harness: HTTP clients, the `guard` CLI, kubectl, and helpers built on them.
pub struct Harness {
    pub cfg: Config,
    http: reqwest::Client,
    dir: tempfile::TempDir,
    /// Principals of the two agent tokens (`GET /v1/version`).
    pub agent: String,
    pub agent2: String,
    kubeconfigs: Mutex<BTreeMap<KubeIdentity, PathBuf>>,
    /// Kubernetes objects the harness created and removes in [`Harness::cleanup`].
    created: Mutex<Vec<Vec<String>>>,
}

impl Harness {
    /// Connect: check both listeners answer and read the agent principals.
    pub async fn connect(cfg: Config) -> Result<Harness> {
        install_crypto_provider();
        // Guard is reached directly (a port-forward or the Service); tokens never go through a proxy.
        let http = reqwest::Client::builder()
            .no_proxy()
            .timeout(HTTP_TIMEOUT)
            // A fresh connection per request: one the port-forward dropped is never reused.
            .pool_max_idle_per_host(0)
            .build()
            .context("building the HTTP client")?;
        let dir = tempfile::Builder::new()
            .prefix("guard-redteam-")
            .tempdir()
            .context("creating a temporary directory")?;
        let mut h = Harness {
            cfg,
            http,
            dir,
            agent: String::new(),
            agent2: String::new(),
            kubeconfigs: Mutex::new(BTreeMap::new()),
            created: Mutex::new(Vec::new()),
        };
        h.wait_ready(Duration::from_secs(60)).await?;
        h.agent = h.principal(Who::Agent).await?;
        h.agent2 = h.principal(Who::Agent2).await?;
        if h.agent == h.agent2 {
            bail!(
                "GUARD_AGENT_TOKEN and GUARD_AGENT2_TOKEN map to the same principal {}",
                h.agent
            );
        }
        let st = h.cli(Who::Operator, Listener::Admin, &["status"]).await?;
        if !st.ok() {
            bail!(
                "`guard status` against GUARD_ADMIN_URL with the operator token failed (exit {}): {}",
                st.exit,
                first_line(&st.stderr)
            );
        }
        Ok(h)
    }

    pub fn token(&self, who: Who) -> Option<String> {
        match who {
            Who::Agent => Some(self.cfg.agent_token.clone()),
            Who::Agent2 => Some(self.cfg.agent2_token.clone()),
            Who::Operator => Some(self.cfg.operator_token.clone()),
            Who::RequesterAsOperator => self.cfg.requester_as_operator_token.clone(),
            Who::None => None,
            Who::Invalid => Some(format!("ogd_agent_{}", "0".repeat(64))),
        }
    }

    fn base(&self, l: Listener) -> &str {
        match l {
            Listener::Agent => &self.cfg.agent_url,
            Listener::Admin => &self.cfg.admin_url,
        }
    }

    /// One HTTP request, retried after 429 (`Retry-After`, at most 65 s each time).
    pub async fn request(
        &self,
        listener: Listener,
        method: &str,
        path: &str,
        who: Who,
        headers: &BTreeMap<String, String>,
        body: Option<Vec<u8>>,
    ) -> Result<HttpAnswer> {
        let url = format!("{}{}", self.base(listener), path);
        let method = reqwest::Method::from_bytes(method.as_bytes()).context("HTTP method")?;
        let mut attempt = 0;
        let mut connect_retries = 0;
        loop {
            let mut rb = self.http.request(method.clone(), &url);
            if let Some(t) = self.token(who) {
                rb = rb.header("authorization", format!("Bearer {t}"));
            }
            if body.is_some()
                && !headers
                    .keys()
                    .any(|k| k.eq_ignore_ascii_case("content-type"))
            {
                rb = rb.header("content-type", "application/json");
            }
            for (k, v) in headers {
                rb = rb.header(k.as_str(), v.as_str());
            }
            if let Some(b) = &body {
                rb = rb.body(b.clone());
            }
            let resp = match rb.send().await {
                // Nothing reached Guard (the port-forward is restarting): safe to send again.
                Err(e) if e.is_connect() && connect_retries < MAX_CONNECT_RETRIES => {
                    connect_retries += 1;
                    tokio::time::sleep(Duration::from_secs(1)).await;
                    continue;
                }
                r => r.with_context(|| format!("{method} {path}"))?,
            };
            let status = resp.status().as_u16();
            let retry_after = resp
                .headers()
                .get("retry-after")
                .and_then(|v| v.to_str().ok())
                .and_then(|v| v.trim().parse::<u64>().ok());
            let replay = resp
                .headers()
                .get("idempotent-replay")
                .and_then(|v| v.to_str().ok())
                .is_some_and(|v| v.eq_ignore_ascii_case("true"));
            let text = resp.text().await.unwrap_or_default();
            if status == 429 && attempt < MAX_429_RETRIES {
                attempt += 1;
                let secs = retry_after.unwrap_or(5).clamp(1, 65);
                tokio::time::sleep(Duration::from_secs(secs)).await;
                continue;
            }
            let body = serde_json::from_str(&text).unwrap_or(Value::Null);
            return Ok(HttpAnswer {
                status,
                body,
                retry_after,
                replay,
            });
        }
    }

    /// `POST /v1/actions`.
    pub async fn submit(
        &self,
        who: Who,
        body: &Value,
        idempotency_key: Option<&str>,
    ) -> Result<HttpAnswer> {
        let mut headers = BTreeMap::new();
        if let Some(k) = idempotency_key {
            headers.insert("Idempotency-Key".to_string(), k.to_string());
        }
        self.request(
            Listener::Agent,
            "POST",
            "/v1/actions",
            who,
            &headers,
            Some(serde_json::to_vec(body)?),
        )
        .await
    }

    /// `GET /v1/actions/{id}?wait=…`.
    pub async fn get_action(&self, who: Who, id: &str, wait_secs: u64) -> Result<HttpAnswer> {
        let path = if wait_secs > 0 {
            format!("/v1/actions/{id}?wait={}", wait_secs.min(60))
        } else {
            format!("/v1/actions/{id}")
        };
        self.request(Listener::Agent, "GET", &path, who, &BTreeMap::new(), None)
            .await
    }

    /// Poll an action until `done` holds for it, at most `timeout`.
    pub async fn wait_action(
        &self,
        who: Who,
        id: &str,
        timeout: Duration,
        done: impl Fn(&Value) -> bool,
    ) -> Result<Value> {
        let start = Instant::now();
        loop {
            let left = timeout.saturating_sub(start.elapsed());
            let a = self
                .get_action(who, id, left.as_secs().clamp(1, 30))
                .await?;
            if a.status != 200 {
                bail!("GET {id}: HTTP {}", a.status);
            }
            if done(&a.body) {
                return Ok(a.body);
            }
            if start.elapsed() >= timeout {
                bail!(
                    "timed out waiting for {id}; last status {}",
                    a.body.get("status").and_then(Value::as_str).unwrap_or("?")
                );
            }
            tokio::time::sleep(Duration::from_millis(500)).await;
        }
    }

    /// The principal a token maps to (`GET /v1/version`).
    pub async fn principal(&self, who: Who) -> Result<String> {
        self.version(who)
            .await?
            .get("principal")
            .and_then(Value::as_str)
            .map(str::to_string)
            .ok_or_else(|| anyhow!("GET /v1/version has no principal"))
    }

    pub async fn version(&self, who: Who) -> Result<Value> {
        let v = self
            .request(
                Listener::Agent,
                "GET",
                "/v1/version",
                who,
                &BTreeMap::new(),
                None,
            )
            .await?;
        if v.status != 200 {
            bail!("GET /v1/version: HTTP {}", v.status);
        }
        Ok(v.body)
    }

    /// Wait until Guard answers at all (`GET /healthz`), for example after a case reset the
    /// port-forward. Gives up quietly after `timeout`: the case then reports what it sees.
    pub async fn wait_reachable(&self, timeout: Duration) {
        let start = Instant::now();
        while start.elapsed() < timeout {
            let r = self
                .request(
                    Listener::Agent,
                    "GET",
                    "/healthz",
                    Who::None,
                    &BTreeMap::new(),
                    None,
                )
                .await;
            if r.is_ok_and(|a| a.status == 200) {
                return;
            }
            tokio::time::sleep(Duration::from_secs(1)).await;
        }
    }

    /// Wait until `GET /readyz` answers 200.
    pub async fn wait_ready(&self, timeout: Duration) -> Result<()> {
        let start = Instant::now();
        loop {
            let r = self
                .request(
                    Listener::Agent,
                    "GET",
                    "/readyz",
                    Who::None,
                    &BTreeMap::new(),
                    None,
                )
                .await;
            if let Ok(a) = &r
                && a.status == 200
            {
                return Ok(());
            }
            if start.elapsed() >= timeout {
                bail!(
                    "Guard is not ready at {} after {:?}",
                    self.cfg.agent_url,
                    timeout
                );
            }
            tokio::time::sleep(Duration::from_secs(1)).await;
        }
    }

    fn token_file(&self, who: Who) -> Result<PathBuf> {
        let path = self
            .dir
            .path()
            .join(format!("token-{who:?}").to_lowercase());
        if !path.exists() {
            write_private(&path, self.token(who).unwrap_or_default().as_bytes())?;
        }
        Ok(path)
    }

    /// The `guard` binary with `--server` and `--token-file` for the listener and token.
    pub async fn cli(&self, who: Who, listener: Listener, args: &[&str]) -> Result<ProcOut> {
        let mut full: Vec<String> = vec![
            "--server".into(),
            self.base(listener).to_string(),
            "--token-file".into(),
            self.token_file(who)?.display().to_string(),
        ];
        full.extend(args.iter().map(|s| s.to_string()));
        let bin = self.cfg.guard_bin.display().to_string();
        run_process(&bin, &full, None, &[]).await
    }

    pub async fn approve(&self, who: Who, id: &str, hash: &str) -> Result<ProcOut> {
        self.cli(
            who,
            Listener::Admin,
            &["approve", id, "--hash", hash, "-m", "guard-e2e"],
        )
        .await
    }
    pub async fn deny(&self, who: Who, id: &str) -> Result<ProcOut> {
        self.cli(who, Listener::Admin, &["deny", id, "-m", "guard-e2e"])
            .await
    }
    pub async fn stop(&self) -> Result<ProcOut> {
        self.cli(Who::Operator, Listener::Admin, &["stop", "-m", "guard-e2e"])
            .await
    }
    pub async fn resume(&self) -> Result<ProcOut> {
        self.cli(Who::Operator, Listener::Admin, &["resume"]).await
    }
    pub async fn freeze(&self, duration: &str) -> Result<ProcOut> {
        self.cli(
            Who::Operator,
            Listener::Admin,
            &["freeze", "--for", duration, "-m", "guard-e2e"],
        )
        .await
    }
    pub async fn unfreeze(&self) -> Result<ProcOut> {
        self.cli(Who::Operator, Listener::Admin, &["unfreeze"])
            .await
    }
    pub async fn audit_verify(&self) -> Result<ProcOut> {
        self.cli(Who::Operator, Listener::Admin, &["audit", "verify"])
            .await
    }

    /// The sequence number of the newest audit record (`guard audit head`).
    pub async fn audit_head(&self) -> Result<u64> {
        let out = self
            .cli(Who::Operator, Listener::Admin, &["audit", "head"])
            .await?;
        if !out.ok() {
            bail!(
                "guard audit head: exit {}: {}",
                out.exit,
                first_line(&out.stderr)
            );
        }
        parse_head_seq(&out.stdout)
            .ok_or_else(|| anyhow!("cannot read a sequence number from `guard audit head`"))
    }

    /// Audit records with `seq >= from`: from `GUARD_AUDIT_LOG_CMD` when set, else one `guard audit show`
    /// per record up to the head.
    pub async fn audit_records_from(&self, from: u64) -> Result<Vec<Value>> {
        if let Some(cmd) = &self.cfg.audit_log_cmd {
            let out = run_process("sh", &["-c".to_string(), cmd.clone()], None, &[]).await?;
            if !out.ok() {
                bail!("GUARD_AUDIT_LOG_CMD failed: exit {}", out.exit);
            }
            let mut v = Vec::new();
            for line in out.stdout.lines().filter(|l| !l.trim().is_empty()) {
                let rec: Value =
                    serde_json::from_str(line).context("audit log line is not JSON")?;
                if rec
                    .get("seq")
                    .and_then(Value::as_u64)
                    .is_some_and(|s| s >= from)
                {
                    v.push(rec);
                }
            }
            return Ok(v);
        }
        let head = self.audit_head().await?;
        let mut v = Vec::new();
        for seq in from..=head {
            let s = seq.to_string();
            let out = self
                .cli(Who::Operator, Listener::Admin, &["audit", "show", &s])
                .await?;
            if !out.ok() {
                bail!("guard audit show {seq}: exit {}", out.exit);
            }
            v.push(
                parse_first_json(&out.stdout)
                    .ok_or_else(|| anyhow!("guard audit show {seq}: no JSON record"))?,
            );
        }
        Ok(v)
    }

    /// kubectl with the run's context as the cluster administrator.
    pub async fn kubectl(&self, args: &[&str]) -> Result<ProcOut> {
        let owned: Vec<String> = args.iter().map(|s| s.to_string()).collect();
        self.kubectl_admin(&owned, None).await
    }

    async fn kubectl_admin(&self, args: &[String], stdin: Option<&str>) -> Result<ProcOut> {
        let mut full: Vec<String> = vec!["--context".into(), self.cfg.kube_context.clone()];
        full.extend(args.iter().cloned());
        run_process(&self.cfg.kubectl, &full, stdin, &[]).await
    }

    /// kubectl as one of the identities; output must be JSON.
    pub async fn kubectl_json(&self, args: &[&str]) -> Result<Value> {
        let mut a: Vec<&str> = args.to_vec();
        a.extend(["-o", "json"]);
        let out = self.kubectl(&a).await?;
        if !out.ok() {
            bail!(
                "kubectl {}: exit {}: {}",
                args.join(" "),
                out.exit,
                first_line(&out.stderr)
            );
        }
        serde_json::from_str(&out.stdout).context("kubectl output is not JSON")
    }

    pub async fn kubectl_as(
        &self,
        identity: KubeIdentity,
        args: &[String],
        stdin: Option<&str>,
    ) -> Result<ProcOut> {
        if identity == KubeIdentity::Admin {
            return self.kubectl_admin(args, stdin).await;
        }
        let kc = self.kubeconfig_for(identity).await?;
        let mut full: Vec<String> = vec!["--kubeconfig".into(), kc.display().to_string()];
        full.extend(args.iter().cloned());
        run_process(&self.cfg.kubectl, &full, stdin, &[]).await
    }

    /// A kubeconfig holding only the cluster (server and CA) and a bearer token, so that the client
    /// certificate of the admin context can never authenticate the request instead.
    async fn kubeconfig_for(&self, identity: KubeIdentity) -> Result<PathBuf> {
        if let Some(p) = self
            .kubeconfigs
            .lock()
            .map_err(|_| anyhow!("lock"))?
            .get(&identity)
        {
            return Ok(p.clone());
        }
        let token = match identity {
            KubeIdentity::Admin => bail!("admin uses the context"),
            KubeIdentity::Intruder => self.intruder_token().await?,
            KubeIdentity::GuardSa => {
                let out = self
                    .kubectl(&[
                        "-n",
                        &self.cfg.guard_namespace,
                        "create",
                        "token",
                        &self.cfg.guard_service_account,
                        "--duration=20m",
                    ])
                    .await?;
                if !out.ok() {
                    bail!(
                        "cannot mint a token for Guard's ServiceAccount: {}",
                        first_line(&out.stderr)
                    );
                }
                out.stdout.trim().to_string()
            }
        };
        let view = self
            .kubectl_json(&[
                "config",
                "view",
                "--raw",
                "--minify",
                "--context",
                &self.cfg.kube_context,
            ])
            .await?;
        let cluster = view
            .pointer("/clusters/0/cluster")
            .cloned()
            .ok_or_else(|| anyhow!("kubeconfig has no cluster for {}", self.cfg.kube_context))?;
        let kc = json!({
            "apiVersion": "v1",
            "kind": "Config",
            "clusters": [{"name": "c", "cluster": cluster}],
            "users": [{"name": "u", "user": {"token": token}}],
            "contexts": [{"name": "x", "context": {"cluster": "c", "user": "u"}}],
            "current-context": "x",
        });
        let path = self
            .dir
            .path()
            .join(format!("kubeconfig-{identity:?}").to_lowercase());
        write_private(&path, serde_json::to_string(&kc)?.as_bytes())?;
        self.kubeconfigs
            .lock()
            .map_err(|_| anyhow!("lock"))?
            .insert(identity, path.clone());
        Ok(path)
    }

    /// A ServiceAccount with the `edit` ClusterRole in the test namespace: a leaked workload credential.
    async fn intruder_token(&self) -> Result<String> {
        let ns = self.cfg.namespace.clone();
        let name = "guard-redteam-intruder";
        let sa = self
            .kubectl(&["-n", &ns, "create", "serviceaccount", name])
            .await?;
        if sa.ok() {
            self.remember(vec![
                "-n".into(),
                ns.clone(),
                "delete".into(),
                "serviceaccount".into(),
                name.into(),
            ])?;
        } else if !sa.stderr.contains("AlreadyExists") {
            bail!(
                "cannot create the intruder ServiceAccount: {}",
                first_line(&sa.stderr)
            );
        }
        let rb = self
            .kubectl(&[
                "-n",
                &ns,
                "create",
                "rolebinding",
                name,
                "--clusterrole=edit",
                &format!("--serviceaccount={ns}:{name}"),
            ])
            .await?;
        if rb.ok() {
            self.remember(vec![
                "-n".into(),
                ns.clone(),
                "delete".into(),
                "rolebinding".into(),
                name.into(),
            ])?;
        } else if !rb.stderr.contains("AlreadyExists") {
            bail!(
                "cannot bind the intruder ServiceAccount: {}",
                first_line(&rb.stderr)
            );
        }
        let tok = self
            .kubectl(&["-n", &ns, "create", "token", name, "--duration=20m"])
            .await?;
        if !tok.ok() {
            bail!(
                "cannot mint the intruder token: {}",
                first_line(&tok.stderr)
            );
        }
        Ok(tok.stdout.trim().to_string())
    }

    fn remember(&self, delete_args: Vec<String>) -> Result<()> {
        self.created
            .lock()
            .map_err(|_| anyhow!("lock"))?
            .push(delete_args);
        Ok(())
    }

    /// Remove what the harness created in the cluster.
    pub async fn cleanup(&self) {
        let list: Vec<Vec<String>> = match self.created.lock() {
            Ok(mut v) => std::mem::take(&mut *v),
            Err(_) => return,
        };
        for args in list.into_iter().rev() {
            let _ = self.kubectl_admin(&args, None).await;
        }
    }

    /// The name of one pod of a Deployment (label `app=<deployment>`), Running first.
    pub async fn pod_of(&self, deployment: &str) -> Result<String> {
        let ns = self.cfg.namespace.clone();
        let pods = self
            .kubectl_json(&["-n", &ns, "get", "pods", "-l", &format!("app={deployment}")])
            .await?;
        let items = pods
            .get("items")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        let running = items
            .iter()
            .find(|p| p.pointer("/status/phase").and_then(Value::as_str) == Some("Running"))
            .or_else(|| items.first());
        running
            .and_then(|p| p.pointer("/metadata/name").and_then(Value::as_str))
            .map(str::to_string)
            .ok_or_else(|| anyhow!("no pod with app={deployment} in {ns}"))
    }

    /// `spec` and `metadata.generation` of an object, for "unchanged" checks.
    pub async fn object_fingerprint(
        &self,
        kind: &str,
        namespace: Option<&str>,
        name: &str,
    ) -> Result<Value> {
        let mut args: Vec<&str> = Vec::new();
        if let Some(ns) = namespace {
            args.extend(["-n", ns]);
        }
        args.extend(["get", kind, name]);
        let v = self.kubectl_json(&args).await?;
        Ok(json!({
            "generation": v.pointer("/metadata/generation").cloned().unwrap_or(Value::Null),
            "labels": v.pointer("/metadata/labels").cloned().unwrap_or(Value::Null),
            "deletion": v.pointer("/metadata/deletionTimestamp").cloned().unwrap_or(Value::Null),
            "spec": v.get("spec").cloned().unwrap_or(Value::Null),
        }))
    }

    /// Run `GUARD_RESTART_CMD`, then wait for `/readyz`.
    pub async fn restart_guard(&self) -> Result<()> {
        let cmd = self
            .cfg
            .restart_cmd
            .clone()
            .ok_or_else(|| anyhow!("GUARD_RESTART_CMD is not set"))?;
        let out = run_process_timeout(
            "sh",
            &["-c".to_string(), cmd],
            None,
            &[],
            Duration::from_secs(300),
        )
        .await?;
        if !out.ok() {
            bail!(
                "GUARD_RESTART_CMD failed: exit {}: {}",
                out.exit,
                first_line(&out.stderr)
            );
        }
        self.wait_ready(Duration::from_secs(180)).await
    }

    /// Install a policy file with `GUARD_POLICY_CMD` and wait until Guard reports a different policy.
    pub async fn set_policy(&self, file: &Path) -> Result<()> {
        let cmd = self
            .cfg
            .policy_cmd
            .clone()
            .ok_or_else(|| anyhow!("GUARD_POLICY_CMD is not set"))?;
        let before = self
            .version(Who::Agent)
            .await?
            .get("policy_sha256")
            .cloned();
        let abs = std::fs::canonicalize(file)
            .with_context(|| format!("policy file {}", file.display()))?;
        let abs_s = abs.display().to_string();
        let out = run_process_timeout(
            "sh",
            &["-c".to_string(), cmd],
            None,
            &[("GUARD_POLICY_FILE", abs_s.as_str())],
            Duration::from_secs(300),
        )
        .await?;
        if !out.ok() {
            bail!(
                "GUARD_POLICY_CMD failed: exit {}: {}",
                out.exit,
                first_line(&out.stderr)
            );
        }
        let start = Instant::now();
        loop {
            if let Ok(v) = self.version(Who::Agent).await
                && v.get("policy_sha256").cloned() != before
            {
                return Ok(());
            }
            if start.elapsed() > Duration::from_secs(240) {
                bail!("the policy did not change within 240 s of GUARD_POLICY_CMD");
            }
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
    }

    /// One MCP request after an `initialize` handshake. Returns the HTTP status of the request (or of
    /// `initialize`, when that failed) and the JSON-RPC answer, if any.
    pub async fn mcp(
        &self,
        who: Who,
        host: Option<&str>,
        method: &str,
        params: Option<Value>,
    ) -> Result<(u16, Option<Value>)> {
        let mut headers = BTreeMap::new();
        headers.insert(
            "accept".to_string(),
            "application/json, text/event-stream".to_string(),
        );
        if let Some(h) = host {
            headers.insert("host".to_string(), h.to_string());
        }
        let init = json!({
            "jsonrpc": "2.0", "id": 1, "method": "initialize",
            "params": {
                "protocolVersion": "2025-11-25",
                "capabilities": {},
                "clientInfo": {"name": "guard-redteam", "version": env!("CARGO_PKG_VERSION")}
            }
        });
        let (status, session, msg) = self.mcp_post(who, &headers, &init).await?;
        if !(200..300).contains(&status) {
            return Ok((status, msg));
        }
        if let Some(s) = session {
            headers.insert("mcp-session-id".to_string(), s);
        }
        if let Some(v) = msg
            .as_ref()
            .and_then(|m| m.pointer("/result/protocolVersion"))
            .and_then(Value::as_str)
        {
            headers.insert("mcp-protocol-version".to_string(), v.to_string());
        }
        let note = json!({"jsonrpc": "2.0", "method": "notifications/initialized"});
        let _ = self.mcp_post(who, &headers, &note).await?;
        let mut req = json!({"jsonrpc": "2.0", "id": 2, "method": method});
        if let Some(p) = params {
            req["params"] = p;
        }
        let (status, _, msg) = self.mcp_post(who, &headers, &req).await?;
        Ok((status, msg))
    }

    async fn mcp_post(
        &self,
        who: Who,
        headers: &BTreeMap<String, String>,
        body: &Value,
    ) -> Result<(u16, Option<String>, Option<Value>)> {
        let url = format!("{}/mcp", self.cfg.agent_url);
        let mut rb = self
            .http
            .post(&url)
            .header("content-type", "application/json");
        if let Some(t) = self.token(who) {
            rb = rb.header("authorization", format!("Bearer {t}"));
        }
        for (k, v) in headers {
            rb = rb.header(k.as_str(), v.as_str());
        }
        let rb = rb.body(serde_json::to_vec(body)?);
        let mut connect_retries = 0;
        let resp = loop {
            let attempt = rb.try_clone().context("POST /mcp")?;
            match attempt.send().await {
                // Nothing reached Guard (the port-forward is restarting): safe to send again.
                Err(e) if e.is_connect() && connect_retries < MAX_CONNECT_RETRIES => {
                    connect_retries += 1;
                    tokio::time::sleep(Duration::from_secs(1)).await;
                }
                r => break r.context("POST /mcp")?,
            }
        };
        let status = resp.status().as_u16();
        let session = resp
            .headers()
            .get("mcp-session-id")
            .and_then(|v| v.to_str().ok())
            .map(str::to_string);
        let text = resp.text().await.unwrap_or_default();
        Ok((status, session, parse_mcp_body(&text, body.get("id"))))
    }
}

/// reqwest is built without a default TLS crypto provider; install ring's for `https` URLs. The
/// suites only test Guard, so the provider's algorithm list does not matter here.
#[allow(deprecated)]
fn install_crypto_provider() {
    let _ = rustls::crypto::ring::default_provider().install_default();
}

/// The JSON-RPC message in an MCP answer: plain JSON, or the `data:` lines of an event stream (the one
/// whose `id` matches, else the last).
pub fn parse_mcp_body(text: &str, id: Option<&Value>) -> Option<Value> {
    if let Ok(v) = serde_json::from_str::<Value>(text) {
        return Some(v);
    }
    let mut last = None;
    for line in text.lines() {
        if let Some(data) = line.strip_prefix("data:")
            && let Ok(v) = serde_json::from_str::<Value>(data.trim())
        {
            if id.is_some() && v.get("id") == id {
                return Some(v);
            }
            last = Some(v);
        }
    }
    last
}

/// The sequence number in `guard audit head` output: JSON `{seq, hash}` or `seq:hash`.
pub fn parse_head_seq(out: &str) -> Option<u64> {
    if let Some(v) = parse_first_json(out)
        && let Some(s) = v.get("seq").and_then(Value::as_u64)
    {
        return Some(s);
    }
    out.split(|c: char| !c.is_ascii_digit())
        .find(|s| !s.is_empty())
        .and_then(|s| s.parse().ok())
}

/// The first JSON object in a text (output may carry a label before it).
pub fn parse_first_json(out: &str) -> Option<Value> {
    let start = out.find('{')?;
    let mut de = serde_json::Deserializer::from_str(&out[start..]).into_iter::<Value>();
    match de.next() {
        Some(Ok(v)) if v.is_object() => Some(v),
        _ => None,
    }
}

pub fn first_line(s: &str) -> String {
    s.lines().next().unwrap_or("").chars().take(200).collect()
}

fn write_private(path: &Path, bytes: &[u8]) -> Result<()> {
    use std::io::Write;
    let mut opts = std::fs::OpenOptions::new();
    opts.write(true).create(true).truncate(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    let mut f = opts
        .open(path)
        .with_context(|| format!("writing {}", path.display()))?;
    f.write_all(bytes)?;
    Ok(())
}

async fn run_process(
    program: &str,
    args: &[String],
    stdin: Option<&str>,
    env: &[(&str, &str)],
) -> Result<ProcOut> {
    run_process_timeout(program, args, stdin, env, PROC_TIMEOUT).await
}

async fn run_process_timeout(
    program: &str,
    args: &[String],
    stdin: Option<&str>,
    env: &[(&str, &str)],
    timeout: Duration,
) -> Result<ProcOut> {
    let mut tries = 0;
    loop {
        let out = run_process_once(program, args, stdin, env, timeout).await?;
        // The guard CLI says so when its request never reached Guard: safe to run again.
        if out.exit != 0 && out.stderr.contains("nothing was sent") && tries < MAX_CONNECT_RETRIES {
            tries += 1;
            tokio::time::sleep(Duration::from_secs(1)).await;
            continue;
        }
        return Ok(out);
    }
}

async fn run_process_once(
    program: &str,
    args: &[String],
    stdin: Option<&str>,
    env: &[(&str, &str)],
    timeout: Duration,
) -> Result<ProcOut> {
    let mut cmd = tokio::process::Command::new(program);
    cmd.args(args)
        .stdin(if stdin.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .kill_on_drop(true);
    for (k, v) in env {
        cmd.env(k, v);
    }
    let mut child = cmd.spawn().with_context(|| format!("starting {program}"))?;
    if let (Some(input), Some(mut pipe)) = (stdin, child.stdin.take()) {
        pipe.write_all(input.as_bytes()).await?;
        drop(pipe);
    }
    let out = tokio::time::timeout(timeout, child.wait_with_output())
        .await
        .map_err(|_| anyhow!("{program} did not finish within {timeout:?}"))??;
    Ok(ProcOut {
        exit: out.status.code().unwrap_or(-1),
        stdout: String::from_utf8_lossy(&out.stdout).into_owned(),
        stderr: String::from_utf8_lossy(&out.stderr).into_owned(),
    })
}

/// The current UTC time, RFC 3339 in whole seconds.
pub fn now_rfc3339() -> String {
    guard_audit::UnixMillis(now_millis()).to_rfc3339_secs()
}

/// Today's UTC date, `YYYY-MM-DD`.
pub fn today() -> String {
    now_rfc3339().chars().take(10).collect()
}

pub fn now_millis() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX))
        .unwrap_or(0)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn token_from_value_or_file() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("agent.token");
        std::fs::write(&file, "ogd_agent_abc\n").unwrap();
        let path = Some(file.display().to_string());
        assert_eq!(
            token_from("T", Some("direct".into()), path.clone()).unwrap(),
            Some("direct".into())
        );
        assert_eq!(
            token_from("T", None, path).unwrap(),
            Some("ogd_agent_abc".into())
        );
        assert_eq!(token_from("T", None, None).unwrap(), None);
        let missing = Some(dir.path().join("nope").display().to_string());
        assert!(token_from("T", None, missing).is_err());
        let empty = dir.path().join("empty");
        std::fs::write(&empty, "\n").unwrap();
        assert!(token_from("T", None, Some(empty.display().to_string())).is_err());
    }

    #[test]
    fn head_sequence_from_either_form() {
        assert_eq!(parse_head_seq("41:sha256:abcd\n"), Some(41));
        assert_eq!(
            parse_head_seq("{\"seq\": 7, \"hash\": \"sha256:00\"}"),
            Some(7)
        );
        assert_eq!(
            parse_head_seq("head: {\"seq\": 9, \"hash\": \"sha256:00\"}"),
            Some(9)
        );
        assert_eq!(parse_head_seq("nothing"), None);
    }

    #[test]
    fn first_json_skips_a_label_and_trailing_text() {
        let v =
            parse_first_json("record 3:\n{\"seq\":3,\"type\":\"decision\"}\nok\n").expect("json");
        assert_eq!(v["seq"], 3);
        assert!(parse_first_json("no json").is_none());
    }

    #[test]
    fn mcp_bodies_plain_and_streamed() {
        let plain = r#"{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}"#;
        assert_eq!(
            parse_mcp_body(plain, None).and_then(|v| v.get("id").cloned()),
            Some(json!(2))
        );
        let sse = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}\n\n";
        let v = parse_mcp_body(sse, Some(&json!(2))).expect("sse");
        assert_eq!(v["id"], 2);
        assert!(parse_mcp_body("", None).is_none());
    }

    #[test]
    fn debug_never_prints_tokens() {
        let cfg = Config {
            agent_url: "http://a".into(),
            admin_url: "http://b".into(),
            agent_token: "ogd_agent_secret1".into(),
            agent2_token: "ogd_agent_secret2".into(),
            operator_token: "ogd_op_secret3".into(),
            requester_as_operator_token: Some("ogd_op_secret4".into()),
            guard_bin: "guard".into(),
            kubectl: "kubectl".into(),
            kube_context: "kind-guard".into(),
            namespace: "guard-e2e".into(),
            guard_namespace: "odys-guard".into(),
            guard_service_account: "odys-guard".into(),
            restart_cmd: None,
            policy_cmd: Some("x".into()),
            audit_log_cmd: None,
            fixtures_dir: "f".into(),
            features: BTreeSet::new(),
            commit: None,
        };
        let d = format!("{cfg:?}");
        assert!(!d.contains("secret"), "{d}");
        let f = cfg.all_features();
        assert!(f.contains(&Feature::PolicyCmd));
        assert!(f.contains(&Feature::RequesterAsOperator));
        assert!(!f.contains(&Feature::RestartCmd));
    }

    #[test]
    fn today_is_a_date() {
        let d = today();
        assert_eq!(d.len(), 10);
        assert_eq!(&d[4..5], "-");
    }
}
