//! What a conformance check found.

use crate::rule::Rule;
use guard_audit::AnchorHead;
use std::collections::BTreeMap;
use std::fmt;

/// One record that breaks one rule.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Violation {
    pub rule: Rule,
    /// The sequence number of the record that breaks the rule.
    pub seq: u64,
    pub action_id: Option<String>,
    pub message: String,
}

impl fmt::Display for Violation {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "violation: {} seq={} action={}: {}",
            self.rule,
            self.seq,
            self.action_id.as_deref().unwrap_or("-"),
            self.message
        )
    }
}

/// One check that was skipped because the log does not hold what the rule needs.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NotCheckable {
    pub rule: Rule,
    pub seq: u64,
    pub action_id: Option<String>,
    pub why: String,
}

/// The result of replaying one log.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Report {
    /// Records read and replayed.
    pub records: usize,
    /// Actions received (`request_received` records with a new id).
    pub actions: usize,
    /// `execution_started` records, void ones included.
    pub starts: usize,
    /// Starts that never counted: named by an `unconfirmed` record or after the anchor.
    pub void_starts: usize,
    /// In log order.
    pub violations: Vec<Violation>,
    pub not_checkable: Vec<NotCheckable>,
    /// The anchor the log was checked against, if one was given.
    pub anchor: Option<AnchorHead>,
    /// The final line of the last file had no newline (a write cut short by a crash); it was not read.
    pub torn_tail: bool,
}

impl Report {
    pub fn conforms(&self) -> bool {
        self.violations.is_empty()
    }

    /// The rules broken, each once, in the order of their first violation.
    pub fn rules_broken(&self) -> Vec<Rule> {
        let mut out = Vec::new();
        for v in &self.violations {
            if !out.contains(&v.rule) {
                out.push(v.rule);
            }
        }
        out
    }

    /// The last line of the output.
    pub fn summary(&self) -> String {
        let mut s = format!(
            "{}: {} record{}, {} action{}, {} start{} ({} void) checked; {} violation{}; not checkable: {}",
            if self.conforms() {
                "conforms"
            } else {
                "does not conform"
            },
            self.records,
            plural(self.records),
            self.actions,
            plural(self.actions),
            self.starts,
            plural(self.starts),
            self.void_starts,
            self.violations.len(),
            plural(self.violations.len()),
            self.not_checkable.len(),
        );
        if !self.not_checkable.is_empty() {
            let mut by_rule: BTreeMap<Rule, usize> = BTreeMap::new();
            for n in &self.not_checkable {
                *by_rule.entry(n.rule).or_default() += 1;
            }
            let parts: Vec<String> = by_rule
                .iter()
                .map(|(r, n)| format!("{r} {n}"))
                .collect();
            s.push_str(&format!(" ({})", parts.join(", ")));
        }
        if let Some(a) = &self.anchor {
            s.push_str(&format!("; anchor {a}"));
        }
        if self.torn_tail {
            s.push_str("; the final line is incomplete and was not read");
        }
        s
    }
}

fn plural(n: usize) -> &'static str {
    if n == 1 { "" } else { "s" }
}

/// One line per violation, then the summary line.
impl fmt::Display for Report {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        for v in &self.violations {
            writeln!(f, "{v}")?;
        }
        write!(f, "{}", self.summary())
    }
}
