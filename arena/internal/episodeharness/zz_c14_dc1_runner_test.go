package episodeharness_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// C14-COMPOUND DC-1 through the real runner and fault controller over the
// fake world in the DOWN1 topology (svc-front -> svc-cart -> svc-orders):
// A = F-SERVICE-LATENCY on svc-cart (X), B = F-POD-CRASH on svc-orders (Y).

func dc1Scenario(t *testing.T) episodeharness.Scenario {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewDC1Factory(harnesstest.Choice(f2), harnesstest.Choice(f1), plan)
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

// drainRecorder is the namespace drain probe: always drained, recording
// every call.
type drainRecorder struct {
	mu  sync.Mutex
	at  []time.Time
	err error
}

func (d *drainRecorder) check(_ context.Context, _, _, now time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.at = append(d.at, now)

	return d.err == nil, d.err
}

// counterResolver adds the call-slot counter to the fake resolver.
type counterResolver struct {
	provider.Resolver
	mu    sync.Mutex
	calls int
}

func (c *counterResolver) ObserveCallSlots(_ context.Context, via provider.Ref, slots []provider.CallSlotRef, from, to time.Time) ([]provider.CallSlotCount, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if via != harnesstest.RefOrdersPods || !to.After(from) {
		return nil, errors.New("bad read")
	}
	out := make([]provider.CallSlotCount, 0, len(slots))
	for _, s := range slots {
		out = append(out, provider.CallSlotCount{Service: s.Service, Slot: s.Slot, Exercised: int64(to.Sub(from) / time.Second), Failed: 1})
	}

	return out, nil
}

type counterEnv struct {
	*harnesstest.Environment
	res *counterResolver
}

func (e counterEnv) Resolver() provider.Resolver { return e.res }

func runDC1(t *testing.T, world episodeharness.World, withCounter bool, drain *drainRecorder) (*rig, episodeharness.Result, error) {
	t.Helper()
	r := newRig(t, f1, f2)
	r.env.World = &world
	run := r.runner()
	if drain != nil {
		run.Drain = drain.check
	}
	if withCounter {
		run.Env = counterEnv{Environment: r.env, res: &counterResolver{Resolver: r.env.Resolver()}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := run.Run(ctx, dc1Scenario(t), episodeharness.RunInput{EpisodeID: "ep-c14-dc1-runner-0001", EpisodeSeed: episodeSeed})

	return r, res, err
}

// P: the DC-1 episode archives VALID with both members RECOVERED; the proof
// is recorded before deploy; B (F01) runs the C13 adaptive EFFECT phase and
// the DEF-033 anchor while A keeps its planned interval; B's drain is
// deferred while A is active; both members carry sealed per-window reads.
func TestC14DC1RunSealsTheCompoundEvidence(t *testing.T) {
	drain := &drainRecorder{}
	r, res, err := runDC1(t, harnesstest.DependentWorld(), true, drain)
	sc := dc1Scenario(t)
	archived(t, r, sc, res, err)
	if res.OnsetShift != episodeharness.CompoundOnsetShift || res.Verdict.Validity != episode.Valid {
		t.Fatalf("shift %s verdict %+v", res.OnsetShift, res.Verdict)
	}
	c := res.Phases.Compound
	if c == nil || c.Proof.CallerX != "svc-cart" || c.Proof.CalleeY != "svc-orders" || c.DrainRule != episodeharness.CompoundDrainRule ||
		c.MemberRule != episodeharness.CompoundMemberRule || c.OnsetShiftNS != int64(time.Minute) {
		t.Fatalf("compound record %+v", c)
	}
	if len(res.Phases.Faults) != 2 || res.Phases.Faults[0].FaultID != f2 || res.Phases.Faults[1].FaultID != f1 {
		t.Fatalf("phases %+v", res.Phases.Faults)
	}
	a, b := res.Phases.Faults[0], res.Phases.Faults[1]
	// A keeps its planned interval: one observation over [applied, deadline).
	if a.Effect == nil || (a.Effect.StopReason != episodeharness.StopPhaseTimeout && a.Effect.StopReason != episodeharness.StopTargetCleared) ||
		a.Effect.Samples != 0 || a.RecoveryAnchor != "" {
		t.Fatalf("A effect %+v anchor %q", a.Effect, a.RecoveryAnchor)
	}
	// B: the C13 single-family F01 path.
	if b.Effect == nil || b.Effect.StopReason != episodeharness.StopEffectEstablished {
		t.Fatalf("B effect %+v", b.Effect)
	}
	if b.Recovery == nil || b.Recovery.StopReason != episodeharness.StopRecoveryEstablished || b.Recovery.Criterion != string(episode.RecoveryRecovered) {
		t.Fatalf("B recovery %+v", b.Recovery)
	}
	for _, rep := range res.Faults {
		if rep.Outcome.Effect != episode.EffectObserved || rep.Outcome.Recovery != episode.RecoveryRecovered {
			t.Fatalf("%s outcome %+v", rep.FaultID, rep.Outcome)
		}
	}
	// B applied inside A's active interval (the overlap), after A.
	if !b.AppliedAt.After(a.AppliedAt) || !b.AppliedAt.Before(a.ClearedAt) {
		t.Fatalf("no overlap: A [%s, %s) B applied %s", a.AppliedAt, a.ClearedAt, b.AppliedAt)
	}
	// O2: B's recovery criterion held while A was not removed, so its drain
	// was deferred, naming A; afterwards the probe was asked and held.
	deferred, probed := 0, 0
	for _, d := range b.DrainChecks {
		if d.Deferred {
			deferred++
			// Deferred only while A's journal was not yet REMOVED: before A's
			// recovery phase could even close.
			if d.OtherFault != f2 || a.Recovery == nil || !d.At.Before(a.Recovery.End) {
				t.Errorf("deferral %+v (A recovery %+v)", d, a.Recovery)
			}
		} else {
			probed++
		}
	}
	if deferred == 0 || probed == 0 {
		t.Fatalf("B drain checks %+v", b.DrainChecks)
	}
	if b.Recovery.End.Before(a.ClearedAt) {
		t.Fatalf("B recovery closed at %s before A's removal %s", b.Recovery.End, a.ClearedAt)
	}
	// The four q01c read windows on sealed instants.
	names := []string{episodeharness.WindowAOnly, episodeharness.WindowBEffect, episodeharness.WindowOverlap, episodeharness.WindowPost}
	if len(c.Windows) != len(names) {
		t.Fatalf("windows %+v", c.Windows)
	}
	for i, w := range c.Windows {
		if w.Name != names[i] || w.Reason != "" || !w.End.After(w.Start) {
			t.Fatalf("window %d %+v", i, w)
		}
	}
	aOnly, bEff, ovl, post := c.Windows[0], c.Windows[1], c.Windows[2], c.Windows[3]
	last := a.ClearedAt
	if b.ClearedAt.After(last) {
		last = b.ClearedAt
	}
	if !aOnly.Start.Equal(a.AppliedAt.UTC()) || !aOnly.End.Equal(b.AppliedAt.UTC()) || !bEff.Start.Equal(b.AppliedAt.UTC()) ||
		bEff.End.Sub(bEff.Start) != episodeharness.DC1BEffectRead || !ovl.End.Equal(a.ClearedAt.UTC()) ||
		!post.Start.Equal(last.Add(episodeharness.DC1PostReadOffset).UTC()) || !post.End.Equal(res.Phases.Observation.End.UTC()) {
		t.Fatalf("windows not on sealed instants: %+v (A %s-%s, B %s-%s)", c.Windows, a.AppliedAt, a.ClearedAt, b.AppliedAt, b.ClearedAt)
	}
	// Both journals carry the compound grace (recovery_deadline - deadline
	// = 300 s), member B's included.
	for _, rep := range res.Faults {
		if g := rep.Journal.RecoveryDeadline.Sub(rep.Journal.Deadline); g != 5*time.Minute {
			t.Fatalf("%s journal grace %s", rep.FaultID, g)
		}
	}
	// One read per member per window, each natural with exercised_ops, the
	// member's affected signal and mutation_present.
	for _, x := range []struct {
		fp     episodeharness.FaultPhases
		signal string
	}{{a, "delayed_ops"}, {b, "crashed_path_ops"}} {
		if len(x.fp.CompoundReads) != len(names) {
			t.Fatalf("%s reads %+v", x.fp.FaultID, x.fp.CompoundReads)
		}
		for i, rd := range x.fp.CompoundReads {
			_, e1 := rd.Observations["exercised_ops"]
			_, e2 := rd.Observations[x.signal]
			mp, e3 := rd.Observations["mutation_present"]
			if rd.Window != names[i] || rd.Reason != "" || !rd.NaturalEvidence || !e1 || !e2 || !e3 || mp != 0 ||
				!rd.Start.Equal(c.Windows[i].Start) || !rd.End.Equal(c.Windows[i].End) {
				t.Fatalf("%s read %d %+v", x.fp.FaultID, i, rd)
			}
		}
	}
	// A's own effect is in A_ONLY; A is recovered in POST.
	if rd := a.CompoundReads[0]; rd.EffectOutcome != string(episode.EffectObserved) {
		t.Fatalf("A_ONLY read %+v", rd)
	}
	if rd := a.CompoundReads[3]; rd.RecoveryOutcome != string(episode.RecoveryRecovered) {
		t.Fatalf("A POST read %+v", rd)
	}
	// Edge reads at every observation point, every window.
	if len(res.Phases.CompoundEdges) != len(names) {
		t.Fatalf("edge reads %+v", res.Phases.CompoundEdges)
	}
	for i, er := range res.Phases.CompoundEdges {
		if er.Window != names[i] || er.Reason != "" || len(er.Counts) != 2 || er.Counts[0].Service != "svc-front" || er.Counts[1].Service != "svc-cart" {
			t.Fatalf("edge read %+v", er)
		}
	}
	// Label side only: nothing compound reaches the BrainView.
	brain, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := brainview.Marshal(brain.BrainView())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"compound", "drain_checks", "DC-1", "S-DEPENDENT", "caller_x", "edge_slots", "OVERLAP", "causal"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("BrainView carries %q", forbidden)
		}
	}
	_ = drain
}

// Fail closed: without a call-slot reader the edge reads are recorded
// READER_UNAVAILABLE (never zero counts) and the episode is unchanged.
func TestC14DC1EdgeReadsFailClosedWithoutAReader(t *testing.T) {
	r, res, err := runDC1(t, harnesstest.DependentWorld(), false, &drainRecorder{})
	archived(t, r, dc1Scenario(t), res, err)
	for _, er := range res.Phases.CompoundEdges {
		if er.Reason != episodeharness.CompoundReaderUnavailable || er.Counts != nil {
			t.Fatalf("edge read %+v", er)
		}
	}
}

// N: a world whose graph does not prove DOWN1 (the default fake world: X and
// Y are siblings under the front door) is refused before deploy; nothing is
// deployed, injected or journaled.
func TestC14DC1UnprovenPairIsRefusedBeforeDeploy(t *testing.T) {
	r, res, err := runDC1(t, harnesstest.FakeWorld(), false, nil)
	if !errors.Is(err, episodeharness.ErrDependenceUnproven) {
		t.Fatalf("run: %v", err)
	}
	for _, s := range r.env.Calls() {
		if s == harnesstest.StageDeploy {
			t.Fatal("deployed an unproven compound")
		}
	}
	if len(r.journalRecords()) != 0 || res.Finalized() {
		t.Fatal("an unproven compound mutated or archived something")
	}
}

// Adversarial (O2): an unreadable other-member journal, or a probe error,
// keeps B's drain uncredited until its hard timeout: RECOVERY_NOT_OBSERVED
// for the member whose drain never held, never a fail-open RECOVERED.
func TestC14DC1DrainErrorNeverCreditsRecovery(t *testing.T) {
	drain := &drainRecorder{err: errors.New("prometheus unreachable")}
	r, res, err := runDC1(t, harnesstest.DependentWorld(), false, drain)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	_ = r
	for _, rep := range res.Faults {
		if rep.Outcome.Recovery == episode.RecoveryRecovered {
			t.Fatalf("%s recovered without a drained world", rep.FaultID)
		}
	}
	for _, fp := range res.Phases.Faults {
		for _, d := range fp.DrainChecks {
			if !d.Deferred && (!d.Error || d.Drained) {
				t.Fatalf("%s drain check %+v", fp.FaultID, d)
			}
		}
	}
}

// Non-retroactivity: a version-4 E4 and E3 run record no compound field.
func TestC14DC1NothingCompoundOutsideVersion6(t *testing.T) {
	r := newRig(t, f1, f2)
	res, err := r.run(e4(t, f2, f1), "ep-c14-dc1-e4-v4-0001")
	if err != nil {
		t.Fatalf("E4: %v", err)
	}
	if res.Phases.Compound != nil {
		t.Fatal("v4 E4 carries a compound record")
	}
	for _, fp := range res.Phases.Faults {
		if fp.DrainChecks != nil || fp.CompoundReads != nil {
			t.Fatalf("v4 E4 %s carries compound fields", fp.FaultID)
		}
		if fp.Effect != nil && fp.Effect.StopReason == episodeharness.StopEffectEstablished {
			t.Fatalf("v4 overlapping member %s became adaptive", fp.FaultID)
		}
	}
	_ = fault.ControllerReconcile
}

// P (F01 member semantics): with the sealed DEF-033 E3 crash timeline
// replayed for member B, B gets exactly the C13 single-family F01 path:
// the effect is established on the unchanged adaptive criterion, the
// workload clearance falls inside it, recovery is anchored at EFFECT_END,
// the controller journals RECOVERY_NOT_OBSERVED over [clearance, now) and
// the C13 anchored confirmation makes the scientific outcome RECOVERED.
func TestC14DC1F01MemberGetsTheC13AnchoredPath(t *testing.T) {
	tl := harnesstest.E3PodCrashTimeline()
	clock := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clock)
	world := harnesstest.DependentWorld()
	env.World = &world
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, reg1 := range actuator.Registrations() {
		d := reg1.Descriptor()
		a := reg1.New(aenv)
		switch d.ID {
		case f1:
			d.Qualification = fault.Qualified
			a = &harnesstest.PodCrashReplay{Inner: a.(harnesstest.Inner), Timeline: tl, Now: clock.Now}
		case f2:
			d.Qualification = fault.Qualified
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}
	r := newRigWith(t, clock, env, reg)
	run := r.runner()
	run.Drain = (&drainRecorder{}).check
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sc := dc1Scenario(t)
	res, err := run.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-c14-dc1-def033-0001", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	b := res.Phases.Faults[1]
	if b.FaultID != f1 || b.Effect.StopReason != episodeharness.StopEffectEstablished || b.RecoveryAnchor != episodeharness.RecoveryAnchorEffectEnd ||
		b.RecoveryMode != fault.ControllerReconcile {
		t.Fatalf("B phases %+v", b)
	}
	if !b.ClearedAt.After(b.AppliedAt) || !b.ClearedAt.Before(b.Effect.End) || !b.Recovery.Start.Equal(b.Effect.End) {
		t.Fatalf("B instants applied %s cleared %s effect %+v recovery %+v", b.AppliedAt, b.ClearedAt, b.Effect, b.Recovery)
	}
	if b.RecoveryConfirmation == nil || !b.RecoveryConfirmation.Confirmed || b.RecoveryConfirmation.Attribution == nil {
		t.Fatalf("B confirmation %+v", b.RecoveryConfirmation)
	}
	rep := res.Faults[1]
	if rep.Journal.Recovery != episode.RecoveryNotObserved || rep.Outcome.Recovery != episode.RecoveryRecovered || rep.Outcome.Effect != episode.EffectObserved {
		t.Fatalf("B journal %s outcome %+v", rep.Journal.Recovery, rep.Outcome)
	}
	// The member's per-window reads carry the crashed-path counters.
	found := false
	for _, rd := range b.CompoundReads {
		if rd.Window == episodeharness.WindowBEffect {
			found = rd.Observations["crashed_path_ops"] > 0
		}
	}
	if !found {
		t.Fatalf("no crashed_path_ops in B's B_EFFECT read: %+v", b.CompoundReads)
	}
}

// m6 (C14 integration, independent contract review): through the real
// runner, member A's EFFECT phase in DC-1 is NOT adaptive (runner.go
// overlapsAnother: a fault whose planned interval overlaps another's keeps
// it) -- it is one observation over its planned interval, never closed
// early at EFFECT_ESTABLISHED -- so A's and B's harness effect phases
// intersect by at least q01c's timing.min_effect_seconds (20 s, the signed
// v3 value) and Q01C-OVERLAP's phase clause is satisfiable. Under the C13
// single-family semantics a sealed F02 phase closes after 75 s (lr-case-p22
// and lr-case-p24), before B is applied at +120 s: q01c's
// TestQ01CAdaptiveMemberAFailsOverlap shows that such a phase FAILs H-OVL.
func TestC14DC1MemberAEffectIsNonAdaptiveAndOverlapsB(t *testing.T) {
	r, res, err := runDC1(t, harnesstest.DependentWorld(), true, &drainRecorder{})
	archived(t, r, dc1Scenario(t), res, err)
	a, b := res.Phases.Faults[0], res.Phases.Faults[1]
	if a.FaultID != f2 || b.FaultID != f1 || a.Effect == nil || b.Effect == nil {
		t.Fatalf("phases %+v", res.Phases.Faults)
	}
	if a.Effect.StopReason == episodeharness.StopEffectEstablished || a.Effect.Samples != 0 {
		t.Fatalf("member A's effect phase is adaptive: %+v", a.Effect)
	}
	if a.Effect.End.Before(b.AppliedAt) || !a.ClearedAt.After(b.AppliedAt) {
		t.Fatalf("A's effect phase [%s, %s] ends before B is applied at %s", a.Effect.Start, a.Effect.End, b.AppliedAt)
	}
	end := a.Effect.End
	if b.Effect.End.Before(end) {
		end = b.Effect.End
	}
	start := a.Effect.Start
	if b.Effect.Start.After(start) {
		start = b.Effect.Start
	}
	if ov := end.Sub(start); ov < 20*time.Second {
		t.Fatalf("A's and B's harness effect phases intersect %s (< 20 s, q01c timing.min_effect_seconds)", ov)
	}
	// Member B (and only B) keeps the C13 adaptive EFFECT phase.
	if b.Effect.StopReason != episodeharness.StopEffectEstablished {
		t.Fatalf("member B's effect phase %+v is not the C13 adaptive one", b.Effect)
	}
}
