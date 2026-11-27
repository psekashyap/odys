package episodeharness_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// The handoff in a compound episode (C14 DC-1: A = F-SERVICE-LATENCY on
// svc-cart, B = F-POD-CRASH on svc-orders, overlapping). The gate serializes
// only recovery arbitration: with remediation and the handoff on, and A's
// catalogue action approved and executed, every predeclared instant of the
// compound (each member's application offset, A's planned non-adaptive
// effect interval, the A/B overlap, the four sealed q01c read windows) is the
// one the same episode has without remediation, and B (platform_self_heal)
// never reaches the gate.
//
// Both arms run on the deterministic stepped clock (harnesstest.NewSteppedClock):
// virtual time moves only when every harness goroutine is blocked, so each
// predeclared instant is reached exactly and the two arms are compared for
// equality. On the 250x scaled clock a scheduler delay of 10 ms of real time
// shifted an instant by 2.5 virtual seconds, which made the comparison depend
// on host load rather than on the handoff. A forced step (a goroutine that
// stayed runnable for SteppedForceAfter) would make a run real-time dependent
// again, so each arm asserts that none occurred.
// steppedDC1Rig is newRig(t, f1, f2) on a stepped clock, with the dependent
// world of the DC-1 compound.
func steppedDC1Rig(t *testing.T) *rig {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	env := harnesstest.NewEnvironment(clock)
	world := harnesstest.DependentWorld()
	env.World = &world
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		if d.ID == f1 || d.ID == f2 {
			d.Qualification = fault.Qualified
		}
		if err := reg.Register(d, r.New(aenv)); err != nil {
			t.Fatal(err)
		}
	}
	if err := actuator.RegisterUnverified(reg, aenv); err != nil {
		t.Fatal(err)
	}

	return newRigWith(t, clock, env, reg)
}

// noForcedSteps fails the test when the arm's stepped clock advanced without
// quiescence, then stops the clock.
func noForcedSteps(t *testing.T, r *rig, arm string) {
	t.Helper()
	if forced := r.clock.ForcedSteps(); forced != 0 {
		t.Fatalf("%s: stepped clock forced %d step(s); the run is not deterministic: %v", arm, forced, r.clock.ForcedDetail())
	}
	r.clock.Stop()
}

func TestHandoffKeepsTheCompoundScheduleAndOverlap(t *testing.T) {
	plain := func() episodeharness.Result {
		r := steppedDC1Rig(t)
		run := r.runner()
		run.Drain = (&drainRecorder{}).check
		run.Env = counterEnv{Environment: r.env, res: &counterResolver{Resolver: r.env.Resolver()}}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		sc := dc1Scenario(t)
		res, err := run.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-c14-dc1-runner-0001", EpisodeSeed: episodeSeed})
		noForcedSteps(t, r, "without the handoff")
		archived(t, r, sc, res, err)

		return res
	}()

	r := steppedDC1Rig(t)
	run := r.runner()
	run.Drain = (&drainRecorder{}).check
	run.Env = counterEnv{Environment: r.env, res: &counterResolver{Resolver: r.env.Resolver()}}
	exec := &remExec{now: r.clock.Now}
	c, err := remediation.NewController(true, exec)
	if err != nil {
		t.Fatal(err)
	}
	const ep = "ep-c14-dc1-handoff-0001"
	src := &hoSource{now: r.clock.Now, make: func(now time.Time) []remediation.HandoffRequest {
		return []remediation.HandoffRequest{{
			Schema: remediation.HandoffSchema, EpisodeID: ep, DecisionID: "dec-a", VerdictSHA256: strings.Repeat("a", 64),
			GrantSHA256: strings.Repeat("b", 64), Action: remediation.ActionRestartWorkload, Target: "svc-cart",
			IssuedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Minute),
		}}
	}}
	h, err := remediation.NewHandoff(src, ep, never)
	if err != nil {
		t.Fatal(err)
	}
	run.Remediation, run.Handoff, run.Audit = c, h, &memAudit{now: r.clock.Now}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sc := dc1Scenario(t)
	res, err := run.Run(ctx, sc, episodeharness.RunInput{EpisodeID: ep, EpisodeSeed: episodeSeed})
	noForcedSteps(t, r, "with the handoff")
	archived(t, r, sc, res, err)

	// exactly A's action ran, once, at A's remediation point
	calls := exec.all()
	if len(calls) != 1 || calls[0].deploy != "svc-cart" || calls[0].action != remediation.ActionRestartWorkload {
		t.Fatalf("calls %+v", calls)
	}
	var repA, repB episodeharness.FaultReport
	for _, f := range res.Faults {
		switch f.FaultID {
		case f2:
			repA = f
		case f1:
			repB = f
		}
	}
	if repA.Remediation == nil || repA.Remediation.Decision.Reason != remediation.ReasonHandoffApproved ||
		calls[0].at.Before(repA.Effect.End) || repA.RecoveryRequestedAt.Before(calls[0].at) {
		t.Fatalf("A remediation %+v at %s (effect end %s, recovery request %s)", repA.Remediation, calls[0].at, repA.Effect.End, repA.RecoveryRequestedAt)
	}
	if repB.Remediation != nil && repB.Remediation.Handoff != nil {
		t.Fatalf("B (platform self-heal) reached the gate: %+v", repB.Remediation)
	}

	// the predeclared schedule is the plain run's, exactly (offsets relative
	// to the aligned observation start; the stepped clock has no jitter)
	near := func(what string, a, b time.Duration) {
		t.Helper()
		if a != b {
			t.Errorf("%s: %s with the handoff, %s without", what, a, b)
		}
	}
	rel := func(res episodeharness.Result, at time.Time) time.Duration {
		return at.Sub(res.Phases.Observation.Start)
	}
	for i := range plain.Phases.Faults {
		p, q := plain.Phases.Faults[i], res.Phases.Faults[i]
		if p.FaultID != q.FaultID || p.Effect == nil || q.Effect == nil {
			t.Fatalf("phases %+v / %+v", plain.Phases.Faults, res.Phases.Faults)
		}
		near(p.FaultID+" applied", rel(res, q.AppliedAt), rel(plain, p.AppliedAt))
		near(p.FaultID+" effect start", rel(res, q.Effect.Start), rel(plain, p.Effect.Start))
		if p.FaultID == f2 { // A keeps its planned (non-adaptive) interval to its deadline
			near("A effect end", rel(res, q.Effect.End), rel(plain, p.Effect.End))
			if q.Effect.StopReason == episodeharness.StopEffectEstablished || q.Effect.Samples != 0 {
				t.Errorf("A's effect phase became adaptive: %+v", q.Effect)
			}
		}
	}
	a, b := res.Phases.Faults[0], res.Phases.Faults[1]
	if !b.AppliedAt.After(a.AppliedAt) || !b.AppliedAt.Before(a.ClearedAt) {
		t.Fatalf("overlap lost: A [%s, %s) B applied %s", a.AppliedAt, a.ClearedAt, b.AppliedAt)
	}
	pc, qc := plain.Phases.Compound, res.Phases.Compound
	if pc == nil || qc == nil || len(pc.Windows) != len(qc.Windows) {
		t.Fatalf("compound records %+v / %+v", pc, qc)
	}
	for i := range pc.Windows {
		if qc.Windows[i].Name != pc.Windows[i].Name || qc.Windows[i].Reason != "" {
			t.Fatalf("window %d %+v / %+v", i, qc.Windows[i], pc.Windows[i])
		}
		near(pc.Windows[i].Name+" start", rel(res, qc.Windows[i].Start), rel(plain, pc.Windows[i].Start))
		if pc.Windows[i].Name != episodeharness.WindowOverlap && pc.Windows[i].Name != episodeharness.WindowPost {
			near(pc.Windows[i].Name+" end", rel(res, qc.Windows[i].End), rel(plain, pc.Windows[i].End))
		}
	}
	if res.Verdict.Validity != episode.Valid {
		t.Fatalf("verdict %+v", res.Verdict)
	}
}
