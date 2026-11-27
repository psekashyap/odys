package sandboxgate

import (
	"testing"
	"time"
)

func authorized() Request {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	return Request{Environment: "local-qualified-sandbox", Namespace: "odys-sandbox", Service: "orders", Action: Restart,
		DecisionSHA256: "frozen-hash", ApprovalDecisionSHA256: "frozen-hash", ApprovalExpiresAt: now.Add(10 * time.Minute), Now: now,
		ApprovedByHuman: true, RBACQualified: true, EnvironmentQualified: true, AdapterQualified: true, ActionQualified: true, EvidenceVerified: true,
		SingleWriterHeld: true, RemainingBudget: 4, ActionCost: 2}
}
func TestPolicyPermitNotExecution(t *testing.T) {
	r := authorized()
	v := Evaluate(r, r.Environment, r.Namespace)
	if !v.Allowed || v.Reason != "POLICY_PERMIT_ONLY_NOT_EXECUTED" {
		t.Fatal(v)
	}
}
func TestSafetyInterlocksFailClosed(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Request)
		reason string
	}{
		{"unqualified_environment", func(r *Request) { r.EnvironmentQualified = false }, "QUALIFICATION_MISSING"},
		{"unqualified_adapter", func(r *Request) { r.AdapterQualified = false }, "QUALIFICATION_MISSING"},
		{"unqualified_rbac", func(r *Request) { r.RBACQualified = false }, "QUALIFICATION_MISSING"},
		{"unqualified_action", func(r *Request) { r.ActionQualified = false }, "QUALIFICATION_MISSING"},
		{"missing_evidence", func(r *Request) { r.EvidenceVerified = false }, "QUALIFICATION_MISSING"},
		{"no_human", func(r *Request) { r.ApprovedByHuman = false }, "APPROVAL_UNVERIFIED"},
		{"wrong_decision", func(r *Request) { r.ApprovalDecisionSHA256 = "other" }, "APPROVAL_UNVERIFIED"},
		{"expired_approval", func(r *Request) { r.Now = r.ApprovalExpiresAt }, "APPROVAL_EXPIRED_OR_UNBOUNDED"},
		{"long_approval", func(r *Request) { r.ApprovalExpiresAt = r.Now.Add(16 * time.Minute) }, "APPROVAL_EXPIRED_OR_UNBOUNDED"},
		{"writer_conflict", func(r *Request) { r.SingleWriterHeld = false }, "SINGLE_WRITER_REQUIRED"},
		{"duplicate", func(r *Request) { r.AlreadyExecuted = true }, "ACTION_DEDUP"},
		{"active_rollout", func(r *Request) { r.ActiveRollout = true }, "ROLLOUT_SUPPRESSED"},
		{"over_budget", func(r *Request) { r.ActionCost = 5 }, "BLAST_RADIUS_BUDGET"},
		{"zero_cost", func(r *Request) { r.ActionCost = 0 }, "BLAST_RADIUS_BUDGET"},
		{"unknown_action", func(r *Request) { r.Action = "DELETE_NAMESPACE" }, "ACTION_NOT_ALLOWED"},
		{"missing_target", func(r *Request) { r.Service = "" }, "TARGET_MISSING"},
		{"foreign_namespace", func(r *Request) { r.Namespace = "arena-active" }, "ENVIRONMENT_NOT_PINNED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := authorized()
			tt.change(&r)
			v := Evaluate(r, "local-qualified-sandbox", "odys-sandbox")
			if v.Allowed || v.Reason != tt.reason {
				t.Fatalf("got %+v want denied %s", v, tt.reason)
			}
		})
	}
}
