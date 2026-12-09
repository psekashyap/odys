//! The ODYS integration contract (docs/ODYS-INTEGRATION.md) and its examples.
//!
//! Plain tests, everywhere: every `sh` block of the document is in `scripts/odys-examples.sh`
//! verbatim, so the document cannot drift from what runs on kind; the document has an example for
//! each ODYS action and does not point into the ODYS repository; the script parses.
//!
//! On kind (`GUARD_E2E=1`): the script runs against the e2e install and checks every answer (HTTP
//! status and the action's status), the approval flow end to end included.

use anyhow::{Context, Result, ensure};
use guard_e2e::*;
use std::path::PathBuf;
use std::process::Command;
use std::time::Duration;

const DOC: &str = "docs/ODYS-INTEGRATION.md";
const SCRIPT: &str = "tests/e2e/scripts/odys-examples.sh";

fn read(rel: &str) -> String {
    std::fs::read_to_string(workspace_dir().join(rel)).unwrap_or_else(|e| panic!("{rel}: {e}"))
}

/// The bodies of the fenced blocks whose info string is exactly `sh`, each with its trailing newline.
fn sh_blocks(md: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur: Option<String> = None;
    for line in md.lines() {
        match cur.as_mut() {
            None if line == "```sh" => cur = Some(String::new()),
            None => {}
            Some(_) if line == "```" => out.extend(cur.take()),
            Some(body) => {
                body.push_str(line);
                body.push('\n');
            }
        }
    }
    assert!(cur.is_none(), "an unterminated ```sh block");
    out
}

#[test]
fn sh_blocks_are_read_exactly() {
    let md = "x\n```sh\na\n  b\n```\n```json\n{}\n```\n```sh\nc\n```\n";
    assert_eq!(
        sh_blocks(md),
        vec!["a\n  b\n".to_string(), "c\n".to_string()]
    );
}

/// Every `sh` block of the document appears in the script as it is, so what the document shows is what
/// the kind test ran.
#[test]
fn every_sh_block_of_the_doc_is_in_the_script_verbatim() {
    let doc = read(DOC);
    let script = read(SCRIPT);
    let blocks = sh_blocks(&doc);
    assert!(blocks.len() >= 8, "only {} sh blocks", blocks.len());
    for b in &blocks {
        assert!(
            script.contains(b.as_str()),
            "{SCRIPT} does not contain this block of {DOC} verbatim:\n{b}"
        );
    }
}

/// One request example per ODYS action, and the approval flow (operator approval, polling).
#[test]
fn the_doc_has_an_example_for_each_odys_action_and_the_approval_flow() {
    let blocks = sh_blocks(&read(DOC));
    let has = |needle: &str| blocks.iter().any(|b| b.contains(needle));
    for action in ["restart", "scale", "rollback", "terminate_db_connections"] {
        assert!(
            has(&format!("\"action\": \"{action}\"")),
            "no curl example for {action}"
        );
    }
    assert!(has("\"dry_run\": true"), "no dry-run example");
    assert!(
        has(" approve \"${ACTION_ID}\" --hash "),
        "no approval example"
    );
    assert!(has("/v1/actions/${ACTION_ID}?wait="), "no polling example");
    assert!(
        has("status=pending_approval"),
        "no listing of pending actions"
    );
}

/// The Guard repository will be split from ODYS: the document names ODYS and describes it, and never
/// points into the ODYS tree by path.
#[test]
fn the_doc_does_not_point_into_the_odys_repository() {
    let doc = read(DOC);
    for bad in [
        "](../",
        "apps/",
        "factory/",
        "contracts/",
        "infra/",
        "arena/",
    ] {
        assert!(!doc.contains(bad), "{DOC} contains {bad:?}");
    }
    let readme = read("README.md");
    assert!(
        readme.contains("](docs/ODYS-INTEGRATION.md)"),
        "README.md does not link {DOC}"
    );
}

#[test]
fn the_script_parses() {
    let out = Command::new("bash")
        .arg("-n")
        .arg(workspace_dir().join(SCRIPT))
        .output()
        .expect("bash runs");
    assert!(
        out.status.success(),
        "bash -n {SCRIPT}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
}

/// The examples of the document against the kind install: restart (automatic), scale up (automatic)
/// and back down (approval), rollback (request, pending, operator approval, polling, outcome), and
/// terminate_db_connections on the PostgreSQL fixture (calm: blocked; saturated: dry run, then the
/// approval flow). The script exits non-zero on any unexpected answer.
#[tokio::test]
async fn odys_examples_run_against_the_kind_install() -> Result<()> {
    let Some(_e) = start("odys").await? else {
        return Ok(());
    };
    let script: PathBuf = workspace_dir().join(SCRIPT);
    let run = tokio::task::spawn_blocking(move || Command::new("bash").arg(&script).output());
    let out = tokio::time::timeout(Duration::from_secs(20 * 60), run)
        .await
        .context("odys-examples.sh did not finish within 20 minutes")?
        .context("join")?
        .context("run odys-examples.sh")?;
    let stdout = String::from_utf8_lossy(&out.stdout);
    let stderr = String::from_utf8_lossy(&out.stderr);
    eprintln!("{stdout}{stderr}");
    ensure!(
        out.status.success(),
        "odys-examples.sh failed ({}):\n{stdout}\n{stderr}",
        out.status
    );
    ensure!(
        stdout.contains("all ODYS examples answered as documented"),
        "odys-examples.sh did not reach its end:\n{stdout}"
    );
    Ok(())
}
