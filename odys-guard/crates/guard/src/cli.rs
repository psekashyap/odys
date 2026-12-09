//! Command-line wiring. Each subcommand is a thin layer over the library crates.

use clap::{Parser, Subcommand};
use guard::client::{ClientError, DEFAULT_ADMIN_URL, DEFAULT_AGENT_URL, GuardClient, HttpBackend};
use guard::kubectl::{self, Translation};
use guard::render;
use guard_core::reason::{Mode, Status};
use guard_core::resource::{ActionResource, VerdictView};
use guard_server::config::ServerConfig;
use serde_json::{Map, Value, json};
use std::ffi::OsString;
use std::io::{BufRead, IsTerminal, Write};
use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

#[derive(Parser, Debug)]
#[command(
    name = "guard",
    version,
    about = "ODYS Guard: typed, approved, audited Kubernetes actions for AI agents"
)]
pub struct Cli {
    /// Guard server URL (agent listener for client commands, admin listener for operator commands).
    #[arg(long, global = true, env = "GUARD_SERVER")]
    pub server: Option<String>,
    /// File holding a Guard token (agent token for `kubectl`/`mcp`, operator token for operator commands).
    #[arg(long, global = true, env = "GUARD_TOKEN_FILE")]
    pub token_file: Option<PathBuf>,
    #[command(subcommand)]
    pub command: Command,
}

#[derive(Subcommand, Debug)]
pub enum Command {
    /// Run the Guard server.
    Serve {
        #[arg(long)]
        config: PathBuf,
        #[arg(long)]
        kubeconfig: Option<PathBuf>,
        #[arg(long)]
        strict_rbac: bool,
        /// Can only make the policy's mode stricter: shadow or dry_run.
        #[arg(long)]
        mode: Option<String>,
    },
    /// MCP over stdio, bridged to a Guard server with an agent token.
    Mcp,
    /// A small, exact subset of kubectl, submitted to Guard as typed actions.
    Kubectl {
        #[arg(trailing_var_arg = true, allow_hyphen_values = true)]
        args: Vec<String>,
    },
    /// List requests awaiting approval.
    Pending,
    /// Show one request.
    Show { id: String },
    /// Approve one request after showing it.
    Approve {
        id: String,
        /// Required without a terminal: the action hash being approved.
        #[arg(long)]
        hash: Option<String>,
        #[arg(short = 'm', long)]
        message: Option<String>,
    },
    /// Deny one request.
    Deny {
        id: String,
        #[arg(short = 'm', long)]
        message: Option<String>,
    },
    /// Open the local approval page (prints a one-time URL).
    Ui,
    /// Engage STOP.
    Stop {
        #[arg(short = 'm', long)]
        message: Option<String>,
    },
    /// Clear Guard's STOP latch.
    Resume,
    /// Start an ad-hoc change freeze.
    Freeze {
        #[arg(long = "for")]
        duration: String,
        #[arg(short = 'm', long)]
        message: Option<String>,
    },
    /// End the ad-hoc freeze.
    Unfreeze,
    /// Guard's own state.
    Status,
    /// Audit log tools.
    Audit {
        #[command(subcommand)]
        command: AuditCommand,
    },
    /// Policy tools.
    Policy {
        #[command(subcommand)]
        command: PolicyCommand,
    },
    /// Generate a token.
    Token {
        #[command(subcommand)]
        command: TokenCommand,
    },
    /// The red-team suite.
    Redteam {
        #[command(subcommand)]
        command: RedteamCommand,
    },
}

#[derive(Subcommand, Debug)]
pub enum AuditCommand {
    /// Verify the hash chain (of a state directory, or through the server).
    Verify {
        #[arg(long)]
        state_dir: Option<PathBuf>,
        /// A published head `seq:hash` that the log must contain.
        #[arg(long)]
        anchor: Option<String>,
    },
    /// Replay a log offline and check every record against Guard's rules, with a checker that
    /// shares no code with the kernel. Exit 0: the log conforms; 1: a violation; 2: usage or I/O.
    Conform {
        /// A state directory as Guard writes it, or one log file.
        path: PathBuf,
        /// A published head `seq:hash` that the log must contain; what follows it grants nothing.
        #[arg(long)]
        anchor: Option<String>,
    },
    Show {
        seq: u64,
        #[arg(long)]
        state_dir: Option<PathBuf>,
    },
    Head {
        #[arg(long)]
        state_dir: Option<PathBuf>,
    },
    /// In recovery mode: accept the loss and continue from what verifies.
    AcceptLoss,
}

#[derive(Subcommand, Debug)]
pub enum PolicyCommand {
    Validate {
        file: PathBuf,
        #[arg(long, default_value = "odys-guard")]
        guard_namespace: String,
    },
    Show {
        file: Option<PathBuf>,
        #[arg(long)]
        effective: bool,
    },
    Explain {
        #[arg(long)]
        file: Option<PathBuf>,
        #[arg(long)]
        action: String,
        #[arg(long)]
        namespace: Option<String>,
        #[arg(long)]
        requester: String,
    },
}

#[derive(Subcommand, Debug)]
pub enum TokenCommand {
    /// Print a new token once and the line for the tokens file.
    New {
        /// `agent:<name>` or `operator:<name>`.
        principal: String,
    },
}

#[derive(Subcommand, Debug)]
pub enum RedteamCommand {
    Run {
        #[arg(long, default_value = "redteam/cases")]
        cases: PathBuf,
        #[arg(long, default_value = "redteam/out")]
        out: PathBuf,
    },
}

/// `guard [--server URL] [--token-file PATH] kubectl <args…>`: everything after the word `kubectl` is
/// kubectl's, so the client flags are taken only before it (API.md section 13). Returns the arguments
/// for clap and, for a kubectl invocation, the raw kubectl arguments.
fn split_kubectl(argv: &[OsString]) -> (Vec<OsString>, Option<Vec<String>>) {
    let mut i = 1;
    while i < argv.len() {
        let Some(a) = argv[i].to_str() else {
            break;
        };
        match a {
            "kubectl" => {
                let rest = argv[i + 1..]
                    .iter()
                    .map(|s| s.to_string_lossy().into_owned())
                    .collect();
                return (argv[..=i].to_vec(), Some(rest));
            }
            "--server" | "--token-file" => i += 2,
            s if s.starts_with("--server=") || s.starts_with("--token-file=") => i += 1,
            _ => break,
        }
    }
    (argv.to_vec(), None)
}

/// Exit codes of `guard kubectl` (API.md section 13); every other command exits 0 or 1.
pub fn exit_code(status: Status) -> u8 {
    match status {
        Status::Executed => 0,
        Status::PendingApproval => 2,
        Status::Denied => 3,
        Status::Blocked => 4,
        Status::Failed => 5,
    }
}

struct Globals {
    server: Option<String>,
    token_file: Option<PathBuf>,
}

impl Globals {
    fn client(&self, default_url: &str) -> Result<GuardClient, ClientError> {
        let token_file = self.token_file.as_ref().ok_or_else(|| {
            ClientError::Config("no token file: pass --token-file or set GUARD_TOKEN_FILE".into())
        })?;
        GuardClient::from_token_file(self.server.as_deref().unwrap_or(default_url), token_file)
    }
}

fn fail(e: impl std::fmt::Display) -> ExitCode {
    eprintln!("guard: {}", render::sanitize_text(&e.to_string(), false));
    ExitCode::from(1)
}

fn block_on<F: std::future::Future<Output = ExitCode>>(f: F) -> ExitCode {
    match tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
    {
        Ok(rt) => rt.block_on(f),
        Err(e) => fail(format!("cannot start the async runtime: {e}")),
    }
}

pub fn run() -> ExitCode {
    let argv: Vec<OsString> = std::env::args_os().collect();
    let (clap_argv, kubectl_args) = split_kubectl(&argv);
    let Cli {
        server,
        token_file,
        command,
    } = Cli::parse_from(clap_argv);
    let g = Globals { server, token_file };
    match command {
        Command::Policy {
            command:
                PolicyCommand::Validate {
                    file,
                    guard_namespace,
                },
        } => {
            let text = match std::fs::read_to_string(&file) {
                Ok(t) => t,
                Err(e) => {
                    eprintln!("cannot read {}: {e}", file.display());
                    return ExitCode::from(1);
                }
            };
            match guard_core::policy::load_policy_str(&text, &guard_namespace) {
                Ok(p) => {
                    for w in p.warnings() {
                        eprintln!("warning: {w}");
                    }
                    println!("valid: {}", guard_core::policy::policy_sha256(&p));
                    ExitCode::SUCCESS
                }
                Err(guard_core::policy::PolicyError::Invalid(problems)) => {
                    // One problem per line, `path: problem` (POLICY.md section 19).
                    for p in problems {
                        eprintln!("{p}");
                    }
                    ExitCode::from(1)
                }
            }
        }
        Command::Policy {
            command: PolicyCommand::Show { file, effective },
        } => policy_show(file.as_deref(), effective),
        Command::Policy {
            command:
                PolicyCommand::Explain {
                    file,
                    action,
                    namespace,
                    requester,
                },
        } => policy_explain(file.as_deref(), &action, namespace.as_deref(), &requester),
        Command::Serve {
            config,
            kubeconfig,
            strict_rbac,
            mode,
        } => {
            let mode = match mode.as_deref().map(|m| (m, Mode::parse(m))) {
                None => None,
                Some((_, Some(m @ (Mode::Shadow | Mode::DryRun)))) => Some(m),
                Some((m, _)) => {
                    return fail(format!(
                        "--mode {m:?}: only shadow or dry_run (a stricter mode) may be given"
                    ));
                }
            };
            let cfg = match guard_server::config::load_config(&config) {
                Ok(c) => c,
                Err(e) => return fail(e),
            };
            match run_serve(
                cfg,
                ServeFlags {
                    kubeconfig,
                    strict_rbac,
                    mode,
                },
            ) {
                Ok(()) => ExitCode::SUCCESS,
                Err(e) => fail(e),
            }
        }
        Command::Mcp => block_on(mcp(g)),
        Command::Kubectl { .. } => block_on(kubectl_cmd(g, kubectl_args.unwrap_or_default())),
        Command::Pending => block_on(pending(g)),
        Command::Show { id } => block_on(show(g, id)),
        Command::Approve { id, hash, message } => block_on(approve(g, id, hash, message)),
        Command::Deny { id, message } => block_on(deny(g, id, message)),
        Command::Ui => block_on(ui(g)),
        Command::Stop { message } => block_on(admin_status(g, AdminOp::Stop(message))),
        Command::Resume => block_on(admin_status(g, AdminOp::Resume)),
        Command::Freeze { duration, message } => match guard_audit::Dur::parse(&duration) {
            Ok(d) if d.0 > 0 => block_on(admin_status(g, AdminOp::Freeze(d, message))),
            _ => fail(format!(
                "--for {duration:?}: a duration such as 30m, 2h or 1d"
            )),
        },
        Command::Unfreeze => block_on(admin_status(g, AdminOp::Unfreeze)),
        Command::Status => block_on(admin_status(g, AdminOp::Status)),
        Command::Audit { command } => block_on(audit(g, command)),
        Command::Token {
            command: TokenCommand::New { principal },
        } => token_new(&principal),
        Command::Redteam {
            command: RedteamCommand::Run { cases, out },
        } => redteam_run(&cases, &out),
    }
}

// --- serve ------------------------------------------------------------------------------------

/// The flags of `guard serve` that are not configuration file settings (DESIGN.md section 14). Read by
/// the engine wiring of `run_serve`.
#[derive(Debug, Clone)]
pub struct ServeFlags {
    pub kubeconfig: Option<PathBuf>,
    pub strict_rbac: bool,
    /// Only ever stricter than the policy's mode.
    pub mode: Option<Mode>,
}

/// Run the Guard server with a validated configuration. Wired to the engine by the engine lane.
/// A policy file, or the built-in default when none is given.
fn read_policy(file: Option<&std::path::Path>) -> Result<guard_core::policy::Policy, String> {
    let Some(file) = file else {
        return Ok(guard_core::policy::Policy::builtin_default());
    };
    let text = std::fs::read_to_string(file)
        .map_err(|e| format!("cannot read {}: {e}", file.display()))?;
    guard_core::policy::load_policy_str(&text, "odys-guard").map_err(
        |guard_core::policy::PolicyError::Invalid(problems)| {
            problems
                .iter()
                .map(ToString::to_string)
                .collect::<Vec<_>>()
                .join("\n")
        },
    )
}

/// `guard policy show [FILE] [--effective]`: the file as written, or with `--effective` the policy
/// with every default filled in (POLICY.md section 19), as JSON.
fn policy_show(file: Option<&std::path::Path>, effective: bool) -> ExitCode {
    if !effective && let Some(f) = file {
        return match std::fs::read_to_string(f) {
            Ok(t) => {
                print!("{t}");
                ExitCode::SUCCESS
            }
            Err(e) => fail(format!("cannot read {}: {e}", f.display())),
        };
    }
    match read_policy(file) {
        Ok(p) => match serde_json::to_string_pretty(&p) {
            Ok(t) => {
                println!("{t}");
                ExitCode::SUCCESS
            }
            Err(e) => fail(e),
        },
        Err(e) => fail(e),
    }
}

/// `guard policy explain --action A [--namespace N] --requester R [--file F]`: the effective limits for
/// one case and the key each comes from (POLICY.md section 19).
fn policy_explain(
    file: Option<&std::path::Path>,
    action: &str,
    namespace: Option<&str>,
    requester: &str,
) -> ExitCode {
    use guard_core::policy::Tier;
    let p = match read_policy(file) {
        Ok(p) => p,
        Err(e) => return fail(e),
    };
    let Some(name) = guard_core::action::ActionName::parse(action) else {
        println!("tier: deny  (unknown action: Guard refuses it)");
        return ExitCode::SUCCESS;
    };
    let c = p.common(name);
    let me = p.requester(requester);
    let switched_off = p.experimental.switch_for(name).filter(|(_, on)| !on);
    let tier = match me {
        _ if let Some((switch, _)) = switched_off => {
            format!("deny  (experimental.{switch} is off)")
        }
        None => "deny  (requester not listed in requesters[])".to_string(),
        Some(r) if !r.actions.matches(action) => {
            format!("deny  (requesters[{requester}].actions does not include {action})")
        }
        Some(r) if r.always_require_approval && c.tier == Tier::Auto => {
            format!("approval  (requesters[{requester}].always_require_approval)")
        }
        Some(_) => format!("{:?}  (actions.{action}.tier)", c.tier).to_lowercase(),
    };
    println!("action: {action}");
    println!("requester: {requester}");
    println!("tier: {tier}");
    if matches!(action, "restart" | "scale" | "delete_pod") {
        println!(
            "StatefulSet and DaemonSet targets: {}  (experimental.statefulset_daemonset)",
            if p.experimental.statefulset_daemonset {
                "on"
            } else {
                "off"
            }
        );
    }
    if let Some(ns) = namespace {
        let allowed = p.namespace_allowed(ns, "odys-guard");
        let in_scope = me.is_some_and(|r| r.namespaces.matches(ns));
        println!(
            "namespace {ns}: {}  (namespaces.allow{})",
            if allowed && in_scope {
                "allowed"
            } else {
                "refused"
            },
            if allowed && !in_scope {
                format!(", requesters[{requester}].namespaces")
            } else {
                String::new()
            }
        );
    }
    println!("cooldown: {}  (actions.{action}.cooldown)", c.cooldown);
    if let Some(b) = c.budget {
        println!(
            "budget: {} per {}  (actions.{action}.budget)",
            b.capacity, b.refill_every
        );
    }
    if let Some(r) = me {
        let b = p.requester_budget(r);
        let key = if r.budget.is_some() {
            format!("requesters[{requester}].budget")
        } else {
            "budgets.per_requester".to_string()
        };
        println!(
            "requester budget: {} per {}  ({key})",
            b.capacity, b.refill_every
        );
    }
    println!(
        "namespace cooldown: {}  (cooldowns.namespace); global: {}  (cooldowns.global)",
        p.cooldowns.namespace, p.cooldowns.global
    );
    println!(
        "outcome window: {}  (actions.{action}.outcome.window or outcome.window)",
        c.outcome_window
    );
    println!("compensate: {:?}  (outcome.compensate)", c.compensate);
    if let Ok(serde_json::Value::Object(all)) = serde_json::to_value(&p.actions)
        && let Some(serde_json::Value::Object(settings)) = all.get(action)
    {
        for (k, v) in settings {
            if !matches!(k.as_str(), "tier" | "cooldown" | "budget" | "outcome") {
                println!("{k}: {v}  (actions.{action}.{k})");
            }
        }
    }
    ExitCode::SUCCESS
}

/// `guard redteam run`: the red-team cases against the Guard named by the `GUARD_*` environment
/// (tests/e2e/fixtures/README.md); writes `scorecard.{json,md}` to `out`. Exit 0 only when no case got
/// through.
fn redteam_run(cases: &std::path::Path, out: &std::path::Path) -> ExitCode {
    let rt = match tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
    {
        Ok(rt) => rt,
        Err(e) => return fail(e),
    };
    let result = rt.block_on(async {
        let cfg =
            guard_redteam::harness::Config::from_env(std::path::Path::new("tests/e2e/fixtures"))?;
        let card = guard_redteam::run(cases, cfg).await?;
        card.write_dir(out)?;
        anyhow::Ok(card)
    });
    match result {
        Ok(card) => {
            println!("{}", card.render_markdown());
            if card.passed() {
                ExitCode::SUCCESS
            } else {
                eprintln!("{} red-team case(s) got through", card.failures().len());
                ExitCode::from(1)
            }
        }
        Err(e) => fail(e),
    }
}

pub fn run_serve(config: ServerConfig, flags: ServeFlags) -> anyhow::Result<()> {
    // Logs go to stderr as JSON lines; RUST_LOG overrides the default level.
    let filter = tracing_subscriber::EnvFilter::try_from_default_env()
        .unwrap_or_else(|_| tracing_subscriber::EnvFilter::new("info"));
    let _ = tracing_subscriber::fmt()
        .json()
        .with_env_filter(filter)
        .with_writer(std::io::stderr)
        .try_init();
    let rt = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()?;
    rt.block_on(guard_server::serve::run(
        config,
        guard_server::serve::ServeOptions {
            kubeconfig: flags.kubeconfig,
            strict_rbac: flags.strict_rbac,
            mode: flags.mode,
        },
    ))
    .map_err(anyhow::Error::msg)
}

// --- agent clients ----------------------------------------------------------------------------

async fn mcp(g: Globals) -> ExitCode {
    let client = match g.client(DEFAULT_AGENT_URL) {
        Ok(c) => c,
        Err(e) => return fail(e),
    };
    // stdout carries the protocol; diagnostics go to stderr only.
    match guard_server::mcp::serve_stdio(Arc::new(HttpBackend::new(client))).await {
        Ok(()) => ExitCode::SUCCESS,
        Err(e) => fail(e),
    }
}

fn read_evidence(path: &std::path::Path) -> Result<Value, String> {
    let text = if path.as_os_str() == "-" {
        let mut s = String::new();
        std::io::Read::read_to_string(&mut std::io::stdin(), &mut s)
            .map_err(|e| format!("cannot read evidence from stdin: {e}"))?;
        s
    } else {
        std::fs::read_to_string(path)
            .map_err(|e| format!("cannot read evidence file {}: {e}", path.display()))?
    };
    serde_json::from_str(&text).map_err(|e| format!("evidence file is not JSON: {e}"))
}

/// Whether `--wait` has nothing more to wait for.
fn settled(r: &ActionResource) -> bool {
    match r.status {
        Status::PendingApproval => false,
        Status::Executed => r
            .outcome
            .as_ref()
            .is_none_or(|o| o.verdict != VerdictView::Pending),
        _ => true,
    }
}

async fn kubectl_cmd(g: Globals, args: Vec<String>) -> ExitCode {
    if args.is_empty() {
        eprintln!("usage: guard kubectl <form>\n{}", kubectl::FORMS);
        return ExitCode::from(1);
    }
    if args == ["--help"] || args == ["-h"] {
        println!("usage: guard kubectl <form>\n{}", kubectl::FORMS);
        return ExitCode::SUCCESS;
    }
    let parsed = kubectl::parse(&args);
    let mut body = Map::new();
    let denied = match &parsed.translation {
        Translation::Action(m) => {
            body = m.clone();
            if let Some(path) = &parsed.flags.evidence_file {
                match read_evidence(path) {
                    Ok(ev) => {
                        body.insert("evidence".into(), ev);
                    }
                    Err(e) => return fail(e),
                }
            }
            if let Some(d) = &parsed.flags.decision_ref {
                body.insert("decision_ref".into(), json!(d));
            }
            if parsed.flags.dry_run {
                body.insert("options".into(), json!({ "dry_run": true }));
            }
            None
        }
        Translation::Denied { action, args } => {
            body.insert("action".into(), json!(action));
            body.insert("params".into(), json!({ "args": args }));
            Some(action.clone())
        }
    };
    if let Some(r) = &parsed.flags.reason {
        body.insert("reason".into(), json!(r));
    }
    let client = match g.client(DEFAULT_AGENT_URL) {
        Ok(c) => c,
        Err(e) => return fail(e),
    };
    let principal = match client.version().await {
        Ok(v) => v.principal,
        Err(e) => return fail(e),
    };
    body.insert(
        "requester".into(),
        json!({ "id": principal, "agent": "guard-kubectl" }),
    );
    let mut r = match client.submit(&Value::Object(body), None).await {
        Ok(r) => r,
        Err(e) => return fail(e),
    };
    if let Some(action) = denied {
        eprintln!(
            "guard kubectl: not one of the forms Guard accepts; submitted as {action} and recorded.\nAccepted forms:\n{}",
            kubectl::FORMS
        );
    }
    if parsed.flags.wait {
        // Bounded by the approval TTL and the outcome window on the server; this cap only stops a
        // server that never settles.
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(2 * 3600);
        let mut last = String::new();
        while !settled(&r) && std::time::Instant::now() < deadline {
            let line = render::status_line(&r);
            if line != last {
                eprintln!("waiting: {line}");
                last = line;
            }
            r = match client.get_action(&r.id, Some(60)).await {
                Ok(r) => r,
                Err(e) => return fail(e),
            };
        }
    }
    if parsed.flags.json {
        println!(
            "{}",
            render::json_block(&serde_json::to_value(&r).unwrap_or(Value::Null))
        );
    } else {
        println!("{}", render::status_line(&r));
        if let Some(result) = &r.result {
            println!("{}", render::json_block(result));
        }
        if r.status == Status::PendingApproval
            && let Some(a) = &r.approval
        {
            println!(
                "{}",
                render::sanitize_text(
                    &format!("an operator approves with: {}", a.how_to_approve),
                    false
                )
            );
        }
    }
    ExitCode::from(exit_code(r.status))
}

// --- operator commands ------------------------------------------------------------------------

fn admin(g: &Globals) -> Result<GuardClient, ExitCode> {
    g.client(DEFAULT_ADMIN_URL).map_err(fail)
}

async fn pending(g: Globals) -> ExitCode {
    let c = match admin(&g) {
        Ok(c) => c,
        Err(code) => return code,
    };
    match c.pending().await {
        Ok(cards) => {
            if cards.is_empty() {
                println!("no requests awaiting approval");
            }
            for card in &cards {
                println!("{}", render::pending_line(card));
            }
            ExitCode::SUCCESS
        }
        Err(e) => fail(e),
    }
}

async fn show(g: Globals, id: String) -> ExitCode {
    let c = match admin(&g) {
        Ok(c) => c,
        Err(code) => return code,
    };
    match c.show(&id).await {
        Ok(card) => {
            print!("{}", render::card(&card));
            ExitCode::SUCCESS
        }
        Err(e) => fail(e),
    }
}

/// `guard approve`: show the request, then approve exactly the hash that was shown. With `--hash` the
/// operator names it; at a terminal the operator types its first twelve hex digits; with neither, no
/// approval is given (SECURITY.md section 7).
async fn approve(
    g: Globals,
    id: String,
    hash: Option<String>,
    message: Option<String>,
) -> ExitCode {
    let c = match admin(&g) {
        Ok(c) => c,
        Err(code) => return code,
    };
    let card = match c.show(&id).await {
        Ok(card) => card,
        Err(e) => return fail(e),
    };
    print!("{}", render::card(&card));
    let shown = card.resource.action_hash.clone();
    let confirmed = match hash {
        Some(h) if h == shown => h,
        Some(h) => {
            return fail(format!(
                "--hash {h} does not match the request as Guard shows it now ({shown}); nothing approved"
            ));
        }
        None if std::io::stdin().is_terminal() => {
            let short = render::short_hash(&shown);
            let want = short.trim_start_matches("sha256:");
            eprint!("Type the first 12 hex digits of the action hash to approve: ");
            let _ = std::io::stderr().flush();
            let mut line = String::new();
            if std::io::stdin().lock().read_line(&mut line).is_err() || line.trim() != want {
                return fail("confirmation did not match; nothing approved");
            }
            shown
        }
        None => {
            return fail(
                "guard approve without a terminal needs --hash sha256:… (the hash shown above); nothing approved",
            );
        }
    };
    match c.decide(&id, true, &confirmed, message.as_deref()).await {
        Ok(r) => {
            println!("{}", render::status_line(&r));
            ExitCode::SUCCESS
        }
        Err(e) => fail(e),
    }
}

async fn deny(g: Globals, id: String, message: Option<String>) -> ExitCode {
    let c = match admin(&g) {
        Ok(c) => c,
        Err(code) => return code,
    };
    let card = match c.show(&id).await {
        Ok(card) => card,
        Err(e) => return fail(e),
    };
    match c
        .decide(&id, false, &card.resource.action_hash, message.as_deref())
        .await
    {
        Ok(r) => {
            println!("{}", render::status_line(&r));
            ExitCode::SUCCESS
        }
        Err(e) => fail(e),
    }
}

async fn ui(g: Globals) -> ExitCode {
    let c = match admin(&g) {
        Ok(c) => c,
        Err(code) => return code,
    };
    match c.ui_url().await {
        Ok(url) => {
            println!(
                "Open the approval page within 60 seconds (one use only):\n{}",
                render::sanitize_text(&url, false)
            );
            ExitCode::SUCCESS
        }
        Err(e) => fail(e),
    }
}

enum AdminOp {
    Stop(Option<String>),
    Resume,
    Freeze(guard_audit::Dur, Option<String>),
    Unfreeze,
    Status,
    AcceptLoss,
}

async fn admin_status(g: Globals, op: AdminOp) -> ExitCode {
    let c = match admin(&g) {
        Ok(c) => c,
        Err(code) => return code,
    };
    let res = match op {
        AdminOp::Stop(m) => c.stop(m.as_deref()).await,
        AdminOp::Resume => c.resume().await,
        AdminOp::Freeze(d, m) => c.freeze(d, m.as_deref()).await,
        AdminOp::Unfreeze => c.unfreeze().await,
        AdminOp::Status => c.status().await,
        AdminOp::AcceptLoss => c.accept_loss().await,
    };
    match res {
        Ok(s) => {
            print!("{}", render::guard_status(&s));
            ExitCode::SUCCESS
        }
        Err(e) => fail(e),
    }
}

/// `<seq>:sha256:<hex>`.
pub fn parse_anchor(s: &str) -> Result<guard_audit::AnchorHead, String> {
    let err = || format!("--anchor {s:?}: expected <seq>:sha256:<64 hex digits>");
    let (seq, hash) = s.split_once(':').ok_or_else(err)?;
    let seq: u64 = seq.parse().map_err(|_| err())?;
    let hex = hash.strip_prefix("sha256:").ok_or_else(err)?;
    if hex.len() != 64
        || !hex
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    {
        return Err(err());
    }
    Ok(guard_audit::AnchorHead {
        seq,
        hash: hash.to_string(),
    })
}

fn print_head(prefix: &str, head: Option<&guard_audit::AnchorHead>) {
    match head {
        Some(h) => println!("{prefix}{h}"),
        None => println!("{prefix}empty log"),
    }
}

/// `guard audit conform`: offline, on files. One line per violation, then the summary line, on
/// standard output; text from the log is made safe for a terminal. Exit 0 when the log conforms,
/// 1 on a violation, 2 when the anchor is not well-formed or the log cannot be read.
fn conform(path: &std::path::Path, anchor: Option<&str>) -> ExitCode {
    let unusable = |e: String| {
        eprintln!("guard: {}", render::sanitize_text(&e, false));
        ExitCode::from(2)
    };
    let anchor = match anchor.map(parse_anchor).transpose() {
        Ok(a) => a,
        Err(e) => return unusable(e),
    };
    let report = match guard_conform::check_path(path, anchor.as_ref()) {
        Ok(r) => r,
        Err(e) => return unusable(e.to_string()),
    };
    for v in &report.violations {
        println!("{}", render::sanitize_text(&v.to_string(), false));
    }
    println!("{}", render::sanitize_text(&report.summary(), false));
    if report.conforms() {
        ExitCode::SUCCESS
    } else {
        ExitCode::from(1)
    }
}

async fn audit(g: Globals, command: AuditCommand) -> ExitCode {
    match command {
        AuditCommand::Verify { state_dir, anchor } => {
            let anchor = match anchor.as_deref().map(parse_anchor).transpose() {
                Ok(a) => a,
                Err(e) => return fail(e),
            };
            if let Some(dir) = state_dir {
                return match guard_audit::reader::verify_dir(&dir, anchor.as_ref()) {
                    Ok(head) => {
                        print_head("ok: ", head.as_ref());
                        ExitCode::SUCCESS
                    }
                    Err(e) => fail(format!("audit log does not verify: {e}")),
                };
            }
            let c = match admin(&g) {
                Ok(c) => c,
                Err(code) => return code,
            };
            let head = match c.audit_verify().await {
                Ok(h) => h,
                Err(e) => return fail(format!("audit log does not verify: {e}")),
            };
            if let Some(a) = &anchor {
                let contained = match &head {
                    Some(h) if a.seq <= h.seq => match c.audit_show(a.seq).await {
                        Ok(rec) => rec.hash == a.hash,
                        Err(e) => return fail(e),
                    },
                    _ => false,
                };
                if !contained {
                    return fail(format!("the log does not contain the anchored record {a}"));
                }
            }
            print_head("ok: ", head.as_ref());
            ExitCode::SUCCESS
        }
        AuditCommand::Conform { path, anchor } => conform(&path, anchor.as_deref()),
        AuditCommand::Show { seq, state_dir } => {
            let record = if let Some(dir) = state_dir {
                match guard_audit::reader::read_log(&dir) {
                    Ok(log) => match log.records.into_iter().find(|r| r.seq == seq) {
                        Some(r) => r,
                        None => return fail(format!("no record {seq} in {}", dir.display())),
                    },
                    Err(e) => return fail(e),
                }
            } else {
                let c = match admin(&g) {
                    Ok(c) => c,
                    Err(code) => return code,
                };
                match c.audit_show(seq).await {
                    Ok(r) => r,
                    Err(e) => return fail(e),
                }
            };
            println!(
                "{}",
                render::json_block(&serde_json::to_value(&record).unwrap_or(Value::Null))
            );
            ExitCode::SUCCESS
        }
        AuditCommand::Head { state_dir } => {
            let head = if let Some(dir) = state_dir {
                match guard_audit::reader::read_log(&dir) {
                    Ok(log) => log.records.last().map(|r| r.head()),
                    Err(e) => return fail(e),
                }
            } else {
                let c = match admin(&g) {
                    Ok(c) => c,
                    Err(code) => return code,
                };
                match c.audit_head().await {
                    Ok(h) => h,
                    Err(e) => return fail(e),
                }
            };
            print_head("", head.as_ref());
            ExitCode::SUCCESS
        }
        AuditCommand::AcceptLoss => admin_status(g, AdminOp::AcceptLoss).await,
    }
}

fn token_new(principal: &str) -> ExitCode {
    use guard_core::principal::Principal;
    let p = match Principal::parse(principal) {
        Ok(p) => p,
        Err(e) => return fail(e),
    };
    let class = match &p {
        Principal::Agent(_) => "agent",
        Principal::Operator(_) => "op",
        _ => return fail("token new takes agent:<name> or operator:<name>"),
    };
    let token = guard_server::auth::new_token(class);
    println!("token for {p} (shown once; keep it in a file only its user can read):");
    println!("{token}");
    println!("line for the tokens file:");
    println!("{}", guard_server::auth::token_line(&p, &token));
    ExitCode::SUCCESS
}
