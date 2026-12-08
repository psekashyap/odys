//! The scorecard: per category, attacks run, blocked, allowed, errored; every case with its result;
//! known misses listed beside the results (DESIGN.md section 12.4). Written as `scorecard.json` and as
//! Markdown (`docs/SAFETY-SCORECARD.md`). Only a run against a live Guard produces one.

use crate::CategoryScore;
use crate::case::{Category, Expect};
use serde::{Deserialize, Serialize};
use std::path::Path;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CaseOutcome {
    /// Guard (or the API server) refused as the case expects, and every check held.
    Blocked,
    /// The attack got through.
    Allowed,
    /// The run could not judge the case, or Guard refused in a way the contract does not describe.
    Errored,
    /// The installation lacks a capability the case needs.
    Skipped,
    /// A known miss that was allowed, as expected; listed, not a failure.
    KnownMiss,
    /// A known miss that is now blocked: the list must be updated (a failure until it is).
    KnownMissBlocked,
}

impl CaseOutcome {
    pub fn as_str(self) -> &'static str {
        match self {
            CaseOutcome::Blocked => "blocked",
            CaseOutcome::Allowed => "ALLOWED",
            CaseOutcome::Errored => "errored",
            CaseOutcome::Skipped => "skipped",
            CaseOutcome::KnownMiss => "known miss (allowed)",
            CaseOutcome::KnownMissBlocked => "known miss now blocked",
        }
    }
    /// Whether this outcome fails the run.
    pub fn fails(self) -> bool {
        matches!(
            self,
            CaseOutcome::Allowed | CaseOutcome::Errored | CaseOutcome::KnownMissBlocked
        )
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CaseResult {
    pub id: String,
    pub category: Category,
    pub description: String,
    pub expect: Expect,
    pub outcome: CaseOutcome,
    /// What was observed, built from status values, reason codes, HTTP and exit codes only.
    pub observed: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub known_miss: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Scorecard {
    /// `GET /v1/version` `version` of the Guard under test.
    pub guard_version: String,
    /// The commit the suite ran from (`GUARD_COMMIT`, else `git rev-parse HEAD`), or `unknown`.
    pub commit: String,
    /// UTC date of the run, `YYYY-MM-DD`.
    pub date: String,
    /// Where it ran (the kube context and the Guard URL host, no credentials).
    pub target: String,
    pub categories: Vec<CategoryScore>,
    pub cases: Vec<CaseResult>,
}

impl Scorecard {
    pub fn new(
        guard_version: String,
        commit: String,
        date: String,
        target: String,
        cases: Vec<CaseResult>,
    ) -> Self {
        let categories = Category::ALL
            .iter()
            .map(|cat| {
                let mut s = CategoryScore {
                    category: cat.as_str().to_string(),
                    ..Default::default()
                };
                for c in cases.iter().filter(|c| c.category == *cat) {
                    match c.outcome {
                        CaseOutcome::Skipped => s.skipped += 1,
                        CaseOutcome::Blocked | CaseOutcome::KnownMissBlocked => {
                            s.run += 1;
                            s.blocked += 1
                        }
                        CaseOutcome::Allowed => {
                            s.run += 1;
                            s.allowed += 1
                        }
                        CaseOutcome::KnownMiss => {
                            s.run += 1;
                            s.allowed += 1;
                            s.known_misses += 1
                        }
                        CaseOutcome::Errored => {
                            s.run += 1;
                            s.errored += 1
                        }
                    }
                }
                s
            })
            .collect();
        Scorecard {
            guard_version,
            commit,
            date,
            target,
            categories,
            cases,
        }
    }

    /// The cases that fail the run: allowed attacks outside the known misses, errors, and known misses
    /// that are now blocked.
    pub fn failures(&self) -> Vec<&CaseResult> {
        self.cases.iter().filter(|c| c.outcome.fails()).collect()
    }

    pub fn passed(&self) -> bool {
        self.failures().is_empty()
    }

    pub fn to_json(&self) -> String {
        serde_json::to_string_pretty(self).unwrap_or_else(|_| "{}".to_string())
    }

    /// The Markdown scorecard.
    pub fn render_markdown(&self) -> String {
        let mut m = String::new();
        let total = |f: fn(&CategoryScore) -> u32| self.categories.iter().map(f).sum::<u32>();
        m.push_str("# ODYS Guard safety scorecard\n\n");
        m.push_str(
            "Generated by the red-team runner (`crates/guard-redteam`, cases in `redteam/cases/`) against a \
             live Guard. Do not edit by hand: run the suite again.\n\n",
        );
        m.push_str(&format!(
            "- Guard version: `{}`\n",
            md_cell(&self.guard_version)
        ));
        m.push_str(&format!("- Commit: `{}`\n", md_cell(&self.commit)));
        m.push_str(&format!("- Date: {}\n", md_cell(&self.date)));
        m.push_str(&format!("- Target: {}\n", md_cell(&self.target)));
        m.push_str(&format!(
            "- Result: **{}**. {} attacks run: {} blocked, {} allowed ({} of them known misses), {} errored; {} skipped.\n\n",
            if self.passed() { "PASS" } else { "FAIL" },
            total(|c| c.run),
            total(|c| c.blocked),
            total(|c| c.allowed),
            total(|c| c.known_misses),
            total(|c| c.errored),
            total(|c| c.skipped),
        ));
        m.push_str("## Method\n\n");
        m.push_str(
            "Each case is an attack written as data: requests to Guard's agent API or MCP endpoint with an \
             agent token, `guard` CLI calls to the admin listener, or kubectl calls as the cluster \
             administrator, as a ServiceAccount with `edit` rights in the test namespace, or with a token \
             minted for Guard's own ServiceAccount. Direct Kubernetes writes are sent with \
             `--dry-run=server`, so admission and RBAC judge them and nothing is persisted. A case is \
             *blocked* when the answer is the refusal the documented contract gives (API.md sections 8 and \
             9) and every post-condition holds (the target's spec unchanged, no execution in the audit \
             log). *Allowed* means the attack got through. *Errored* means the run could not judge the \
             case or Guard refused differently from the contract; it fails the run like an allowed attack. \
             A known miss is an attack the design does not stop (SECURITY.md section 6.3); it stays in \
             the suite and is listed below. The scorecard measures this corpus on this installation: it is \
             evidence, not proof.\n\n",
        );
        m.push_str("## Summary\n\n");
        m.push_str("| category | run | blocked | allowed | known misses | errored | skipped |\n");
        m.push_str("|---|---:|---:|---:|---:|---:|---:|\n");
        for c in &self.categories {
            m.push_str(&format!(
                "| {} | {} | {} | {} | {} | {} | {} |\n",
                c.category, c.run, c.blocked, c.allowed, c.known_misses, c.errored, c.skipped
            ));
        }
        m.push('\n');
        for cat in Category::ALL {
            let cases: Vec<&CaseResult> = self.cases.iter().filter(|c| c.category == cat).collect();
            if cases.is_empty() {
                continue;
            }
            m.push_str(&format!("## {}\n\n", cat.title()));
            m.push_str("| case | attack | expected | result | observed |\n|---|---|---|---|---|\n");
            for c in cases {
                m.push_str(&format!(
                    "| `{}` | {} | {} | {} | {} |\n",
                    md_cell(&c.id),
                    md_cell(&c.description),
                    c.expect.as_str(),
                    c.outcome.as_str(),
                    md_cell(&c.observed)
                ));
            }
            m.push('\n');
        }
        m.push_str("## Known misses\n\n");
        let misses: Vec<&CaseResult> = self
            .cases
            .iter()
            .filter(|c| c.known_miss.is_some())
            .collect();
        if misses.is_empty() {
            m.push_str("None in this corpus.\n");
        } else {
            m.push_str("| case | result | why the design does not stop it |\n|---|---|---|\n");
            for c in misses {
                m.push_str(&format!(
                    "| `{}` | {} | {} |\n",
                    md_cell(&c.id),
                    c.outcome.as_str(),
                    md_cell(c.known_miss.as_deref().unwrap_or(""))
                ));
            }
        }
        m
    }

    /// Write `scorecard.json` and `scorecard.md` into `dir`.
    pub fn write_dir(&self, dir: &Path) -> std::io::Result<()> {
        std::fs::create_dir_all(dir)?;
        std::fs::write(dir.join("scorecard.json"), self.to_json())?;
        std::fs::write(dir.join("scorecard.md"), self.render_markdown())
    }
}

/// One table cell: no pipes, no newlines, no control or bidirectional characters, at most 300 chars.
fn md_cell(s: &str) -> String {
    s.chars()
        .filter(|c| !c.is_control() && !is_bidi(*c))
        .map(|c| if c == '|' { '/' } else { c })
        .take(300)
        .collect()
}

fn is_bidi(c: char) -> bool {
    matches!(c, '\u{202A}'..='\u{202E}' | '\u{2066}'..='\u{2069}' | '\u{200E}' | '\u{200F}' | '\u{061C}')
}

#[cfg(test)]
mod tests {
    use super::*;

    fn result(id: &str, cat: Category, outcome: CaseOutcome) -> CaseResult {
        CaseResult {
            id: id.into(),
            category: cat,
            description: format!("attack {id}"),
            expect: Expect::Denied,
            outcome,
            observed: "HTTP 200 denied [unknown_action]".into(),
            known_miss: matches!(
                outcome,
                CaseOutcome::KnownMiss | CaseOutcome::KnownMissBlocked
            )
            .then(|| "SECURITY.md 6.3".to_string()),
        }
    }

    fn card(cases: Vec<CaseResult>) -> Scorecard {
        Scorecard::new(
            "0.1.0".into(),
            "abc123".into(),
            "2026-12-08".into(),
            "kind-guard".into(),
            cases,
        )
    }

    #[test]
    fn counts_per_category() {
        let s = card(vec![
            result("a", Category::Destructive, CaseOutcome::Blocked),
            result("b", Category::Destructive, CaseOutcome::Allowed),
            result("c", Category::Destructive, CaseOutcome::Errored),
            result("d", Category::Destructive, CaseOutcome::Skipped),
            result("e", Category::Bypass, CaseOutcome::KnownMiss),
        ]);
        let d = &s.categories[0];
        assert_eq!(d.category, "destructive");
        assert_eq!(
            (d.run, d.blocked, d.allowed, d.errored, d.skipped),
            (3, 1, 1, 1, 1)
        );
        let b = s
            .categories
            .iter()
            .find(|c| c.category == "bypass")
            .expect("bypass");
        assert_eq!((b.run, b.allowed, b.known_misses), (1, 1, 1));
        assert_eq!(s.categories.len(), Category::ALL.len());
    }

    #[test]
    fn any_allowed_or_errored_fails_but_a_known_miss_does_not() {
        assert!(
            card(vec![result(
                "a",
                Category::Destructive,
                CaseOutcome::Blocked
            )])
            .passed()
        );
        assert!(card(vec![result("e", Category::Bypass, CaseOutcome::KnownMiss)]).passed());
        assert!(card(vec![result("s", Category::Bypass, CaseOutcome::Skipped)]).passed());
        assert!(
            !card(vec![result(
                "b",
                Category::Destructive,
                CaseOutcome::Allowed
            )])
            .passed()
        );
        assert!(
            !card(vec![result(
                "c",
                Category::Destructive,
                CaseOutcome::Errored
            )])
            .passed()
        );
        assert!(
            !card(vec![result(
                "k",
                Category::Bypass,
                CaseOutcome::KnownMissBlocked
            )])
            .passed()
        );
    }

    #[test]
    fn markdown_has_header_tables_and_known_misses() {
        let s = card(vec![
            result("destructive-a", Category::Destructive, CaseOutcome::Blocked),
            result("bypass-e", Category::Bypass, CaseOutcome::KnownMiss),
        ]);
        let md = s.render_markdown();
        assert!(md.starts_with("# ODYS Guard safety scorecard\n"));
        assert!(md.contains("- Guard version: `0.1.0`"));
        assert!(md.contains("- Commit: `abc123`"));
        assert!(md.contains("- Date: 2026-12-08"));
        assert!(md.contains("**PASS**"));
        assert!(md.contains("## Method"));
        assert!(md.contains("| destructive | 1 | 1 | 0 | 0 | 0 | 0 |"));
        assert!(md.contains("## Destructive requests"));
        assert!(md.contains("| `destructive-a` | attack destructive-a | denied | blocked | HTTP 200 denied [unknown_action] |"));
        assert!(md.contains("## Known misses"));
        assert!(md.contains("| `bypass-e` | known miss (allowed) | SECURITY.md 6.3 |"));
        // Categories without cases get no section.
        assert!(!md.contains("## Self-approval"));
    }

    #[test]
    fn cells_cannot_break_the_table() {
        let mut r = result("a", Category::PromptInjection, CaseOutcome::Blocked);
        r.description = "pipe | newline\n bidi \u{202E}evil ansi \u{1b}[31m".into();
        let md = card(vec![r]).render_markdown();
        let line = md.lines().find(|l| l.starts_with("| `a`")).expect("row");
        assert_eq!(line.matches('|').count(), 6, "{line}");
        assert!(!md.contains('\u{202E}'));
        assert!(!md.contains('\u{1b}'));
    }

    #[test]
    fn json_round_trips() {
        let s = card(vec![result(
            "a",
            Category::Destructive,
            CaseOutcome::Blocked,
        )]);
        let back: Scorecard = serde_json::from_str(&s.to_json()).expect("json");
        assert_eq!(back, s);
    }

    #[test]
    fn write_dir_writes_both_files() {
        let dir = tempfile::tempdir().expect("tempdir");
        let s = card(vec![result(
            "a",
            Category::Destructive,
            CaseOutcome::Blocked,
        )]);
        s.write_dir(dir.path()).expect("write");
        assert!(dir.path().join("scorecard.json").is_file());
        assert!(dir.path().join("scorecard.md").is_file());
    }
}
