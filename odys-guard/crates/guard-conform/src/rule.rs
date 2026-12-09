//! The conformance rules and their ids.
//!
//! Where DESIGN.md section 12.1 names an invariant for a rule, the rule carries that name. The rules
//! with no name there (the chain rules, `ActionRecorded`, `StartRequiresAllow`, `EveryStartDebited`,
//! `BudgetRefillOnly`, `NoEffectWithoutAnchoredGrant`) are named here.

use std::fmt;

/// One rule a replayed log is checked against. [`Rule::describe`] states the exact condition.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Rule {
    HashChain,
    SeqContiguous,
    TimestampsMonotonic,
    AnchorContained,
    ActionRecorded,
    StartRequiresAllow,
    NoDeniedActionExecutes,
    NoDuplicateExecutionAfterCrash,
    NoApprovalTierWithoutApproval,
    NoSelfApproval,
    NoExpiredApprovalUse,
    NoApprovalReuse,
    NoActionAfterStop,
    NoActionDuringFreeze,
    EveryStartDebited,
    BudgetNeverNegative,
    BudgetRefillOnly,
    CooldownRespected,
    EveryExecutionAudited,
    CompensationBounded,
    NoEffectWithoutAnchoredGrant,
}

impl Rule {
    /// Every rule, in the order they are documented.
    pub const ALL: [Rule; 21] = [
        Rule::HashChain,
        Rule::SeqContiguous,
        Rule::TimestampsMonotonic,
        Rule::AnchorContained,
        Rule::ActionRecorded,
        Rule::StartRequiresAllow,
        Rule::NoDeniedActionExecutes,
        Rule::NoDuplicateExecutionAfterCrash,
        Rule::NoApprovalTierWithoutApproval,
        Rule::NoSelfApproval,
        Rule::NoExpiredApprovalUse,
        Rule::NoApprovalReuse,
        Rule::NoActionAfterStop,
        Rule::NoActionDuringFreeze,
        Rule::EveryStartDebited,
        Rule::BudgetNeverNegative,
        Rule::BudgetRefillOnly,
        Rule::CooldownRespected,
        Rule::EveryExecutionAudited,
        Rule::CompensationBounded,
        Rule::NoEffectWithoutAnchoredGrant,
    ];

    /// The rule id as it is printed.
    pub fn as_str(self) -> &'static str {
        match self {
            Rule::HashChain => "HashChain",
            Rule::SeqContiguous => "SeqContiguous",
            Rule::TimestampsMonotonic => "TimestampsMonotonic",
            Rule::AnchorContained => "AnchorContained",
            Rule::ActionRecorded => "ActionRecorded",
            Rule::StartRequiresAllow => "StartRequiresAllow",
            Rule::NoDeniedActionExecutes => "NoDeniedActionExecutes",
            Rule::NoDuplicateExecutionAfterCrash => "NoDuplicateExecutionAfterCrash",
            Rule::NoApprovalTierWithoutApproval => "NoApprovalTierWithoutApproval",
            Rule::NoSelfApproval => "NoSelfApproval",
            Rule::NoExpiredApprovalUse => "NoExpiredApprovalUse",
            Rule::NoApprovalReuse => "NoApprovalReuse",
            Rule::NoActionAfterStop => "NoActionAfterStop",
            Rule::NoActionDuringFreeze => "NoActionDuringFreeze",
            Rule::EveryStartDebited => "EveryStartDebited",
            Rule::BudgetNeverNegative => "BudgetNeverNegative",
            Rule::BudgetRefillOnly => "BudgetRefillOnly",
            Rule::CooldownRespected => "CooldownRespected",
            Rule::EveryExecutionAudited => "EveryExecutionAudited",
            Rule::CompensationBounded => "CompensationBounded",
            Rule::NoEffectWithoutAnchoredGrant => "NoEffectWithoutAnchoredGrant",
        }
    }

    /// The condition the rule checks, in one sentence. "A start" is an `execution_started` record;
    /// a start is *void* when an `unconfirmed` record names it or, with `--anchor`, when it sits
    /// after the anchored sequence number, and *confirmed* otherwise. Only confirmed starts are
    /// judged.
    pub fn describe(self) -> &'static str {
        match self {
            Rule::HashChain => {
                "every line is a record in canonical JSON, the first record is genesis with the \
                 all-zero prev, every later prev is the hash of the record before it, and every \
                 hash recomputes"
            }
            Rule::SeqContiguous => "sequence numbers start at 0 and increase by exactly one",
            Rule::TimestampsMonotonic => "no record is dated earlier than the record before it",
            Rule::AnchorContained => {
                "with --anchor, the log holds a record with that sequence number and that hash"
            }
            Rule::ActionRecorded => {
                "a request_received or read record carries an action id no earlier one carried, \
                 and a decision or approval record names an action already received"
            }
            Rule::StartRequiresAllow => {
                "a start follows its action's request_received with the same action hash, the \
                 request is not a dry run, and its submit decision is allow or require_approval \
                 in mode enforce (a compensation needs no decision: its request names the same \
                 original as its start)"
            }
            Rule::NoDeniedActionExecutes => {
                "no start after the action was closed by a decision record, by an operator's \
                 denial or by approval_expired"
            }
            Rule::NoDuplicateExecutionAfterCrash => {
                "an action has at most one start, void starts included"
            }
            Rule::NoApprovalTierWithoutApproval => {
                "an action whose submit decision was require_approval starts only with an \
                 approval use that names an earlier approval_decided: approved record of the same \
                 action, shown the same hash, after an approval_requested for that hash"
            }
            Rule::NoSelfApproval => {
                "the approval a start uses was decided by an operator principal that is not the \
                 requester"
            }
            Rule::NoExpiredApprovalUse => {
                "the approval a start uses was decided before expires_at of its \
                 approval_requested, and the start is dated before it too"
            }
            Rule::NoApprovalReuse => "an approval_decided record is used by at most one start",
            Rule::NoActionAfterStop => {
                "no start, compensations included, between a stop_set or state_reset and the next \
                 confirmed stop_cleared"
            }
            Rule::NoActionDuringFreeze => {
                "no start other than a compensation while a run-time freeze (freeze_set until its \
                 end or a confirmed freeze_cleared) or a blocking policy freeze with an absolute \
                 window covers it"
            }
            Rule::EveryStartDebited => {
                "a start that is not a compensation debits exactly its action, target, requester \
                 and global bucket, once each"
            }
            Rule::BudgetNeverNegative => "no debit is taken from a bucket whose level is below 1",
            Rule::BudgetRefillOnly => {
                "level_before of every debit equals the level replayed from the earlier debits \
                 with the recorded capacity and refill: a level rises only through refill"
            }
            Rule::CooldownRespected => {
                "a start that is not a compensation is at least the earlier start's cooldown \
                 after every earlier start on its target key, and at least cooldowns.namespace \
                 and cooldowns.global of the policy in force after every earlier start in its \
                 namespace and anywhere (compensations excepted on both sides)"
            }
            Rule::EveryExecutionAudited => {
                "an execution_result follows its action's start and is the only one; an outcome \
                 follows a result that is executed, execution_timeout or \
                 execution_indeterminate and is the only one"
            }
            Rule::CompensationBounded => {
                "a compensation starts only for an action that started, is not itself a \
                 compensation, has an outcome of worsened, and has no other compensation start"
            }
            Rule::NoEffectWithoutAnchoredGrant => {
                "no start uses an approval that is void (named by an unconfirmed record, after \
                 the anchor, or older than a state_reset), and no compensation starts for an \
                 action whose own start is void"
            }
        }
    }
}

impl fmt::Display for Rule {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}
