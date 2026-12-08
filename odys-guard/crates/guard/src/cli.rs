//! Command-line wiring. Each subcommand is a thin layer over the library crates.

use clap::{Parser, Subcommand};
use std::path::PathBuf;
use std::process::ExitCode;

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

pub fn run() -> ExitCode {
    let cli = Cli::parse();
    match cli.command {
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
        other => {
            eprintln!("not implemented yet: {other:?}");
            ExitCode::from(1)
        }
    }
}
