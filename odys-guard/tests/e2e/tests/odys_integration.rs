//! The ODYS integration contract (docs/ODYS-INTEGRATION.md) and its examples.
//!
//! Plain tests, everywhere: every `sh` block of the document is the whole body of one example function
//! of `scripts/odys-examples.sh` and every example function is a block, so the document cannot drift
//! from what runs on kind; the policy snippet loads with Guard's policy loader and matches the fixture
//! policy; the document has an example for each ODYS action and does not point into the ODYS
//! repository; the script parses.
//!
//! On kind (`GUARD_E2E=1`): the script runs against the e2e install and checks every answer (HTTP
//! status, `status`, `decision`, the reason codes and details the document states, and the outcome),
//! the approval flow end to end included.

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

/// The bodies of the fenced blocks whose info string is exactly `info`, each with its trailing newline.
fn blocks(md: &str, info: &str) -> Vec<String> {
    let open = format!("```{info}");
    let mut out = Vec::new();
    let mut cur: Option<String> = None;
    for line in md.lines() {
        match cur.as_mut() {
            None if line == open => cur = Some(String::new()),
            None => {}
            Some(_) if line == "```" => out.extend(cur.take()),
            Some(body) => {
                body.push_str(line);
                body.push('\n');
            }
        }
    }
    assert!(cur.is_none(), "an unterminated {open} block");
    out
}

fn sh_blocks(md: &str) -> Vec<String> {
    blocks(md, "sh")
}

/// The shell functions written `name() {` ... `}` (each on a line of its own, at the start of the line),
/// as (name, body): the lines between the two, each with its trailing newline. A `}` inside a here-document
/// (`<<EOF` ... `EOF`) does not end the function.
fn functions(script: &str) -> Vec<(String, String)> {
    let mut out = Vec::new();
    let mut cur: Option<(String, String)> = None;
    let mut heredoc: Option<String> = None;
    for line in script.lines() {
        let Some((_, body)) = cur.as_mut() else {
            if let Some(name) = line.strip_suffix("() {")
                && !name.is_empty()
                && name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
            {
                cur = Some((name.to_string(), String::new()));
            }
            continue;
        };
        match heredoc.as_deref() {
            Some(end) if line == end => heredoc = None,
            Some(_) => {}
            None if line == "}" => {
                out.extend(cur.take());
                continue;
            }
            None => heredoc = heredoc_delimiter(line),
        }
        body.push_str(line);
        body.push('\n');
    }
    assert!(cur.is_none(), "an unterminated function");
    out
}

/// The delimiter of a here-document that `line` opens (`<<EOF`, `<<-EOF`, `<<'EOF'`), if any.
fn heredoc_delimiter(line: &str) -> Option<String> {
    let (_, rest) = line.split_once("<<")?;
    let rest = rest.trim_start_matches('-').trim_start_matches(['\'', '"']);
    let word: String = rest
        .chars()
        .take_while(|c| c.is_ascii_alphanumeric() || *c == '_')
        .collect();
    (!word.is_empty()).then_some(word)
}

/// The functions of the script's section that holds the document's examples.
fn example_functions(script: &str) -> Vec<(String, String)> {
    let start = script
        .find(EXAMPLES_START)
        .expect("the script marks where its examples start");
    let end = script[start..]
        .find(EXAMPLES_END)
        .expect("the script marks where its examples end");
    functions(&script[start..start + end])
}

const EXAMPLES_START: &str = "# --- the examples of docs/ODYS-INTEGRATION.md, verbatim ---";
const EXAMPLES_END: &str = "# --- the checks ---";

#[test]
fn blocks_are_read_exactly() {
    let md = "x\n```sh\na\n  b\n```\n```json\n{}\n```\n```sh\nc\n```\n";
    assert_eq!(
        sh_blocks(md),
        vec!["a\n  b\n".to_string(), "c\n".to_string()]
    );
    assert_eq!(blocks(md, "json"), vec!["{}\n".to_string()]);
}

#[test]
fn functions_are_read_whole_with_their_here_documents() {
    let script =
        "one() { echo; }\nf() {\ncat <<EOF\n{\n}\nEOF\n}\ng_2() {\nx <<'END' y\n}\nEND\n}\n";
    assert_eq!(
        functions(script),
        vec![
            ("f".to_string(), "cat <<EOF\n{\n}\nEOF\n".to_string()),
            ("g_2".to_string(), "x <<'END' y\n}\nEND\n".to_string()),
        ]
    );
}

/// The drift check compares whole function bodies: a block that stops before its here-document ends
/// (or that is any other prefix or part of a function) does not pass.
#[test]
fn a_block_that_is_only_part_of_a_function_is_not_found() {
    let script = "r() {\ncurl --data-binary @- <<EOF\n{\n  \"a\": 1\n}\nEOF\n}\n";
    let bodies: Vec<String> = functions(script).into_iter().map(|(_, b)| b).collect();
    assert!(bodies.contains(&"curl --data-binary @- <<EOF\n{\n  \"a\": 1\n}\nEOF\n".to_string()));
    assert!(!bodies.contains(&"curl --data-binary @- <<EOF\n{\n  \"a\": 1\n".to_string()));
    assert!(!bodies.contains(&"curl --data-binary @- <<EOF\n{\n  \"a\": 1\n}\n".to_string()));
}

/// Every `sh` block of the document is the whole body of one function of the script's examples, and
/// every such function is a block of the document: what the document shows is what the kind test ran.
#[test]
fn every_sh_block_of_the_doc_is_a_whole_function_of_the_script() {
    let doc = read(DOC);
    let script = read(SCRIPT);
    let blocks = sh_blocks(&doc);
    let functions = example_functions(&script);
    assert!(blocks.len() >= 9, "only {} sh blocks", blocks.len());
    for b in &blocks {
        assert!(
            functions.iter().any(|(_, body)| body == b),
            "{SCRIPT} has no example function whose whole body is this block of {DOC}:\n{b}"
        );
    }
    for (name, body) in &functions {
        assert!(
            blocks.contains(body),
            "{SCRIPT}: the example function {name} is not a sh block of {DOC}"
        );
    }
    // A here-document in a block ends inside it.
    for b in &blocks {
        let mut open: Option<String> = None;
        for line in b.lines() {
            match open.as_deref() {
                Some(end) if line == end => open = None,
                Some(_) => {}
                None => open = heredoc_delimiter(line),
            }
        }
        assert!(
            open.is_none(),
            "a here-document of this block does not end:\n{b}"
        );
    }
}

/// The policy snippet of section 3 loads with Guard's own policy loader (wrapped in the header every
/// policy has), and the requester entry it shows is the one the kind run uses.
#[test]
fn the_policy_snippet_loads_and_is_the_one_the_kind_run_uses() {
    let yaml = blocks(&read(DOC), "yaml");
    assert_eq!(yaml.len(), 1, "one yaml block expected");
    let doc_policy = format!(
        "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\nmetadata:\n  name: odys\n{}",
        yaml[0]
    );
    let doc_policy = guard_core::policy::load_policy_str(&doc_policy, "odys-guard")
        .unwrap_or_else(|e| panic!("the policy snippet of {DOC} does not load: {e:?}"));
    let fixture = std::fs::read_to_string(fixtures_dir().join("policy.yaml")).expect("policy.yaml");
    let fixture =
        guard_core::policy::load_policy_str(&fixture, "odys-guard").expect("fixture policy");
    let odys = |p: &guard_core::policy::Policy| {
        p.requesters
            .iter()
            .find(|r| r.id == "agent:odys")
            .map(|r| r.actions.clone())
            .expect("an agent:odys requester")
    };
    assert_eq!(odys(&doc_policy), odys(&fixture));
    assert!(doc_policy.experimental.terminate_db_connections);
}

/// `guard token new` is shown as it is run: the script runs the block and checks what it prints.
#[test]
fn the_token_command_is_a_tested_block() {
    assert!(
        sh_blocks(&read(DOC)).contains(&"guard token new agent:odys\n".to_string()),
        "the token block of {DOC} is not a sh block"
    );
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
    let Some(e) = start("odys").await? else {
        return Ok(());
    };
    // terminate_db_connections is one of the four ODYS actions: the run must have its fixture.
    ensure!(
        e.has_postgres(),
        "GUARD_FEATURES has no postgres: the terminate_db_connections examples cannot run"
    );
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
        stdout.contains("== terminate_db_connections on pg-0"),
        "odys-examples.sh did not run the terminate_db_connections examples:\n{stdout}"
    );
    ensure!(
        stdout.contains("all ODYS examples answered as documented"),
        "odys-examples.sh did not reach its end:\n{stdout}"
    );
    Ok(())
}
