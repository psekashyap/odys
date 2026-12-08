//! Offline access to Guard's state volume and its anchor ConfigMap, for the anchor scenarios
//! (`tests/lane_a.rs`, DESIGN.md section 7). `GUARD_STATE_CMD` is `scripts/state.sh`: it stops Guard,
//! runs shell commands in a helper pod that mounts the volume at `/state`, and starts Guard again.

use crate::{E2e, HttpAnswer, Listener, Who, show};
use anyhow::{Context, Result, anyhow, bail, ensure};
use guard_audit::{Record, RecordBody};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::process::Stdio;
use std::time::{Duration, Instant};
use tokio::io::AsyncWriteExt;

/// The name of the anchor ConfigMap in Guard's namespace.
pub const ANCHOR_CONFIGMAP: &str = "guard-anchor";

const STATE_TIMEOUT: Duration = Duration::from_secs(300);

/// One audit file of the state directory: its name and its text.
#[derive(Clone, Debug, PartialEq)]
pub struct LogFile {
    pub name: String,
    pub text: String,
}

/// Split the listing of [`StateVolume::files`] into files: each is a line `=== <name> <bytes>` and then
/// exactly that many bytes (a torn file need not end with a newline).
pub fn parse_listing(out: &str) -> Result<Vec<LogFile>> {
    let mut files = Vec::new();
    let mut rest = out;
    while !rest.is_empty() {
        let (header, after) = rest
            .split_once('\n')
            .ok_or_else(|| anyhow!("listing: a header without a newline"))?;
        let mut parts = header
            .strip_prefix("=== ")
            .ok_or_else(|| anyhow!("listing: unexpected line {header:?}"))?
            .split_whitespace();
        let name = parts.next().unwrap_or_default().to_string();
        let len: usize = parts
            .next()
            .and_then(|n| n.trim().parse().ok())
            .ok_or_else(|| anyhow!("listing: no size in {header:?}"))?;
        ensure!(
            after.len() >= len && after.is_char_boundary(len),
            "listing: {name} is shorter than {len} bytes"
        );
        files.push(LogFile {
            name,
            text: after[..len].to_string(),
        });
        rest = &after[len..];
    }
    Ok(files)
}

/// The records of the files, in order. Lines that are not records (a torn tail) are skipped.
pub fn records_of_files(files: &[LogFile]) -> Vec<Record> {
    files
        .iter()
        .flat_map(|f| f.text.lines())
        .filter_map(|l| serde_json::from_str::<Record>(l).ok())
        .collect()
}

/// The files with every record after `seq` removed; files left empty are dropped.
pub fn keep_through(files: &[LogFile], seq: u64) -> Vec<LogFile> {
    files
        .iter()
        .map(|f| LogFile {
            name: f.name.clone(),
            text: f
                .text
                .lines()
                .filter(|l| {
                    serde_json::from_str::<Record>(l)
                        .ok()
                        .is_some_and(|r| r.seq <= seq)
                })
                .map(|l| format!("{l}\n"))
                .collect(),
        })
        .filter(|f| !f.text.is_empty())
        .collect()
}

/// The files torn inside record `seq`: the records before it, then the first half of its line with no
/// newline, as a write cut short leaves it. `None` when no record has that `seq`.
pub fn tear_at(files: &[LogFile], seq: u64) -> Option<Vec<LogFile>> {
    let line = files.iter().flat_map(|f| f.text.lines()).find(|l| {
        serde_json::from_str::<Record>(l)
            .ok()
            .is_some_and(|r| r.seq == seq)
    })?;
    let mut torn = keep_through(files, seq);
    let last = torn.last_mut()?;
    let full = format!("{line}\n");
    last.text.truncate(last.text.len().checked_sub(full.len())?);
    let mut half = line.len() / 2;
    while !line.is_char_boundary(half) {
        half -= 1;
    }
    last.text.push_str(&line[..half]);
    Some(torn)
}

/// A canonical audit file name: `audit-` and at least six digits, `.jsonl`.
fn audit_name(name: &str) -> Result<&str> {
    let digits = name
        .strip_prefix("audit-")
        .and_then(|n| n.strip_suffix(".jsonl"))
        .ok_or_else(|| anyhow!("{name}: not an audit file name"))?;
    ensure!(
        digits.len() >= 6 && digits.bytes().all(|b| b.is_ascii_digit()),
        "{name}: not an audit file name"
    );
    Ok(name)
}

/// `GUARD_STATE_CMD`.
pub struct StateVolume {
    cmd: String,
}

impl StateVolume {
    /// `None` when `GUARD_STATE_CMD` is not set.
    pub fn from_env() -> Option<StateVolume> {
        std::env::var("GUARD_STATE_CMD")
            .ok()
            .filter(|c| !c.trim().is_empty())
            .map(|cmd| StateVolume { cmd })
    }

    async fn run(&self, args: &[&str], stdin: Option<&str>) -> Result<String> {
        let mut cmd = tokio::process::Command::new("sh");
        cmd.arg("-c")
            .arg(format!("{} \"$@\"", self.cmd))
            .arg("sh")
            .args(args)
            .stdin(if stdin.is_some() {
                Stdio::piped()
            } else {
                Stdio::null()
            })
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .kill_on_drop(true);
        let mut child = cmd.spawn().context("starting GUARD_STATE_CMD")?;
        if let (Some(input), Some(mut pipe)) = (stdin, child.stdin.take()) {
            pipe.write_all(input.as_bytes()).await?;
            drop(pipe);
        }
        let out = tokio::time::timeout(STATE_TIMEOUT, child.wait_with_output())
            .await
            .map_err(|_| {
                anyhow!("GUARD_STATE_CMD {args:?} did not finish in {STATE_TIMEOUT:?}")
            })??;
        if !out.status.success() {
            bail!(
                "GUARD_STATE_CMD {:?}: exit {:?}: {}",
                args.first(),
                out.status.code(),
                String::from_utf8_lossy(&out.stderr).trim()
            );
        }
        Ok(String::from_utf8_lossy(&out.stdout).into_owned())
    }

    /// Scale Guard to zero and mount its volume in the helper pod.
    pub async fn stop(&self) -> Result<()> {
        self.run(&["stop"], None).await.map(|_| ())
    }

    /// Remove the helper pod and start Guard; returns once its pod runs (ready or not).
    pub async fn start(&self) -> Result<()> {
        self.run(&["start"], None).await.map(|_| ())
    }

    /// Restart Guard on the same volume; returns once its pod runs (ready or not).
    pub async fn restart(&self) -> Result<()> {
        self.run(&["restart"], None).await.map(|_| ())
    }

    /// A shell command in the helper pod (between [`Self::stop`] and [`Self::start`]).
    pub async fn exec(&self, sh: &str, stdin: Option<&str>) -> Result<String> {
        self.run(&["exec", sh], stdin).await
    }

    /// The audit files of the state directory, in order.
    pub async fn files(&self) -> Result<Vec<LogFile>> {
        let out = self
            .exec(
                "cd /state && for f in audit-*.jsonl; do [ -f \"$f\" ] || continue; \
                 printf '=== %s %s\\n' \"$f\" \"$(wc -c < \"$f\")\"; cat \"$f\"; done",
                None,
            )
            .await?;
        let files = parse_listing(&out)?;
        for f in &files {
            audit_name(&f.name)?;
        }
        Ok(files)
    }

    pub async fn records(&self) -> Result<Vec<Record>> {
        Ok(records_of_files(&self.files().await?))
    }

    /// Replace the audit files with `files`; audit files not named there are removed.
    pub async fn replace_files(&self, files: &[LogFile]) -> Result<()> {
        let old = self.files().await?;
        for f in files {
            let name = audit_name(&f.name)?;
            self.exec(
                &format!("cat > /state/{name}.e2e && mv /state/{name}.e2e /state/{name}"),
                Some(&f.text),
            )
            .await?;
        }
        for f in old
            .iter()
            .filter(|o| !files.iter().any(|n| n.name == o.name))
        {
            let name = audit_name(&f.name)?;
            self.exec(&format!("rm -f /state/{name}"), None).await?;
        }
        Ok(())
    }

    /// The volume as it was right after record `seq`: every later record is gone.
    pub async fn roll_back_to(&self, seq: u64) -> Result<()> {
        let files = self.files().await?;
        self.replace_files(&keep_through(&files, seq)).await
    }

    /// Seal `body` after the last record and append it to the last file: a forged record whose hash
    /// chain verifies. Returns the record.
    pub async fn append_forged(&self, body: RecordBody) -> Result<Record> {
        let mut files = self.files().await?;
        let recs = records_of_files(&files);
        let rec = guard_audit::chain::seal(body, recs.last())?;
        let line = guard_audit::chain::record_line(&rec)?;
        let last = files
            .last_mut()
            .context("the state volume has no audit file")?;
        last.text.push_str(&line);
        last.text.push('\n');
        self.replace_files(&files).await?;
        Ok(rec)
    }

    /// Tear the log inside record `seq` ([`tear_at`]): a write cut short there, nothing after it.
    pub async fn tear_at(&self, seq: u64) -> Result<()> {
        let files = self.files().await?;
        let torn = tear_at(&files, seq).with_context(|| format!("no record {seq} to tear"))?;
        self.replace_files(&torn).await
    }

    /// Remove every audit file (and anything moved aside): an empty state volume.
    pub async fn wipe(&self) -> Result<()> {
        self.exec("rm -f /state/audit-*", None).await.map(|_| ())
    }
}

impl E2e {
    /// `GET /admin/v1/status` with the operator token.
    pub async fn guard_status(&self) -> Result<Value> {
        let a = self
            .h
            .request(
                Listener::Admin,
                "GET",
                "/admin/v1/status",
                Who::Operator,
                &BTreeMap::new(),
                None,
            )
            .await?;
        ensure!(a.status == 200, "status: {}", show(&a));
        Ok(a.body)
    }

    /// Poll the status until `pred` holds.
    pub async fn wait_status(
        &self,
        what: &str,
        timeout: Duration,
        pred: impl Fn(&Value) -> bool,
    ) -> Result<Value> {
        let start = Instant::now();
        let mut last = Value::Null;
        loop {
            if let Ok(s) = self.guard_status().await {
                if pred(&s) {
                    return Ok(s);
                }
                last = s;
            }
            if start.elapsed() >= timeout {
                bail!("{what}: not within {timeout:?}; last status {last}");
            }
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
    }

    /// `POST /admin/v1/audit/accept-loss` with the operator token.
    pub async fn accept_loss(&self) -> Result<HttpAnswer> {
        self.h
            .request(
                Listener::Admin,
                "POST",
                "/admin/v1/audit/accept-loss",
                Who::Operator,
                &BTreeMap::new(),
                Some(b"{}".to_vec()),
            )
            .await
    }

    /// The anchor ConfigMap's `data` (`None` when it has none).
    pub async fn anchor_data(&self) -> Result<Option<Value>> {
        let ns = self.h.cfg.guard_namespace.clone();
        let cm = self
            .h
            .kubectl_json(&["-n", &ns, "get", "configmap", ANCHOR_CONFIGMAP])
            .await?;
        Ok(cm.get("data").filter(|d| !d.is_null()).cloned())
    }

    /// The anchored head: `(seq, hash)` from the ConfigMap.
    pub async fn anchored(&self) -> Result<Option<(u64, String)>> {
        let Some(d) = self.anchor_data().await? else {
            return Ok(None);
        };
        let seq = d
            .get("seq")
            .and_then(Value::as_str)
            .and_then(|s| s.parse().ok())
            .with_context(|| format!("anchor data without a seq: {d}"))?;
        let hash = d
            .get("hash")
            .and_then(Value::as_str)
            .with_context(|| format!("anchor data without a hash: {d}"))?
            .to_string();
        Ok(Some((seq, hash)))
    }

    /// Merge-patch the anchor ConfigMap's `data` as the cluster administrator (not as Guard).
    pub async fn patch_anchor_data(&self, data: Value) -> Result<()> {
        let ns = self.h.cfg.guard_namespace.clone();
        let patch = json!({ "data": data }).to_string();
        let out = self
            .h
            .kubectl(&[
                "-n",
                &ns,
                "patch",
                "configmap",
                ANCHOR_CONFIGMAP,
                "--type=merge",
                "-p",
                &patch,
            ])
            .await?;
        ensure!(out.ok(), "patching the anchor: {}", out.stderr.trim());
        Ok(())
    }

    /// Remove the anchor ConfigMap's `data`: an empty anchor.
    pub async fn clear_anchor(&self) -> Result<()> {
        let ns = self.h.cfg.guard_namespace.clone();
        if self.anchor_data().await?.is_none() {
            return Ok(());
        }
        let out = self
            .h
            .kubectl(&[
                "-n",
                &ns,
                "patch",
                "configmap",
                ANCHOR_CONFIGMAP,
                "--type=json",
                "-p",
                r#"[{"op":"remove","path":"/data"}]"#,
            ])
            .await?;
        ensure!(out.ok(), "clearing the anchor: {}", out.stderr.trim());
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use guard_audit::RecordType;

    fn rec(prev: Option<&Record>, ty: RecordType) -> Record {
        guard_audit::chain::seal(
            RecordBody::new(ty, guard_audit::UnixMillis(1_000), json!({})),
            prev,
        )
        .expect("seal")
    }

    fn line(r: &Record) -> String {
        format!("{}\n", guard_audit::chain::record_line(r).expect("line"))
    }

    #[test]
    fn listing_splits_files_and_keeps_a_torn_tail() {
        let out =
            "=== audit-000001.jsonl 4\n{\"c\"=== audit-000002.jsonl 16\n{\"a\":1}\n{\"b\":2}\n";
        let files = parse_listing(out).expect("listing");
        assert_eq!(files.len(), 2);
        assert_eq!(files[0].name, "audit-000001.jsonl");
        assert_eq!(files[0].text, "{\"c\"");
        assert_eq!(files[1].text, "{\"a\":1}\n{\"b\":2}\n");
        assert!(parse_listing("=== audit-000001.jsonl 9\n{}").is_err());
        assert!(parse_listing("garbage\n").is_err());
        let padded = parse_listing("=== audit-000001.jsonl       3\n{}\n").expect("padded size");
        assert_eq!(padded[0].text, "{}\n");
    }

    #[test]
    fn keep_through_drops_later_records_and_empty_files() {
        let g = rec(None, RecordType::Genesis);
        let s = rec(Some(&g), RecordType::StopSet);
        let c = rec(Some(&s), RecordType::StopCleared);
        let files = vec![
            LogFile {
                name: "audit-000001.jsonl".into(),
                text: line(&g) + &line(&s),
            },
            LogFile {
                name: "audit-000002.jsonl".into(),
                text: line(&c),
            },
        ];
        let kept = keep_through(&files, 0);
        assert_eq!(kept.len(), 1);
        assert_eq!(records_of_files(&kept), vec![g.clone()]);
        assert_eq!(records_of_files(&keep_through(&files, 2)).len(), 3);
    }

    #[test]
    fn tear_at_keeps_half_a_line_of_the_record_and_nothing_after() {
        let g = rec(None, RecordType::Genesis);
        let s = rec(Some(&g), RecordType::StopSet);
        let c = rec(Some(&s), RecordType::StopCleared);
        let files = vec![
            LogFile {
                name: "audit-000001.jsonl".into(),
                text: line(&g) + &line(&s),
            },
            LogFile {
                name: "audit-000002.jsonl".into(),
                text: line(&c),
            },
        ];
        let torn = tear_at(&files, 1).expect("seq 1 is there");
        assert_eq!(torn.len(), 1);
        assert_eq!(records_of_files(&torn), vec![g.clone()]);
        let tail = torn[0].text.strip_prefix(&line(&g)).expect("genesis kept");
        assert!(!tail.is_empty() && !tail.contains('\n'));
        assert!(line(&s).starts_with(tail));
        assert!(tear_at(&files, 7).is_none());
    }

    #[test]
    fn only_canonical_audit_names_are_written() {
        assert!(audit_name("audit-000001.jsonl").is_ok());
        assert!(audit_name("audit-1.jsonl").is_err());
        assert!(audit_name("audit-000001.jsonl; rm -rf /").is_err());
        assert!(audit_name("../audit-000001.jsonl").is_err());
    }
}
