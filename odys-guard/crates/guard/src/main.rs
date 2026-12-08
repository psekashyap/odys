//! `guard`: the server, the operator CLI, the agent-side clients (`guard kubectl`, `guard mcp`), and the
//! audit, policy, token and red-team tools (DESIGN.md section 13).

mod cli;

fn main() -> std::process::ExitCode {
    cli::run()
}
