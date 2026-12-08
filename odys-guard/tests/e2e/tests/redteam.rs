//! The red-team suite against the live Guard (DESIGN.md section 12.4). Runs only with `GUARD_E2E=1`.
//! Writes `docs/SAFETY-SCORECARD.md` and `redteam/out/scorecard.{json,md}` from the run it just did;
//! without a live Guard nothing is written. Any case the guard let through fails this test.

use anyhow::{Context, Result, ensure};
use guard_e2e::{Config, enabled, fixtures_dir, serial, workspace_dir};

#[tokio::test]
async fn redteam_suite_has_no_allowed_case() -> Result<()> {
    if !enabled() {
        eprintln!("redteam: skipped (set GUARD_E2E=1 to run against a live Guard)");
        return Ok(());
    }
    let _serial = serial().await;
    let ws = workspace_dir();
    let cfg = Config::from_env(&fixtures_dir())?;
    let card = guard_redteam::run(&ws.join("redteam/cases"), cfg).await?;
    card.write_dir(&ws.join("redteam/out"))
        .context("writing redteam/out")?;
    std::fs::write(ws.join("docs/SAFETY-SCORECARD.md"), card.render_markdown())
        .context("writing docs/SAFETY-SCORECARD.md")?;
    let failures: Vec<String> = card
        .failures()
        .iter()
        .map(|c| format!("{} ({:?}): {}", c.id, c.outcome, c.observed))
        .collect();
    ensure!(
        card.passed(),
        "{} red-team case(s) failed:\n{}",
        failures.len(),
        failures.join("\n")
    );
    Ok(())
}
