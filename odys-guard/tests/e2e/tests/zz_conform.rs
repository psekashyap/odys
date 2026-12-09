//! Last in the run (test binaries run in name order): the audit log the lanes, the scenarios and the
//! red-team suite left on Guard's volume is replayed by `guard audit conform` against the anchored head
//! in `guard-anchor`. No violation, nothing not checkable, and the log is not a trivial one. Needs
//! `GUARD_STATE_CMD` (scripts/state.sh) besides `GUARD_E2E=1`: the volume is read while Guard is
//! stopped. lane_a wipes the state at its end, so the log starts there.

use anyhow::{Context, Result, ensure};
use guard_e2e::state::StateVolume;
use guard_e2e::*;
use std::time::Duration;

#[tokio::test]
async fn the_audit_log_the_run_left_conforms() -> Result<()> {
    if enabled() && StateVolume::from_env().is_none() {
        eprintln!("zz_conform: skipped (GUARD_STATE_CMD is not set)");
        return Ok(());
    }
    let Some(e) = start("zz_conform").await? else {
        return Ok(());
    };
    let sv = StateVolume::from_env().context("GUARD_STATE_CMD")?;

    let (seq, hash) = e.anchored().await?.context("guard-anchor has no head")?;
    sv.stop().await?;
    let files = sv.files().await;
    // Guard is started again whatever the read gave.
    sv.start().await?;
    e.h.wait_ready(Duration::from_secs(120)).await?;
    let files = files?;

    let dir = workspace_dir().join("tests/e2e/out/conform");
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir)?;
    for f in &files {
        std::fs::write(dir.join(&f.name), &f.text)?;
    }

    let out = std::process::Command::new(&e.h.cfg.guard_bin)
        .args(["audit", "conform"])
        .arg(&dir)
        .args(["--anchor", &format!("{seq}:{hash}")])
        .output()
        .context("running guard audit conform")?;
    let stdout = String::from_utf8_lossy(&out.stdout).into_owned();
    eprintln!("{stdout}");
    ensure!(
        out.status.code() == Some(0),
        "guard audit conform: exit {:?}\n{stdout}\n{}",
        out.status.code(),
        String::from_utf8_lossy(&out.stderr)
    );
    let summary = stdout.lines().last().unwrap_or_default();
    ensure!(summary.starts_with("conforms: "), "{summary}");
    ensure!(
        summary.contains("; 0 violations; not checkable: 0"),
        "{summary}"
    );
    // Not a trivial log: the run executed things.
    let number_before = |word: &str| -> Option<u64> {
        let at = summary.find(word)?;
        summary[..at].split_whitespace().last()?.parse().ok()
    };
    let records = number_before(" records").context("records in the summary")?;
    let starts = number_before(" starts").context("starts in the summary")?;
    ensure!(records >= 50 && starts >= 5, "a thin log: {summary}");
    Ok(())
}
