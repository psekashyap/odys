//! The demo scripts (demo/, docs/DEMO.md) parse with `bash -n`, and the documents name each of them.
//! Runs everywhere (no cluster): `cargo test` in CI catches a broken script before anyone runs the demo.
//! demo/run.sh itself runs on kind (docs/DEMO.md, "Run it without Claude Code").

use guard_e2e::workspace_dir;
use std::process::Command;

const SCRIPTS: [&str; 6] = [
    "lib.sh",
    "up.sh",
    "run.sh",
    "down.sh",
    "clip/scenes.sh",
    "clip/record.sh",
];

#[test]
fn demo_scripts_parse() {
    let dir = workspace_dir().join("demo");
    for s in SCRIPTS {
        let path = dir.join(s);
        assert!(path.is_file(), "missing {}", path.display());
        let out = Command::new("bash")
            .arg("-n")
            .arg(&path)
            .output()
            .expect("bash runs");
        assert!(
            out.status.success(),
            "bash -n {s}: {}",
            String::from_utf8_lossy(&out.stderr)
        );
    }
}

#[test]
fn demo_md_and_readme_name_the_scripts() {
    let read = |rel: &str| {
        std::fs::read_to_string(workspace_dir().join(rel)).unwrap_or_else(|e| panic!("{rel}: {e}"))
    };
    let demo = read("docs/DEMO.md");
    for s in [
        "up.sh",
        "run.sh",
        "down.sh",
        "clip/record.sh",
        "clip/scenes.sh",
    ] {
        assert!(
            demo.contains(&format!("demo/{s}")),
            "DEMO.md does not name demo/{s}"
        );
    }
    let readme = read("README.md");
    for link in [
        "docs/API.md",
        "docs/POLICY.md",
        "docs/SECURITY.md",
        "docs/DESIGN.md",
        "docs/PRIOR-ART.md",
        "docs/SAFETY-SCORECARD.md",
        "docs/DEMO.md",
        "LICENSE",
    ] {
        assert!(
            readme.contains(&format!("]({link})")),
            "README.md does not link {link}"
        );
        assert!(
            workspace_dir().join(link).is_file(),
            "{link} does not exist"
        );
    }
}
