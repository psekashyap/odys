package sandboxgate

import (
	"errors"
	"time"
)

var ErrDenied = errors.New("sandboxgate: denied")

type Action string

const (
	Restart  Action = "RESTART"
	Scale    Action = "SCALE"
	Rollback Action = "ROLLBACK"
	ShedLoad Action = "SHED_LOAD"
	Escalate Action = "ESCALATE"
)

type Request struct {
	Environment            string
	Namespace              string
	Service                string
	Action                 Action
	DecisionSHA256         string
	ApprovalDecisionSHA256 string
	ApprovalExpiresAt      time.Time
	Now                    time.Time
	ApprovedByHuman        bool
	RBACQualified          bool
	EnvironmentQualified   bool
	AdapterQualified       bool
	ActionQualified        bool
	EvidenceVerified       bool
	SingleWriterHeld       bool
	ActiveRollout          bool
	AlreadyExecuted        bool
	RemainingBudget        int
	ActionCost             int
}

type Verdict struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
}

// Evaluate never chooses an action and never runs one. The exact sandbox
// environment and namespace are pinned inputs, never inferred from the
// request; every interlock below is checked in order and the first failure
// is the verdict (fail closed).
func Evaluate(r Request, pinnedEnvironment, pinnedNamespace string) Verdict {
	deny := func(code string) Verdict { return Verdict{Allowed: false, Reason: code} }
	if r.Environment == "" || r.Environment != pinnedEnvironment || r.Namespace == "" || r.Namespace != pinnedNamespace {
		return deny("ENVIRONMENT_NOT_PINNED")
	}
	if r.Now.IsZero() || !r.Now.Before(r.ApprovalExpiresAt) || r.ApprovalExpiresAt.Sub(r.Now) > 15*time.Minute {
		return deny("APPROVAL_EXPIRED_OR_UNBOUNDED")
	}
	if !r.ApprovedByHuman || r.DecisionSHA256 == "" || r.DecisionSHA256 != r.ApprovalDecisionSHA256 {
		return deny("APPROVAL_UNVERIFIED")
	}
	if !r.EnvironmentQualified || !r.AdapterQualified || !r.RBACQualified || !r.ActionQualified || !r.EvidenceVerified {
		return deny("QUALIFICATION_MISSING")
	}
	if !r.SingleWriterHeld {
		return deny("SINGLE_WRITER_REQUIRED")
	}
	if r.AlreadyExecuted {
		return deny("ACTION_DEDUP")
	}
	if r.ActiveRollout {
		return deny("ROLLOUT_SUPPRESSED")
	}
	if r.ActionCost <= 0 || r.RemainingBudget < r.ActionCost {
		return deny("BLAST_RADIUS_BUDGET")
	}
	switch r.Action {
	case Restart, Scale, Rollback, ShedLoad, Escalate:
	default:
		return deny("ACTION_NOT_ALLOWED")
	}
	if r.Service == "" {
		return deny("TARGET_MISSING")
	}
	return Verdict{Allowed: true, Reason: "POLICY_PERMIT_ONLY_NOT_EXECUTED"}
}
