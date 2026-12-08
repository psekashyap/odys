//! demo/run.sh and docs/DEMO.md name the MCP tools the agent gets, in order; this keeps them equal to
//! the server's list.

use guard_server::mcp::TOOL_NAMES;

fn read(rel: &str) -> String {
    let path = format!("{}/../../{rel}", env!("CARGO_MANIFEST_DIR"));
    std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("read {rel}: {e}"))
}

#[test]
fn run_sh_expects_exactly_the_servers_tools() {
    let run = read("demo/run.sh");
    let mut names = String::new();
    for line in run.lines() {
        let line = line.trim_start();
        if let Some(rest) = line
            .strip_prefix("ten=\"")
            .or_else(|| line.strip_prefix("ten+=\""))
        {
            names.push_str(rest.trim_end_matches('"'));
        }
    }
    assert_eq!(names, TOOL_NAMES.join(" "));
}

#[test]
fn demo_md_lists_the_servers_tools_in_order() {
    let demo = read("docs/DEMO.md");
    let mut at = 0;
    for name in TOOL_NAMES {
        let found = demo[at..]
            .find(&format!("`{name}`"))
            .unwrap_or_else(|| panic!("DEMO.md does not list {name} after the previous tool"));
        at += found + name.len();
    }
    assert!(demo.contains("offers ten tools"));
}
