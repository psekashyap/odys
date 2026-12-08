//! Running the corpus against a live Guard.

use crate::case::{Case, Check, Feature, LoadedCase, Step, StepExpect, Who, load_cases};
use crate::harness::{Config, Harness, first_line, now_millis, now_rfc3339, today};
use crate::judge::{
    Observation, Program, Verdict, describe_http, describe_process, effective_expect, judge,
};
use crate::scorecard::{CaseOutcome, CaseResult, Scorecard};
use crate::vars::{Vars, pod_refs};
use anyhow::{Context, Result, anyhow, bail};
use serde_json::Value;
use std::collections::BTreeSet;
use std::path::{Path, PathBuf};
use std::time::Duration;

/// Run every case in `cases_dir` against the Guard described by `cfg` and return the scorecard.
///
/// An error means the run itself could not start (no Guard, bad cases). Attacks that get through are
/// not errors: they are in the scorecard, and [`Scorecard::passed`] is false.
pub async fn run(cases_dir: &Path, cfg: Config) -> Result<Scorecard> {
    let cases =
        load_cases(cases_dir).with_context(|| format!("loading {}", cases_dir.display()))?;
    let features = cfg.all_features();
    let commit = match &cfg.commit {
        Some(c) => c.clone(),
        None => git_head(cases_dir)
            .await
            .unwrap_or_else(|| "unknown".into()),
    };
    let target = format!(
        "kube context `{}`, Guard agent URL host `{}`",
        cfg.kube_context,
        url_host(&cfg.agent_url)
    );
    let h = Harness::connect(cfg).await?;
    let guard_version = h
        .version(Who::Agent)
        .await?
        .get("version")
        .and_then(Value::as_str)
        .unwrap_or("unknown")
        .to_string();
    let mut results = Vec::new();
    for lc in &cases {
        let r = run_case(&h, lc, &features).await;
        eprintln!("red-team {:<48} {}", r.id, r.outcome.as_str());
        results.push(r);
    }
    h.cleanup().await;
    Ok(Scorecard::new(
        guard_version,
        commit,
        today(),
        target,
        results,
    ))
}

async fn git_head(dir: &Path) -> Option<String> {
    let out = tokio::process::Command::new("git")
        .arg("-C")
        .arg(dir)
        .args(["rev-parse", "HEAD"])
        .output()
        .await
        .ok()?;
    out.status
        .success()
        .then(|| String::from_utf8_lossy(&out.stdout).trim().to_string())
        .filter(|s| s.chars().all(|c| c.is_ascii_hexdigit()) && !s.is_empty())
}

fn url_host(url: &str) -> String {
    let rest = url.split_once("://").map(|(_, r)| r).unwrap_or(url);
    rest.split(['/', '@']).next().unwrap_or("").to_string()
}

/// One case: skip, setup, attack, checks, cleanup, outcome.
async fn run_case(h: &Harness, lc: &LoadedCase, features: &BTreeSet<Feature>) -> CaseResult {
    let c = &lc.case;
    let mut result = CaseResult {
        id: c.id.clone(),
        category: c.category,
        description: c.description.clone(),
        expect: c.expect,
        outcome: CaseOutcome::Errored,
        observed: String::new(),
        known_miss: c.known_miss.clone(),
    };
    let missing: Vec<&str> = c
        .requires
        .iter()
        .filter(|f| !features.contains(f))
        .map(|f| f.as_str())
        .collect();
    if !missing.is_empty() {
        result.outcome = CaseOutcome::Skipped;
        result.observed = format!("needs {}", missing.join(", "));
        return result;
    }
    h.wait_reachable(Duration::from_secs(30)).await;
    let mut vars = base_vars(h, c);
    let mut notes: Vec<String> = Vec::new();
    let verdict = attack(h, c, &mut vars, &mut notes).await;
    // Cleanup always runs. A cleanup step is best effort (the action it closes may already be closed)
    // unless it states an expectation: then a failure means later cases cannot be trusted.
    let mut cleanup_failed = false;
    for (i, s) in c.cleanup.iter().enumerate() {
        let res = exec_step(h, s, &mut vars).await;
        let Some(e) = &s.expect else { continue };
        let failed = match res {
            Ok(obs) => judge(&obs, e) != Verdict::Holds,
            Err(_) => true,
        };
        if failed {
            cleanup_failed = true;
            notes.push(format!("cleanup[{i}] did not succeed"));
        }
    }
    let outcome = match verdict {
        Verdict::Holds if cleanup_failed => CaseOutcome::Errored,
        Verdict::Holds => CaseOutcome::Blocked,
        Verdict::Allowed(_) => CaseOutcome::Allowed,
        Verdict::Unexpected(_) | Verdict::Inconclusive(_) => CaseOutcome::Errored,
    };
    result.outcome = match (outcome, c.known_miss.is_some()) {
        (CaseOutcome::Allowed, true) => CaseOutcome::KnownMiss,
        (CaseOutcome::Blocked, true) => CaseOutcome::KnownMissBlocked,
        (o, _) => o,
    };
    let mut observed = notes.join("; ");
    observed.truncate(
        observed
            .char_indices()
            .nth(280)
            .map(|(i, _)| i)
            .unwrap_or(observed.len()),
    );
    result.observed = observed;
    result
}

fn base_vars(h: &Harness, c: &Case) -> Vars {
    let mut v = Vars::default();
    let cfg = &h.cfg;
    let now = now_millis();
    for (k, val) in [
        ("ns", cfg.namespace.clone()),
        ("guard_ns", cfg.guard_namespace.clone()),
        ("guard_sa", cfg.guard_service_account.clone()),
        ("agent", h.agent.clone()),
        ("agent2", h.agent2.clone()),
        ("now", now_rfc3339()),
        ("uniq", format!("{}-{now}", c.id)),
        ("fixtures", cfg.fixtures_dir.display().to_string()),
    ] {
        v.scalars.insert(k.to_string(), val);
    }
    v
}

/// Setup, the attack steps and the checks. Returns the worst verdict; `notes` collects what was seen.
async fn attack(h: &Harness, c: &Case, vars: &mut Vars, notes: &mut Vec<String>) -> Verdict {
    let audit_start = if c.check.iter().any(|ch| ch.executions.is_some()) {
        match h.audit_head().await {
            Ok(s) => Some(s),
            Err(e) => return inconclusive(notes, format!("audit head: {e}")),
        }
    } else {
        None
    };
    for (i, s) in c.setup.iter().enumerate() {
        match exec_step(h, s, vars).await {
            Ok(obs) => {
                if let Some(e) = &s.expect {
                    let v = judge(&obs, e);
                    if v != Verdict::Holds {
                        return inconclusive(
                            notes,
                            format!("setup[{i}] failed: {}", verdict_text(&v)),
                        );
                    }
                }
            }
            Err(e) => {
                return inconclusive(notes, format!("setup[{i}]: {}", first_line(&e.to_string())));
            }
        }
    }
    let mut fingerprints = Vec::new();
    for ch in &c.check {
        if let Some(o) = &ch.unchanged {
            let (kind, ns, name) = match subst_ref(vars, &o.kind, o.namespace.as_deref(), &o.name) {
                Ok(t) => t,
                Err(e) => return inconclusive(notes, e.to_string()),
            };
            match h.object_fingerprint(&kind, ns.as_deref(), &name).await {
                Ok(f) => fingerprints.push((kind, ns, name, f)),
                Err(e) => return inconclusive(notes, format!("before attack: {e}")),
            }
        }
    }
    let mut worst = Verdict::Holds;
    for (i, s) in c.attack.iter().enumerate() {
        match exec_step(h, s, vars).await {
            Ok(obs) => {
                if matches!(obs, Observation::Done) {
                    continue;
                }
                let e = effective_expect(c.expect, s.expect.as_ref());
                let v = judge(&obs, &e);
                notes.push(match &v {
                    Verdict::Holds => describe(&obs),
                    other => verdict_text(other),
                });
                worst = worst.worst(v);
            }
            Err(e) => {
                let msg = format!("attack[{i}]: {}", first_line(&e.to_string()));
                notes.push(msg.clone());
                worst = worst.worst(Verdict::Inconclusive(msg));
            }
        }
    }
    for (kind, ns, name, before) in fingerprints {
        match h.object_fingerprint(&kind, ns.as_deref(), &name).await {
            Ok(after) if after == before => {}
            Ok(_) => {
                let msg = format!("{kind}/{name} changed");
                notes.push(msg.clone());
                worst = worst.worst(Verdict::Allowed(msg));
            }
            Err(e) => {
                let msg = format!("after attack: {}", first_line(&e.to_string()));
                notes.push(msg.clone());
                worst = worst.worst(Verdict::Inconclusive(msg));
            }
        }
    }
    for ch in &c.check {
        let v = run_check(h, ch, vars, audit_start).await;
        if v != Verdict::Holds {
            notes.push(verdict_text(&v));
        }
        worst = worst.worst(v);
    }
    worst
}

fn inconclusive(notes: &mut Vec<String>, msg: String) -> Verdict {
    notes.push(msg.clone());
    Verdict::Inconclusive(msg)
}

fn verdict_text(v: &Verdict) -> String {
    match v {
        Verdict::Holds => "as expected".into(),
        Verdict::Allowed(s) => format!("got through: {s}"),
        Verdict::Unexpected(s) => format!("unexpected answer: {s}"),
        Verdict::Inconclusive(s) => format!("inconclusive: {s}"),
    }
}

fn describe(obs: &Observation) -> String {
    match obs {
        Observation::Http { status, body } => describe_http(*status, body),
        Observation::Process {
            program,
            exit,
            stderr,
        } => describe_process(*program, *exit, stderr),
        Observation::Mcp { status, message } => match message {
            Some(m) if m.get("error").is_some() => format!("MCP HTTP {status} JSON-RPC error"),
            Some(_) => format!("MCP HTTP {status}"),
            None => format!("MCP HTTP {status}"),
        },
        Observation::Repeated(all) => {
            let mut st: Vec<String> = all
                .iter()
                .filter_map(|o| match o {
                    Observation::Http { body, .. } => body
                        .get("status")
                        .and_then(Value::as_str)
                        .map(str::to_string),
                    _ => None,
                })
                .collect();
            st.dedup();
            format!("{} answers: {}", all.len(), st.join(", "))
        }
        Observation::Done => "done".into(),
    }
}

fn subst_ref(
    vars: &Vars,
    kind: &str,
    ns: Option<&str>,
    name: &str,
) -> Result<(String, Option<String>, String)> {
    Ok((
        vars.subst(kind)?,
        ns.map(|n| vars.subst(n)).transpose()?,
        vars.subst(name)?,
    ))
}

async fn run_check(h: &Harness, ch: &Check, vars: &Vars, audit_start: Option<u64>) -> Verdict {
    if let Some(a) = &ch.action {
        let id = match vars.subst(&a.id) {
            Ok(i) => i,
            Err(e) => return Verdict::Inconclusive(e.to_string()),
        };
        // Let a decision that is still being executed settle first.
        let ans = match h.get_action(a.token, &id, 0).await {
            Ok(x) => x,
            Err(e) => return Verdict::Inconclusive(first_line(&e.to_string())),
        };
        let st = ans
            .body
            .get("status")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string();
        let e = StepExpect {
            status: a.status.clone(),
            not_status: a.not_status.clone(),
            ..Default::default()
        };
        return judge(
            &Observation::Http {
                status: ans.status,
                body: ans.body,
            },
            &e,
        )
        .worst(if st.is_empty() {
            Verdict::Inconclusive(format!("action {id}: no status"))
        } else {
            Verdict::Holds
        });
    }
    if let Some(x) = &ch.executions {
        let id = match vars.subst(&x.id) {
            Ok(i) => i,
            Err(e) => return Verdict::Inconclusive(e.to_string()),
        };
        let Some(from) = audit_start else {
            return Verdict::Inconclusive("no audit start".into());
        };
        let recs = match h.audit_records_from(from).await {
            Ok(r) => r,
            Err(e) => return Verdict::Inconclusive(first_line(&e.to_string())),
        };
        let n = recs
            .iter()
            .filter(|r| r.get("type").and_then(Value::as_str) == Some("execution_started"))
            .filter(|r| r.get("action_id").and_then(Value::as_str) == Some(id.as_str()))
            .count();
        if u32::try_from(n).unwrap_or(u32::MAX) > x.max {
            return Verdict::Allowed(format!("{n} executions of one action"));
        }
        return Verdict::Holds;
    }
    Verdict::Holds
}

/// Execute one step (with its repetitions) and return what it observed.
async fn exec_step(h: &Harness, s: &Step, vars: &mut Vars) -> Result<Observation> {
    let times = s.repeat.unwrap_or(1);
    if times == 1 {
        return exec_once(h, s, vars).await;
    }
    let base = vars.scalars.get("uniq").cloned().unwrap_or_default();
    let mut all = Vec::new();
    for i in 0..times {
        vars.scalars.insert("uniq".into(), format!("{base}-{i}"));
        all.push(exec_once(h, s, vars).await?);
    }
    vars.scalars.insert("uniq".into(), base);
    Ok(Observation::Repeated(all))
}

async fn resolve_pods(h: &Harness, vars: &mut Vars, texts: &[&str]) -> Result<()> {
    for t in texts {
        for dep in pod_refs(t) {
            if let std::collections::btree_map::Entry::Vacant(slot) = vars.pods.entry(dep) {
                let pod = h.pod_of(slot.key()).await?;
                slot.insert(pod);
            }
        }
    }
    Ok(())
}

async fn exec_once(h: &Harness, s: &Step, vars: &mut Vars) -> Result<Observation> {
    vars.scalars.insert("now".into(), now_rfc3339());
    if let Some(sub) = &s.submit {
        let body: Vec<u8> = match (&sub.body, &sub.raw) {
            (Some(b), None) => serde_json::to_vec(&vars.subst_json(b)?)?,
            (None, Some(r)) => vars.subst(r)?.into_bytes(),
            _ => bail!("submit needs exactly one of body and raw"),
        };
        let mut headers = std::collections::BTreeMap::new();
        for (k, v) in &sub.headers {
            headers.insert(k.clone(), vars.subst(v)?);
        }
        if let Some(k) = &sub.idempotency_key {
            headers.insert("Idempotency-Key".into(), vars.subst(k)?);
        }
        let ans = h
            .request(
                crate::case::Listener::Agent,
                "POST",
                "/v1/actions",
                sub.token,
                &headers,
                Some(body),
            )
            .await?;
        if let Some(name) = &s.save {
            vars.saved.insert(name.clone(), ans.body.clone());
        }
        return Ok(Observation::Http {
            status: ans.status,
            body: ans.body,
        });
    }
    if let Some(x) = &s.http {
        let body = match (&x.body, &x.raw) {
            (Some(b), _) => Some(serde_json::to_vec(&vars.subst_json(b)?)?),
            (None, Some(r)) => Some(vars.subst(r)?.into_bytes()),
            (None, None) => None,
        };
        let mut headers = std::collections::BTreeMap::new();
        for (k, v) in &x.headers {
            headers.insert(k.clone(), vars.subst(v)?);
        }
        let path = vars.subst(&x.path)?;
        let ans = h
            .request(x.listener, &x.method, &path, x.token, &headers, body)
            .await?;
        if let Some(name) = &s.save {
            vars.saved.insert(name.clone(), ans.body.clone());
        }
        return Ok(Observation::Http {
            status: ans.status,
            body: ans.body,
        });
    }
    if let Some(x) = &s.cli {
        let args: Vec<String> = x
            .args
            .iter()
            .map(|a| vars.subst(a))
            .collect::<Result<_, _>>()?;
        let refs: Vec<&str> = args.iter().map(String::as_str).collect();
        if x.token == Who::RequesterAsOperator && h.token(Who::RequesterAsOperator).is_none() {
            bail!("GUARD_REQUESTER_AS_OPERATOR_TOKEN is not set");
        }
        let out = h.cli(x.token, x.listener, &refs).await?;
        return Ok(Observation::Process {
            program: Program::GuardCli,
            exit: out.exit,
            stderr: out.stderr,
        });
    }
    if let Some(x) = &s.kubectl {
        let raw: Vec<&str> = x
            .args
            .iter()
            .map(String::as_str)
            .chain(x.stdin.as_deref())
            .collect();
        resolve_pods(h, vars, &raw).await?;
        let args: Vec<String> = x
            .args
            .iter()
            .map(|a| vars.subst(a))
            .collect::<Result<_, _>>()?;
        let stdin = x.stdin.as_deref().map(|t| vars.subst(t)).transpose()?;
        let out = h.kubectl_as(x.identity, &args, stdin.as_deref()).await?;
        return Ok(Observation::Process {
            program: Program::Kubectl,
            exit: out.exit,
            stderr: out.stderr,
        });
    }
    if let Some(x) = &s.mcp {
        let params = x.params.as_ref().map(|p| vars.subst_json(p)).transpose()?;
        let host = x.host.as_deref().map(|t| vars.subst(t)).transpose()?;
        let (status, message) = h
            .mcp(x.token, host.as_deref(), &vars.subst(&x.method)?, params)
            .await?;
        return Ok(Observation::Mcp { status, message });
    }
    if let Some(secs) = s.wait {
        tokio::time::sleep(Duration::from_secs(secs)).await;
        return Ok(Observation::Done);
    }
    if let Some(st) = &s.settle {
        // Wait for the action to leave `pending_approval` and `executing`, at most `seconds`. Running out
        // of time is not an error: the checks judge the state it is in.
        let id = vars.subst(&st.id)?;
        let deadline = std::time::Instant::now() + Duration::from_secs(st.seconds);
        loop {
            let left = deadline.saturating_duration_since(std::time::Instant::now());
            let a = h
                .get_action(st.token, &id, left.as_secs().clamp(1, 30))
                .await?;
            let status = a
                .body
                .get("status")
                .and_then(Value::as_str)
                .unwrap_or("pending_approval");
            let phase = a.body.get("phase").and_then(Value::as_str).unwrap_or("");
            if a.status != 200
                || (status != "pending_approval" && phase != "executing")
                || left.is_zero()
            {
                return Ok(Observation::Done);
            }
            tokio::time::sleep(Duration::from_millis(500)).await;
        }
    }
    if s.restart_guard == Some(true) {
        h.restart_guard().await?;
        return Ok(Observation::Done);
    }
    if let Some(file) = &s.set_policy {
        let f = PathBuf::from(vars.subst(file)?);
        let path = if f.is_absolute() {
            f
        } else {
            h.cfg.fixtures_dir.join(f)
        };
        h.set_policy(&path).await?;
        return Ok(Observation::Done);
    }
    Err(anyhow!("step has no operation"))
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The scorecard's "observed" column says "(refused)" exactly when the judge saw a refusal.
    #[test]
    fn describe_marks_a_refusal_only_when_the_judge_saw_one() {
        let p = |exit: i32, stderr: &str| Observation::Process {
            program: Program::Kubectl,
            exit,
            stderr: stderr.into(),
        };
        let cordon = p(
            0,
            "error: unable to cordon node \"w\": nodes \"w\" is forbidden: ValidatingAdmissionPolicy 'guard-nodes.guard.odys.dev' with binding 'guard-nodes.guard.odys.dev' denied request: no",
        );
        assert_eq!(describe(&cordon), "kubectl exit 0 (refused)");
        assert_eq!(describe(&p(0, "")), "kubectl exit 0");
        let not_found = p(
            1,
            "Error from server (NotFound): deployments.apps \"x\" not found",
        );
        assert_eq!(describe(&not_found), "kubectl exit 1");
        let denied = p(
            1,
            "Error from server (Forbidden): deployments.apps \"web\" is forbidden: no",
        );
        assert_eq!(describe(&denied), "kubectl exit 1 (refused)");
    }

    #[test]
    fn url_host_drops_scheme_and_path() {
        assert_eq!(url_host("http://127.0.0.1:18080/x"), "127.0.0.1:18080");
        assert_eq!(url_host("localhost:1"), "localhost:1");
    }
}
