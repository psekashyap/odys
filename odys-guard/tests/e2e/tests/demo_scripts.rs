//! The demo scripts (demo/, docs/DEMO.md) parse with `bash -n`, and the documents name each of them.
//! Runs everywhere (no cluster): `cargo test` in CI catches a broken script before anyone runs the demo.
//! demo/run.sh itself runs on kind (docs/DEMO.md, "Run it without Claude Code").

use guard_e2e::workspace_dir;
use std::process::Command;

const SCRIPTS: [&str; 9] = [
    "lib.sh",
    "up.sh",
    "run.sh",
    "down.sh",
    "clip/scenes.sh",
    "clip/record.sh",
    "agent-demo.sh",
    "video/take.sh",
    "video/make.sh",
];

/// The agent-video tools in other languages: Python must compile and JavaScript must parse, where the
/// interpreter is installed (the scripts themselves need it; CI may not have node).
#[test]
fn demo_video_sources_parse() {
    let dir = workspace_dir().join("demo");
    let have = |tool: &str| {
        Command::new("bash")
            .args(["-c", &format!("command -v {tool}")])
            .output()
            .map(|o| o.status.success())
            .unwrap_or(false)
    };
    if have("python3") {
        for f in [
            "video/agent.py",
            "video/capture.py",
            "video/qualify.py",
            "video/plan.py",
            "viewer/serve.py",
        ] {
            let path = dir.join(f);
            let src = std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("{f}: {e}"));
            let out = Command::new("python3")
                .args(["-c", "import ast,sys; ast.parse(sys.stdin.read())"])
                .stdin(std::process::Stdio::piped())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::piped())
                .spawn()
                .and_then(|mut c| {
                    use std::io::Write;
                    c.stdin.take().unwrap().write_all(src.as_bytes())?;
                    c.wait_with_output()
                })
                .expect("python3 runs");
            assert!(
                out.status.success(),
                "{f} does not parse: {}",
                String::from_utf8_lossy(&out.stderr)
            );
        }
    }
    if have("node") {
        for f in ["video/render.mjs", "viewer/viewer.js"] {
            let out = Command::new("node")
                .arg("--check")
                .arg(dir.join(f))
                .output()
                .expect("node runs");
            assert!(
                out.status.success(),
                "{f} does not parse: {}",
                String::from_utf8_lossy(&out.stderr)
            );
        }
    }
    // No Anthropic model identifier in the repository: the model is chosen at run time (AGENT_MODEL).
    for f in [
        "agent-demo.sh",
        "video/agent.py",
        "video/system.txt",
        "video/prompt.txt",
        "video/make.sh",
        "video/take.sh",
    ] {
        let text = std::fs::read_to_string(dir.join(f)).unwrap();
        for fam in ["opus", "sonnet", "haiku", "fable", "mythos"] {
            assert!(
                !text.contains(&format!("claude-{fam}")),
                "{f} names a model"
            );
        }
    }
}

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
        "agent-demo.sh",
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

/// demo/clip/record.sh renders only a recording that scenes.sh passed: RENDER_ONLY=1 with a cast but
/// no PASS marker (a failed run) is refused before agg or ffmpeg run, and no clip is written.
#[test]
fn clip_render_only_refuses_a_recording_without_pass_marker() {
    let have = |tool: &str| {
        Command::new("bash")
            .args(["-c", &format!("command -v {tool}")])
            .output()
            .map(|o| o.status.success())
            .unwrap_or(false)
    };
    if !["ffmpeg", "ffprobe", "jq", "awk"].iter().all(|t| have(t)) {
        eprintln!("skipped: record.sh needs ffmpeg, ffprobe, jq and awk");
        return;
    }
    let out = std::env::temp_dir().join(format!("guard-clip-test-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&out);
    std::fs::create_dir_all(out.join("clip")).unwrap();
    std::fs::write(
        out.join("clip/guard-demo.cast"),
        "{\"version\": 2, \"width\": 44, \"height\": 15}\n[0.1, \"o\", \"CHECK FAILED\\r\\n\"]\n",
    )
    .unwrap();
    let run = Command::new("bash")
        .arg(workspace_dir().join("demo/clip/record.sh"))
        .env("RENDER_ONLY", "1")
        .env("AGG", "true")
        .env("E2E_OUT", &out)
        .output()
        .expect("bash runs");
    let stderr = String::from_utf8_lossy(&run.stderr).to_string();
    let wrote_clip = out.join("guard-demo.mp4").exists();
    let _ = std::fs::remove_dir_all(&out);
    assert!(!run.status.success(), "record.sh rendered a failed run");
    assert!(stderr.contains("no PASS marker"), "record.sh: {stderr}");
    assert!(!wrote_clip, "record.sh wrote a clip from a failed run");
}
