package episodeharness_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// The ODYS recovery handoff inside a real harness episode (fake cluster):
// the executor's one remediation point executes the catalogue action only
// with a matching governance-approved request; everything else is refused
// and recorded, and restoration always runs to RECOVERY_VERIFIED.

const hoEpisode = "harnesstest"

type hoSource struct {
	mu    sync.Mutex
	now   func() time.Time
	make  func(now time.Time) []remediation.HandoffRequest
	err   error
	reads int
}

func (s *hoSource) Requests(context.Context) ([]remediation.HandoffRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	if s.make == nil {
		return nil, nil
	}

	return s.make(s.now()), nil
}

func hoRequest(action remediation.Action, target string) func(time.Time) []remediation.HandoffRequest {
	return func(now time.Time) []remediation.HandoffRequest {
		return []remediation.HandoffRequest{{
			Schema: remediation.HandoffSchema, EpisodeID: hoEpisode, DecisionID: "dec-0001",
			VerdictSHA256: strings.Repeat("a", 64), GrantSHA256: strings.Repeat("b", 64),
			Action: action, Target: target, IssuedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Minute),
		}}
	}
}

type failExec struct{ calls int }

func (f *failExec) Run(context.Context, remediation.Action, string, string) error {
	f.calls++

	return errors.New("rollout restart: connection reset")
}

// memAudit is an in-memory InterventionAudit that records what it was given,
// when (virtual clock), and can refuse.
type memAudit struct {
	mu       sync.Mutex
	now      func() time.Time
	pre      []remediation.PreIntervention
	preAt    []time.Time
	outcomes []remediation.InterventionOutcome
	fail     error
	// onBefore runs inside Before (a STOP latched, or a stall, while writing)
	onBefore func()
}

func (a *memAudit) Before(p remediation.PreIntervention) (string, error) {
	if a.onBefore != nil {
		a.onBefore()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail != nil {
		return "", a.fail
	}
	a.pre, a.preAt = append(a.pre, p), append(a.preAt, a.now())

	return strings.Repeat("e", 64), nil
}

func (a *memAudit) After(o remediation.InterventionOutcome) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.outcomes = append(a.outcomes, o)

	return nil
}

var lastAudit *memAudit

func runWithHandoff(t *testing.T, id string, exec remediation.Executor, src *hoSource, stopped func() bool) episodeharness.FaultReport {
	t.Helper()
	return runWithHandoffAudit(t, id, exec, src, stopped, nil)
}

func runWithHandoffAudit(t *testing.T, id string, exec remediation.Executor, src *hoSource, stopped func() bool, fail error, onBefore ...func()) episodeharness.FaultReport {
	t.Helper()
	r := newRigAtScale(t, adaptiveScale, id)
	if src.now == nil {
		src.now = r.clock.Now
	}
	if re, ok := exec.(*remExec); ok {
		re.now = r.clock.Now
	}
	runner := r.runner()
	c, err := remediation.NewController(true, exec)
	if err != nil {
		t.Fatal(err)
	}
	h, err := remediation.NewHandoff(src, hoEpisode, stopped)
	if err != nil {
		t.Fatal(err)
	}
	lastAudit = &memAudit{now: r.clock.Now, fail: fail}
	if len(onBefore) > 0 {
		lastAudit.onBefore = onBefore[0]
	}
	runner.Remediation, runner.Handoff, runner.Audit = c, h, lastAudit
	sc := e2(t, id)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-handoff", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	if len(res.Faults) != 1 || !reflect.DeepEqual(res.Faults[0].Lifecycle, fullPath) {
		t.Fatalf("restoration did not run to RECOVERY_VERIFIED: %+v", res.Faults)
	}

	return res.Faults[0]
}

func never() bool { return false }

func TestHandoffApprovedBoundedActionRunsOnceAtTheRemediationPoint(t *testing.T) {
	exec := &remExec{}
	src := &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}
	rep := runWithHandoff(t, f2, exec, src, never)
	calls := exec.all()
	if len(calls) != 1 || calls[0].action != remediation.ActionRestartWorkload || calls[0].ns != "arena-harnesstest" || calls[0].deploy != harnessChoiceService(f2) {
		t.Fatalf("calls %+v", calls)
	}
	fr := rep.Remediation
	if fr == nil || fr.Outcome != remediation.OutcomeSucceeded || fr.Decision.Reason != remediation.ReasonHandoffApproved ||
		fr.Handoff == nil || fr.Handoff.DecisionID != "dec-0001" || fr.Handoff.VerdictSHA256 != strings.Repeat("a", 64) || fr.Handoff.Considered != 1 {
		t.Fatalf("record %+v handoff %+v", fr, fr.Handoff)
	}
	if calls[0].at.Before(rep.Effect.End) || rep.RecoveryRequestedAt.Before(calls[0].at) {
		t.Fatalf("action at %s outside effect end %s .. recovery request %s", calls[0].at, rep.Effect.End, rep.RecoveryRequestedAt)
	}
}

func TestHandoffRefusalsExecuteNothingAndAreRecorded(t *testing.T) {
	stopSet := func() bool { return true }
	for _, tc := range []struct {
		name    string
		id      string
		src     *hoSource
		stopped func() bool
		reason  remediation.Reason
		why     string
	}{
		{"no request", f2, &hoSource{}, never, remediation.ReasonHandoffNoRequest, ""},
		{"another target", f2, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, "svc-unrelated")}, never, remediation.ReasonHandoffNoRequest, "target differs"},
		{"another action", f2, &hoSource{make: hoRequest(remediation.ActionRolloutUndo, harnessChoiceService(f2))}, never, remediation.ReasonHandoffNoRequest, "action differs"},
		{"STOP latch", f2, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, stopSet, remediation.ReasonHandoffStop, ""},
		{"unreadable", f2, &hoSource{err: errors.New("handoff entry is a symlink")}, never, remediation.ReasonHandoffUnreadable, ""},
		// the bad-deploy rollback stays blocked whatever ODYS approved
		{"protected rollback", f6, &hoSource{make: hoRequest(remediation.ActionRolloutUndo, "svc-front")}, never, remediation.ReasonHandoffProtected, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &remExec{}
			rep := runWithHandoff(t, tc.id, exec, tc.src, tc.stopped)
			if calls := exec.all(); len(calls) != 0 {
				t.Fatalf("executed %+v", calls)
			}
			fr := rep.Remediation
			if fr == nil || fr.Decision.Execute || fr.Decision.Reason != tc.reason || fr.Outcome != remediation.OutcomeNoAction || fr.Handoff == nil {
				t.Fatalf("record %+v", fr)
			}
			if tc.why != "" && !strings.Contains(strings.Join(fr.Handoff.Refusals, ";"), tc.why) {
				t.Fatalf("refusals %v", fr.Handoff.Refusals)
			}
		})
	}
}

func TestHandoffStopBetweenApprovalAndActionRefuses(t *testing.T) {
	exec := &remExec{}
	n := 0
	stopped := func() bool { n++; return n > 1 } // clear at the gate, set right before the action
	rep := runWithHandoff(t, f2, exec, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, stopped)
	if calls := exec.all(); len(calls) != 0 {
		t.Fatalf("executed after STOP: %+v", calls)
	}
	if fr := rep.Remediation; fr == nil || fr.Decision.Reason != remediation.ReasonHandoffStop || fr.Outcome != remediation.OutcomeNoAction {
		t.Fatalf("record %+v handoff %+v", fr, fr.Handoff)
	}
}

func TestHandoffFailedActionIsRecordedAndRestorationStillRuns(t *testing.T) {
	exec := &failExec{}
	rep := runWithHandoff(t, f2, exec, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, never)
	fr := rep.Remediation
	if exec.calls != 1 || fr == nil || fr.Outcome != remediation.OutcomeFailed || fr.Record == nil || fr.Record.RC != 1 ||
		!strings.Contains(fr.Record.Error, "connection reset") {
		t.Fatalf("calls %d record %+v", exec.calls, fr)
	}
}

func TestHandoffWithoutAControllerIsRefusedAtStart(t *testing.T) {
	r := newRigAtScale(t, adaptiveScale, f2)
	runner := r.runner()
	h, err := remediation.NewHandoff(&hoSource{}, hoEpisode, never)
	if err != nil {
		t.Fatal(err)
	}
	runner.Handoff = h
	_, err = runner.Run(context.Background(), e2(t, f2), episodeharness.RunInput{EpisodeID: "ep-handoff", EpisodeSeed: episodeSeed})
	if err == nil || !strings.Contains(err.Error(), "handoff without a remediation controller") {
		t.Fatalf("err %v", err)
	}
	if r.clock.Now().IsZero() {
		t.Fatal("clock")
	}
}

// blockExec blocks until its context ends, after cancelling the run (STOP or
// SIGTERM arriving while the action is in flight).
type blockExec struct {
	cancel func()
	calls  int
}

func (b *blockExec) Run(ctx context.Context, _ remediation.Action, _, _ string) error {
	b.calls++
	b.cancel()
	<-ctx.Done()

	return ctx.Err()
}

func TestHandoffInterruptedActionFailsTheRunAndCleansUp(t *testing.T) {
	r := newRigAtScale(t, adaptiveScale, f2)
	runner := r.runner()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	exec := &blockExec{cancel: cancel}
	c, _ := remediation.NewController(true, exec)
	h, _ := remediation.NewHandoff(&hoSource{now: r.clock.Now, make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, hoEpisode, never)
	audit := &memAudit{now: r.clock.Now}
	runner.Remediation, runner.Handoff, runner.Audit = c, h, audit
	res, err := runner.Run(ctx, e2(t, f2), episodeharness.RunInput{EpisodeID: "ep-handoff", EpisodeSeed: episodeSeed})
	if err == nil || exec.calls != 1 {
		t.Fatalf("an interrupted action must fail the run: err %v calls %d", err, exec.calls)
	}
	if len(res.Faults) == 1 {
		if fr := res.Faults[0].Remediation; fr == nil || fr.Outcome != remediation.OutcomeFailed || !strings.Contains(fr.Record.Error, "context canceled") {
			t.Fatalf("record %+v", fr)
		}
	}
	// an interrupted intervention never yields an archived episode, and its
	// audit survives: the pre-intervention record and an INTERRUPTED outcome
	if !strings.Contains(fmt.Sprint(res.State), "ABORTED") {
		t.Fatalf("state %s err %v", res.State, err)
	}
	if len(audit.pre) != 1 || len(audit.outcomes) != 1 || !audit.outcomes[0].Interrupted ||
		audit.outcomes[0].Outcome != remediation.OutcomeFailed || audit.outcomes[0].PreSHA256 != strings.Repeat("e", 64) {
		t.Fatalf("audit %+v / %+v", audit.pre, audit.outcomes)
	}
}

// The pre-intervention record is durable before the action: the fault's own
// evidence (applied instant, steps, the closed EFFECT phase), the exact
// action, target and authority; the outcome follows, bound to it.
func TestHandoffSealsThePreInterventionEvidenceBeforeTheAction(t *testing.T) {
	exec := &remExec{}
	rep := runWithHandoff(t, f2, exec, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, never)
	a, calls := lastAudit, exec.all()
	if len(a.pre) != 1 || len(a.outcomes) != 1 || len(calls) != 1 {
		t.Fatalf("pre %d outcomes %d calls %d", len(a.pre), len(a.outcomes), len(calls))
	}
	p, o := a.pre[0], a.outcomes[0]
	if a.preAt[0].After(calls[0].at) || p.Schema != remediation.PreInterventionSchema || p.Action != remediation.ActionRestartWorkload ||
		p.Target != harnessChoiceService(f2) || p.Namespace != "arena-harnesstest" || p.Authority == nil || p.Authority.DecisionID != "dec-0001" ||
		!p.FaultAppliedAt.Equal(rep.AppliedAt.UTC()) || p.EffectStatus != "OBSERVED" || p.RecordedAt.After(calls[0].at) {
		t.Fatalf("pre-intervention %+v (recorded %s, action %s)", p, a.preAt[0], calls[0].at)
	}
	var ev struct {
		Steps  []episodeharness.Step       `json:"steps"`
		Effect *episodeharness.PhaseRecord `json:"effect"`
	}
	if err := json.Unmarshal(p.Evidence, &ev); err != nil || ev.Effect == nil || !ev.Effect.End.Equal(rep.Effect.End) || len(ev.Steps) == 0 {
		t.Fatalf("evidence %s %v", p.Evidence, err)
	}
	for _, s := range ev.Steps {
		if strings.HasPrefix(s.Name, "remediation") {
			t.Fatalf("the pre-intervention evidence holds a remediation step: %+v", s)
		}
	}
	if o.PreSHA256 != strings.Repeat("e", 64) || o.Outcome != remediation.OutcomeSucceeded || o.Interrupted || o.StartedAt.After(calls[0].at) ||
		rep.Remediation.PreInterventionSHA256 != o.PreSHA256 {
		t.Fatalf("outcome %+v", o)
	}
}

// No durable pre-intervention record, no action; a failed action still gets
// its outcome record.
func TestHandoffAuditRefusalsAndFailedOutcomes(t *testing.T) {
	exec := &remExec{}
	rep := runWithHandoffAudit(t, f2, exec, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, never,
		errors.New("audit directory full"))
	if calls := exec.all(); len(calls) != 0 {
		t.Fatalf("acted without a pre-intervention record: %+v", calls)
	}
	if fr := rep.Remediation; fr == nil || fr.Decision.Execute || fr.Decision.Reason != remediation.ReasonHandoffAudit ||
		!strings.Contains(fr.AuditError, "full") || fr.Outcome != remediation.OutcomeNoAction {
		t.Fatalf("record %+v", fr)
	}
	fe := &failExec{}
	runWithHandoff(t, f2, fe, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, never)
	if a := lastAudit; fe.calls != 1 || len(a.outcomes) != 1 || a.outcomes[0].Outcome != remediation.OutcomeFailed ||
		a.outcomes[0].Record == nil || a.outcomes[0].Record.RC != 1 {
		t.Fatalf("failed outcome %+v", a.outcomes)
	}
	// a handoff without an audit is refused at start
	r := newRigAtScale(t, adaptiveScale, f2)
	runner := r.runner()
	c, _ := remediation.NewController(true, &remExec{})
	h, _ := remediation.NewHandoff(&hoSource{}, hoEpisode, never)
	runner.Remediation, runner.Handoff = c, h
	if _, err := runner.Run(context.Background(), e2(t, f2), episodeharness.RunInput{EpisodeID: "ep-handoff", EpisodeSeed: episodeSeed}); err == nil ||
		!strings.Contains(err.Error(), "without an intervention audit") {
		t.Fatalf("err %v", err)
	}
}

// STOP latched while the pre-intervention record is written: nothing runs and
// the audit is completed (NO_ACTION, interrupted). A stalled audit write is
// bounded and refuses the action.
func TestHandoffStopDuringTheAuditWriteAndAStalledAudit(t *testing.T) {
	var mu sync.Mutex
	latched := false
	stopped := func() bool { mu.Lock(); defer mu.Unlock(); return latched }
	exec := &remExec{}
	rep := runWithHandoffAudit(t, f2, exec, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, stopped, nil,
		func() { mu.Lock(); latched = true; mu.Unlock() })
	if calls := exec.all(); len(calls) != 0 {
		t.Fatalf("acted after STOP: %+v", calls)
	}
	a := lastAudit
	if fr := rep.Remediation; fr == nil || fr.Decision.Reason != remediation.ReasonHandoffStop || len(a.pre) != 1 || len(a.outcomes) != 1 ||
		a.outcomes[0].Outcome != remediation.OutcomeNoAction || !a.outcomes[0].Interrupted {
		t.Fatalf("record %+v outcomes %+v", rep.Remediation, a.outcomes)
	}

	defer episodeharness.SetAuditBudgetForTest(20 * time.Millisecond)()
	release := make(chan struct{})
	defer close(release)
	exec = &remExec{}
	rep = runWithHandoffAudit(t, f2, exec, &hoSource{make: hoRequest(remediation.ActionRestartWorkload, harnessChoiceService(f2))}, never, nil,
		func() { <-release })
	if calls := exec.all(); len(calls) != 0 || rep.Remediation.Decision.Reason != remediation.ReasonHandoffAudit ||
		!strings.Contains(rep.Remediation.AuditError, "did not complete") {
		t.Fatalf("stalled audit: calls %+v record %+v", calls, rep.Remediation)
	}
}
