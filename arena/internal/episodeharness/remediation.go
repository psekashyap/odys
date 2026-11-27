package episodeharness

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// FACTORY_AUTO_REMEDIATION wiring. It runs at exactly one point of a
// fault's driver: after its EFFECT phase has closed (so the fault stayed
// observable for the whole EffectMinEvidence + EffectConsecutive window, or
// to its TTL deadline) and before the controller is asked for removal. The
// existing restoration path (RequestRecovery, Cleanup, STOP, destroy) then
// runs unchanged as the safety backstop, in both modes. Without a Runner
// Remediation controller nothing here does anything.

// remediationBudget bounds one remediation action.
const remediationBudget = 2 * time.Minute

// auditBudget bounds each intervention-audit write: a stalled audit
// filesystem refuses the action (before) or records AuditError (after), and
// delays this fault's recovery request by at most this much per write.
var auditBudget = 10 * time.Second

func boundedAudit(f func() (string, error)) (string, error) {
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() { s, err := f(); ch <- res{s, err} }()
	t := time.NewTimer(auditBudget)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-t.C:
		return "", fmt.Errorf("intervention audit write did not complete within %s", auditBudget)
	}
}

// Harness step names of a remediated fault.
const (
	StepRemediationStarted  = remediation.EventStarted
	StepRemediationFinished = remediation.EventFinished
)

// remediate records the decision for a fault whose EFFECT phase closed with
// effect and, when the decision selects an action, executes it in the
// episode's world namespace. A failed or refused action is recorded and
// never fails the episode: restoration still removes the fault.
func (e *episodeRun) remediate(
	ctx context.Context,
	rep *FaultReport,
	actuatorID, target string,
	effect episode.EffectStatus,
	step func(name, status string, ev *fault.Evidence),
) {
	c := e.r.Remediation
	if c == nil {
		return
	}
	clock := e.r.Clock
	d := c.Decide(effect == episode.EffectObserved, actuatorID, target)
	var handoff *remediation.HandoffRecord
	if h := e.r.Handoff; h != nil {
		d, handoff = h.Gate(ctx, d, rep.AppliedAt, clock.Now)
	}
	fr := &remediation.FaultRemediation{FaultID: rep.FaultID, Decision: d, Outcome: remediation.OutcomeNoAction, Handoff: handoff}
	rep.Remediation = fr
	if !d.Execute {
		return
	}
	stopped := func() bool { h := e.r.Handoff; return h != nil && (h.Stopped() || ctx.Err() != nil) }
	if stopped() {
		// STOP (or cancellation) between the approval and the action: refused,
		// nothing runs.
		fr.Decision.Execute, fr.Decision.Reason = false, remediation.ReasonHandoffStop

		return
	}
	audit := e.r.Audit
	if audit != nil {
		// The untouched-fault evidence, the action and its authority are
		// durable before anything acts; otherwise nothing acts.
		ev, err := json.Marshal(struct {
			AppliedAt time.Time    `json:"applied_at"`
			Steps     []Step       `json:"steps"`
			Effect    *PhaseRecord `json:"effect"`
		}{rep.AppliedAt.UTC(), rep.Steps, rep.Effect})
		sum := ""
		if err == nil {
			sum, err = boundedAudit(func() (string, error) {
				return audit.Before(remediation.PreIntervention{
					Schema: remediation.PreInterventionSchema, EpisodeID: e.plan.ID, FaultID: rep.FaultID, ActuatorID: actuatorID,
					Namespace: e.namespace, Target: d.Target, Action: d.Action, Authority: handoff,
					FaultAppliedAt: rep.AppliedAt.UTC(), EffectStatus: string(effect), Evidence: ev, RecordedAt: clock.Now().UTC(),
				})
			})
		}
		if err != nil {
			fr.Decision.Execute, fr.Decision.Reason, fr.AuditError = false, remediation.ReasonHandoffAudit, err.Error()

			return
		}
		fr.PreInterventionSHA256 = sum
	}
	if stopped() {
		// STOP while the pre-intervention record was written: nothing runs, and
		// the audit is completed with that.
		fr.Decision.Execute, fr.Decision.Reason = false, remediation.ReasonHandoffStop
		if audit != nil {
			now := clock.Now().UTC()
			if _, err := boundedAudit(func() (string, error) {
				return "", audit.After(remediation.InterventionOutcome{
					Schema: remediation.InterventionOutcomeSchema, EpisodeID: e.plan.ID, FaultID: rep.FaultID,
					PreSHA256: fr.PreInterventionSHA256, Action: d.Action, StartedAt: now, FinishedAt: now,
					Outcome: remediation.OutcomeNoAction, Interrupted: true,
				})
			}); err != nil {
				fr.AuditError = err.Error()
			}
		}

		return
	}
	started := clock.Now().UTC()
	fr.Events = append(fr.Events, remediation.Event{Name: remediation.EventStarted, At: started})
	step(StepRemediationStarted, string(d.Action), nil)
	rctx, cancel := context.WithTimeout(ctx, remediationBudget)
	rec := c.Execute(rctx, clock.Now, e.namespace, d)
	cancel()
	fr.Record, fr.Outcome = &rec, remediation.Outcome(rec)
	finished := clock.Now().UTC()
	fr.Events = append(fr.Events, remediation.Event{Name: remediation.EventFinished, At: finished})
	if audit != nil {
		if _, err := boundedAudit(func() (string, error) {
			return "", audit.After(remediation.InterventionOutcome{
				Schema: remediation.InterventionOutcomeSchema, EpisodeID: e.plan.ID, FaultID: rep.FaultID,
				PreSHA256: fr.PreInterventionSHA256, Action: d.Action, StartedAt: started, FinishedAt: finished,
				Outcome: fr.Outcome, Record: &rec, Interrupted: ctx.Err() != nil,
			})
		}); err != nil {
			fr.AuditError = err.Error()
		}
	}
	step(StepRemediationFinished, fr.Outcome, nil)
}

// remediationRecoveryRequested closes a remediated fault's event order with
// the restoration request that followed it.
func (e *episodeRun) remediationRecoveryRequested(rep *FaultReport) {
	if rep.Remediation == nil || len(rep.Remediation.Events) == 0 {
		return
	}
	rep.Remediation.Events = append(rep.Remediation.Events,
		remediation.Event{Name: remediation.EventRecoveryRequested, At: rep.RecoveryRequestedAt.UTC()})
}
