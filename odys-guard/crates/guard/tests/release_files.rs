//! The release files agree with the rest of the repository (docs/DESIGN.md section 14, "Release").
//!
//! * `deploy/release/Dockerfile`, which the release workflow builds from the release binaries, has the same
//!   runtime base, labels, user, entrypoint and command as the final stage of the main `Dockerfile`, and
//!   no `RUN` step (so a multi-architecture build needs no emulation).
//! * The chart's `appVersion` (the image tag it pulls by default) is the workspace version, which is the
//!   version a release tag must name.

use std::path::{Path, PathBuf};

fn root() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../..")
}

fn read(rel: &str) -> String {
    let path = root().join(rel);
    std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display()))
}

/// Instructions of a Dockerfile, comments dropped and continuation lines joined.
fn instructions(text: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur = String::new();
    for line in text.lines() {
        let t = line.trim();
        if cur.is_empty() && (t.is_empty() || t.starts_with('#')) {
            continue;
        }
        if let Some(head) = t.strip_suffix('\\') {
            cur.push_str(head.trim_end());
            cur.push(' ');
        } else {
            cur.push_str(t);
            out.push(std::mem::take(&mut cur));
        }
    }
    assert!(cur.is_empty(), "a Dockerfile ends with a continuation line");
    out
}

fn keyword(ins: &str) -> String {
    ins.split_whitespace()
        .next()
        .unwrap_or("")
        .to_ascii_uppercase()
}

/// Whitespace collapsed, so the same instruction split differently compares equal.
fn norm(ins: &str) -> String {
    ins.split_whitespace().collect::<Vec<_>>().join(" ")
}

/// The value of `ARG <name>=<value>` in the global scope (before the first FROM).
fn global_arg(ins: &[String], name: &str) -> String {
    let prefix = format!("ARG {name}=");
    ins.iter()
        .take_while(|i| keyword(i) != "FROM")
        .find_map(|i| i.strip_prefix(&prefix).map(str::to_owned))
        .unwrap_or_else(|| panic!("no global ARG {name}"))
}

/// The instructions of the last stage, its FROM included.
fn final_stage(ins: &[String]) -> Vec<String> {
    let from = ins
        .iter()
        .rposition(|i| keyword(i) == "FROM")
        .expect("a FROM");
    ins[from..].to_vec()
}

/// The instructions of `stage` with one of the given keywords, normalised.
fn with_keyword(stage: &[String], kw: &str) -> Vec<String> {
    stage
        .iter()
        .filter(|i| keyword(i) == kw)
        .map(|i| norm(i))
        .collect()
}

#[test]
fn release_dockerfile_matches_the_main_dockerfile_final_stage() {
    let main = instructions(&read("Dockerfile"));
    let release = instructions(&read("deploy/release/Dockerfile"));

    assert_eq!(
        global_arg(&release, "RUNTIME_IMAGE"),
        global_arg(&main, "RUNTIME_IMAGE"),
        "the runtime base image (pinned by digest) differs"
    );
    let (main_final, release_final) = (final_stage(&main), final_stage(&release));
    assert_eq!(norm(&main_final[0]), "FROM ${RUNTIME_IMAGE}");
    assert_eq!(norm(&release_final[0]), "FROM ${RUNTIME_IMAGE}");
    assert_eq!(
        release.iter().filter(|i| keyword(i) == "FROM").count(),
        1,
        "the release image has one stage"
    );
    for kw in ["LABEL", "USER", "ENTRYPOINT", "CMD"] {
        let m = with_keyword(&main_final, kw);
        assert!(
            !m.is_empty(),
            "the main Dockerfile's final stage has no {kw}"
        );
        assert_eq!(with_keyword(&release_final, kw), m, "{kw} differs");
    }
    assert!(
        release.iter().all(|i| keyword(i) != "RUN"),
        "the release Dockerfile must not RUN anything (no emulation for arm64)"
    );
    let copies = with_keyword(&release_final, "COPY");
    assert_eq!(copies.len(), 1, "one COPY: the binary");
    assert!(
        copies[0].ends_with(" /usr/local/bin/guard") && copies[0].contains("${TARGETARCH}"),
        "the release binary for TARGETARCH lands where the main image puts it: {}",
        copies[0]
    );
}

fn workspace_version(cargo_toml: &str) -> String {
    let mut in_section = false;
    for line in cargo_toml.lines() {
        let t = line.trim();
        if t.starts_with('[') {
            in_section = t == "[workspace.package]";
            continue;
        }
        if in_section && let Some(v) = t.strip_prefix("version") {
            let v = v
                .trim_start()
                .strip_prefix('=')
                .expect("version = ...")
                .trim();
            return v.trim_matches('"').to_owned();
        }
    }
    panic!("no [workspace.package] version");
}

fn chart_field(chart: &str, key: &str) -> String {
    chart
        .lines()
        .find_map(|l| l.strip_prefix(&format!("{key}:")))
        .unwrap_or_else(|| panic!("Chart.yaml has no {key}"))
        .trim()
        .trim_matches('"')
        .to_owned()
}

#[test]
fn chart_app_version_is_the_workspace_version() {
    let version = workspace_version(&read("Cargo.toml"));
    let chart = read("deploy/helm/odys-guard/Chart.yaml");
    assert_eq!(chart_field(&chart, "appVersion"), version);
    let values = read("deploy/helm/odys-guard/values.yaml");
    assert!(
        values.contains("repository: ghcr.io/psekashyap/odys-guard"),
        "the chart's default image is the one the release publishes"
    );
}

#[test]
fn release_workflow_publishes_the_chart_image() {
    let wf = read(".github/workflows/release.yml");
    assert!(wf.contains("IMAGE: ghcr.io/psekashyap/odys-guard"));
    assert!(wf.contains("scripts/release-version.sh"));
    assert!(Path::new(&root().join("scripts/release-version.sh")).is_file());
    let code = wf.lines().filter(|l| !l.trim_start().starts_with('#'));
    let triggers: Vec<&str> = code
        .skip_while(|l| *l != "on:")
        .skip(1)
        .take_while(|l| l.starts_with(' ') || l.is_empty())
        .filter(|l| l.len() > 2 && !l[2..].starts_with(' '))
        .map(str::trim)
        .collect();
    assert_eq!(
        triggers,
        ["push:", "workflow_dispatch:"],
        "the release triggers"
    );
    assert!(
        wf.contains("    tags: [\"v*\"]"),
        "push runs on v* tags only"
    );
}
