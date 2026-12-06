package episodeharness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

const episodeSeed = 820000002

var (
	f1 = actuator.ActuatorPodCrash
	f2 = actuator.ActuatorServiceLatency
	f3 = actuator.ActuatorErrorRate
	f4 = actuator.ActuatorPostgresLock
	f5 = actuator.ActuatorRedisLatency
	f6 = actuator.ActuatorBadDeploy

	allF       = []string{f1, f2, f3, f4, f5, f6}
	unverified = []string{actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown, actuator.ActuatorMinIOLatency}
	fullPath   = []episode.FaultState{episode.FaultPlanned, episode.FaultPrepared, episode.FaultActive,
		episode.FaultRecoveryRequested, episode.FaultRemoved, episode.FaultRecoveryVerified}
)

type rig struct {
	t           *testing.T
	clock       *harnesstest.ScaledClock
	env         *harnesstest.Environment
	reg         *fault.Registry
	journal     *controlstate.FSStore
	journalRoot string
	store       *episodestore.LocalStore
	storeRoot   string
	// phases, when set, is the run's adaptive-phase policy.
	phases episodeharness.PhasePolicy
}

// newRig registers F1-F6 (CONTRACT_VERIFIED) and the three unverified
// actuators exactly as production does, except that the listed IDs are
// registered QUALIFIED: test-only qualification, as the frozen registry
// tests do. Nothing in the harness can do this. The rig runs on the stepped
// clock (steppedClock), so its runs take the real time their work takes.
func newRig(t *testing.T, qualified ...string) *rig {
	t.Helper()

	return newSteppedRig(t, qualified...)
}

// newSteppedRig is newRig on the discrete-event stepped clock (steppedClock).
func newSteppedRig(t *testing.T, qualified ...string) *rig {
	t.Helper()

	return newRigOn(t, steppedClock(t), qualified...)
}

// steppedClock is a harnesstest.NewSteppedClock for one test: virtual time
// moves only once every harness goroutine is blocked, so a run takes the real
// time its work takes instead of window/scale (an 18 s run at x50 takes well
// under a second), and no real-time stall can move a phase instant. The test
// fails if the clock ever had to advance without quiescence (the run would
// then not be deterministic).
func steppedClock(t *testing.T) *harnesstest.ScaledClock {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(func() {
		forced, steps, detail := clock.ForcedSteps(), clock.Steps(), clock.ForcedDetail()
		clock.Stop()
		if forced != 0 {
			t.Errorf("STEPPED_CLOCK_FORCED: %d of %d steps advanced without quiescence; busy:\n%s", forced, steps, strings.Join(detail, "\n---\n"))
		}
	})

	return clock
}

func newRigOn(t *testing.T, clock *harnesstest.ScaledClock, qualified ...string) *rig {
	t.Helper()
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	q := map[string]bool{}
	for _, id := range qualified {
		q[id] = true
	}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		if q[d.ID] {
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

func newRigWith(t *testing.T, clock *harnesstest.ScaledClock, env *harnesstest.Environment, reg *fault.Registry) *rig {
	t.Helper()
	jr, sr := t.TempDir(), t.TempDir()
	journal, err := controlstate.NewFSStore(jr, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := episodestore.NewLocalStore(sr, nil)
	if err != nil {
		t.Fatal(err)
	}

	return &rig{t: t, clock: clock, env: env, reg: reg, journal: journal, journalRoot: jr, store: store, storeRoot: sr}
}

func (r *rig) runner() episodeharness.Runner {
	return episodeharness.Runner{Registry: r.reg, Journal: r.journal, Store: r.store, Env: r.env, Clock: r.clock, Phases: r.phases}
}

func (r *rig) run(sc episodeharness.Scenario, episodeID string) (episodeharness.Result, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	return r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: episodeID, EpisodeSeed: episodeSeed})
}

// cancelAt is a context that the rig's clock cancels once virtual time
// reaches d after the clock's start (a run cancelled at a virtual instant,
// whatever real time the harness takes to get there).
func (r *rig) cancelAt(d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = r.clock.SleepUntil(ctx, harnesstest.Base.Add(d))
		cancel()
	}()

	return ctx, cancel
}

func (r *rig) journalRecords() []controlstate.Record {
	r.t.Helper()
	recs, err := controlstate.ReadFSJournal(context.Background(), r.journalRoot, nil)
	if err != nil {
		r.t.Fatal(err)
	}

	return recs
}

func (r *rig) episodeDirs() []string {
	r.t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.storeRoot, "episodes"))
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}

	return out
}

func mustScenario(t *testing.T, sc episodeharness.Scenario, err error) episodeharness.Scenario {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

func e1(t *testing.T) episodeharness.Scenario {
	sc, err := episodeharness.NewE1()

	return mustScenario(t, sc, err)
}

func e2(t *testing.T, id string) episodeharness.Scenario {
	sc, err := episodeharness.NewE2(harnesstest.Choice(id))

	return mustScenario(t, sc, err)
}

func e3(t *testing.T, a, b string) episodeharness.Scenario {
	sc, err := episodeharness.NewE3(harnesstest.Choice(a), harnesstest.Choice(b))

	return mustScenario(t, sc, err)
}

func e4(t *testing.T, cause, effect string) episodeharness.Scenario {
	sc, err := episodeharness.NewE4(harnesstest.Choice(cause), harnesstest.Choice(effect))

	return mustScenario(t, sc, err)
}

func e5(t *testing.T, id string) episodeharness.Scenario {
	sc, err := episodeharness.NewE5(harnesstest.Choice(id))

	return mustScenario(t, sc, err)
}

// archived asserts the run reached a verified, finalized archive that
// meets the scenario's expectation.
func archived(t *testing.T, r *rig, sc episodeharness.Scenario, res episodeharness.Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("run %s: %v (state %s, faults %+v)", sc.ID, err, res.State, res.Faults)
	}
	if res.State != episode.EpisodeArchived || !res.Finalized() {
		t.Fatalf("run %s: state %s finalized=%v verdict %+v", sc.ID, res.State, res.Finalized(), res.Verdict)
	}
	if err := episodeharness.Verify(r.store, sc, res); err != nil {
		t.Fatalf("verify %s: %v", sc.ID, err)
	}
}

func steps(rep episodeharness.FaultReport) []string {
	var out []string
	for _, s := range rep.Steps {
		out = append(out, s.Name)
	}

	return out
}

var stepOrder = []string{actuator.StepPrepare, actuator.StepInject, actuator.StepObserveActuation,
	actuator.StepObserveEffect, actuator.StepRecover, actuator.StepVerifyRecovery}

// fullyRecovered asserts one fault traversed the frozen per-fault path with
// the contract steps in order and RECOVERED.
func fullyRecovered(t *testing.T, rep episodeharness.FaultReport, want episode.RecoveryOutcome) {
	t.Helper()
	if !reflect.DeepEqual(rep.Lifecycle, fullPath) {
		t.Errorf("%s lifecycle %v, want %v", rep.FaultID, rep.Lifecycle, fullPath)
	}
	if !reflect.DeepEqual(steps(rep), stepOrder) {
		t.Errorf("%s steps %v, want %v", rep.FaultID, steps(rep), stepOrder)
	}
	o := rep.Outcome
	if o.Actuation != episode.ActuationApplied || o.Effect != episode.EffectObserved || o.Recovery != want {
		t.Errorf("%s outcome %+v, want APPLIED/OBSERVED/%s", rep.FaultID, o, want)
	}
	if rep.Journal.State != episode.FaultRecoveryVerified || rep.Journal.Recovery != want {
		t.Errorf("%s journal %s/%s", rep.FaultID, rep.Journal.State, rep.Journal.Recovery)
	}
	if rep.AppliedAt.IsZero() || rep.RemovedAt.IsZero() || !rep.RemovedAt.After(rep.AppliedAt) {
		t.Errorf("%s applied %v removed %v", rep.FaultID, rep.AppliedAt, rep.RemovedAt)
	}
	// VerifyRecovery asked about [removed, verified): that window must be
	// the full recovery observation, not the instant of removal.
	// Adaptive recovery: verification is never asked before the policy's
	// minimum recovery evidence, and the phase says why it closed.
	if got := rep.Journal.LastProgressAt.Sub(rep.RemovedAt); got < episodeharness.DefaultPhasePolicy.RecoveryMinEvidence {
		t.Errorf("%s recovery verified %v after removal, want >= %v", rep.FaultID, got, episodeharness.DefaultPhasePolicy.RecoveryMinEvidence)
	}
	if rep.Recovery == nil || rep.Recovery.StopReason == "" || !rep.Recovery.Start.Equal(rep.RemovedAt) {
		t.Errorf("%s recovery phase %+v, want a record starting at removal with a stop reason", rep.FaultID, rep.Recovery)
	}
	for _, s := range rep.Steps {
		if s.Evidence != nil {
			if err := s.Evidence.Validate(); err != nil {
				t.Errorf("%s step %s evidence: %v", rep.FaultID, s.Name, err)
			}
		}
	}
}

func TestE1HealthyEpisodeArchivesWithZeroFaults(t *testing.T) {
	// No actuator is QUALIFIED: a healthy episode needs none.
	r := newRig(t)
	sc := e1(t)
	res, err := r.run(sc, "ep-0e1a")
	archived(t, r, sc, res, err)

	if len(res.Faults) != 0 || len(sc.Plan.Faults) != 0 {
		t.Fatalf("healthy episode has %d fault lifecycle(s)", len(res.Faults))
	}
	if !reflect.DeepEqual(res.History, episode.EpisodePath()) {
		t.Fatalf("history %v", res.History)
	}
	if res.Verdict.Validity != episode.Valid || len(res.Verdict.Findings) != 0 {
		t.Fatalf("verdict %+v", res.Verdict)
	}
	if recs := r.journalRecords(); len(recs) != 0 {
		t.Fatalf("healthy episode journaled %d record(s)", len(recs))
	}
	for _, ref := range []provider.Ref{harnesstest.RefOrdersDB, harnesstest.RefCartCache, harnesstest.RefOrdersPods,
		harnesstest.RefFrontPods, harnesstest.RefCartControl, harnesstest.RefFrontControl} {
		if c := r.env.Provider.Counters(ref); c.ApplyCalls != 0 {
			t.Fatalf("healthy episode touched %s: %+v", ref, c)
		}
	}
	want := []harnesstest.Stage{harnesstest.StageMaterialize, harnesstest.StageDeploy, harnesstest.StageWarm,
		harnesstest.StageBaseline, harnesstest.StageTraffic, harnesstest.StageCollect}
	if got := r.env.Calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("environment stages %v, want %v (cleanup is not part of the episode)", got, want)
	}

	ev, err := r.store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	truth := ev.Truth().Truth()
	if truth.Arm != episode.ArmHealthy || truth.Variant != episode.VariantSteady || len(truth.Faults) != 0 {
		t.Fatalf("truth %+v", truth)
	}
	if _, err := r.store.OpenBrain(res.EpisodeID); err != nil {
		t.Fatal(err)
	}
}

func TestE2SingleFaultEveryProvisionalActuator(t *testing.T) {
	for _, id := range allF {
		id := id
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, id)
			sc := e2(t, id)
			res, err := r.run(sc, "ep-0e2-"+strings.ToLower(strings.TrimPrefix(id, "F-")))
			archived(t, r, sc, res, err)

			if len(res.Faults) != 1 || res.Faults[0].FaultID != id {
				t.Fatalf("faults %+v", res.Faults)
			}
			rep := res.Faults[0]
			fullyRecovered(t, rep, episode.RecoveryRecovered)
			def := definition(t, id)
			if rep.RecoveryMode != def.RecoveryMode || rep.Journal.RecoveryMode != def.RecoveryMode {
				t.Fatalf("recovery mode %s / journal %s, declared %s", rep.RecoveryMode, rep.Journal.RecoveryMode, def.RecoveryMode)
			}
			recs := r.journalRecords()
			if len(recs) != 1 || recs[0].FaultID != id || recs[0].EpisodeID != res.EpisodeID {
				t.Fatalf("journal %+v", recs)
			}
			// Exactly one mutation, on exactly the configured target.
			target := harnesstest.Choice(id).Target.ProviderRef
			if c := r.env.Provider.Counters(target); c.Created != 1 || c.Present != 0 {
				t.Fatalf("target %s counters %+v", target, c)
			}
			if def.RecoveryMode == fault.ControllerReconcile && r.env.Provider.Counters(target).Reverted != 1 {
				t.Fatalf("CONTROLLER_RECONCILE fault was not removed by the controller")
			}
			if def.RecoveryMode != fault.ControllerReconcile && r.env.Provider.Counters(target).Reverted != 0 {
				t.Fatalf("TTL fault was reverted by the controller")
			}
		})
	}
}

func definition(t *testing.T, id string) actuator.Definition {
	t.Helper()
	for _, r := range actuator.Registrations() {
		if r.Definition.ID == id {
			return r.Definition
		}
	}
	t.Fatalf("no definition %s", id)

	return actuator.Definition{}
}

func present(s harnesstest.PresenceSample, ref provider.Ref) bool {
	for _, p := range s.Present {
		if p == ref {
			return true
		}
	}

	return false
}

func TestE3IndependentFaultsOverlapAndStayIndependent(t *testing.T) {
	// a: F1 (CONTROLLER_RECONCILE) [2m,7m); b: F5 (TARGET_NATIVE_TTL) [4m,9m).
	r := newRig(t, f1, f5)
	sc := e3(t, f1, f5)
	res, err := r.run(sc, "ep-0e3a")
	archived(t, r, sc, res, err)

	if len(res.Faults) != 2 {
		t.Fatalf("faults %+v", res.Faults)
	}
	a, b := res.Faults[0], res.Faults[1]
	fullyRecovered(t, a, episode.RecoveryRecovered)
	fullyRecovered(t, b, episode.RecoveryRecovered)

	// Genuinely overlapping, not serialized.
	if !(a.AppliedAt.Before(b.RemovedAt) && b.AppliedAt.Before(a.RemovedAt)) {
		t.Fatalf("faults did not overlap: a [%v,%v) b [%v,%v)", a.AppliedAt, a.RemovedAt, b.AppliedAt, b.RemovedAt)
	}
	aRef, bRef := harnesstest.Choice(f1).Target.ProviderRef, harnesstest.Choice(f5).Target.ProviderRef
	both, bAloneAfterA := false, false
	for _, s := range r.env.Presence() {
		if present(s, aRef) && present(s, bRef) {
			both = true
		}
		if s.At.After(a.RemovedAt) && s.At.Before(b.RecoveryRequestedAt) && present(s, bRef) && !present(s, aRef) {
			bAloneAfterA = true
		}
	}
	if !both {
		t.Fatal("no traffic tick saw both mutations present")
	}
	// a's recovery did not alter b: b stayed ACTIVE and its mutation stayed
	// in place after a was removed, and b's own recovery ran on its schedule.
	if !(b.AppliedAt.Before(a.RemovedAt) && a.RemovedAt.Before(b.RecoveryRequestedAt)) || !bAloneAfterA {
		t.Fatalf("a's removal at %v was not inside b's active interval [%v,%v)", a.RemovedAt, b.AppliedAt, b.RecoveryRequestedAt)
	}
	if got, deadline := b.RecoveryRequestedAt.Sub(res.Window.Start), sc.Plan.Faults[1].Offset+sc.Plan.Faults[1].TTL+res.OnsetShift; got < deadline {
		t.Fatalf("b's recovery was requested at +%v, before its own deadline +%v", got, deadline)
	}

	// Independently journaled: one record per fault, under its own key.
	recs := r.journalRecords()
	if len(recs) != 2 || recs[0].Key() == recs[1].Key() {
		t.Fatalf("journal %+v", recs)
	}
	for _, rec := range recs {
		if rec.EpisodeID != res.EpisodeID || rec.State != episode.FaultRecoveryVerified {
			t.Fatalf("record %+v", rec)
		}
	}

	// The relationship is evaluator truth only.
	ev, err := r.store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Truth().Truth().Relationship != episode.RelationshipIndependent {
		t.Fatal("truth lost the independent relationship")
	}
	brain := brainJSON(t, r, res.EpisodeID)
	for _, banned := range []string{"independent", "relationship", f1, f5} {
		if bytes.Contains(brain, []byte(banned)) {
			t.Fatalf("BrainView holds %q", banned)
		}
	}
}

func TestE4CausalChainRelationshipIsEvaluatorTruthOnly(t *testing.T) {
	// cause: F4 held lock on the shared datastore [2m,8m);
	// effect: F2 service latency upstream [4m,7m).
	r := newRig(t, f4, f2)
	sc := e4(t, f4, f2)
	res, err := r.run(sc, "ep-0e4a")
	archived(t, r, sc, res, err)

	cause, effect := res.Faults[0], res.Faults[1]
	if cause.FaultID != f4 || effect.FaultID != f2 {
		t.Fatalf("schedule order %s, %s", cause.FaultID, effect.FaultID)
	}
	fullyRecovered(t, cause, episode.RecoveryRecovered)
	fullyRecovered(t, effect, episode.RecoveryRecovered)
	// CP2 causal ordering: the effect starts after its cause and while the
	// cause is still active.
	if !(cause.AppliedAt.Before(effect.AppliedAt) && effect.AppliedAt.Before(cause.RecoveryRequestedAt)) {
		t.Fatalf("effect applied at %v outside cause [%v,%v)", effect.AppliedAt, cause.AppliedAt, cause.RecoveryRequestedAt)
	}

	ev, err := r.store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	truth := ev.Truth().Truth()
	if truth.Relationship != episode.RelationshipCausalChain || len(truth.Faults) != 2 ||
		truth.Faults[0].FaultID != f4 || truth.Faults[1].FaultID != f2 {
		t.Fatalf("truth relationship %s faults %+v", truth.Relationship, truth.Faults)
	}
	// The run shifts the whole schedule by its own deterministic onset
	// (DB5-012), so the truth carries the scenario's schedule plus that one
	// shift: relative order and separation are exactly as declared.
	if truth.Faults[0].Offset != 2*time.Minute+res.OnsetShift ||
		truth.Faults[1].Offset != 4*time.Minute+res.OnsetShift {
		t.Fatalf("truth schedule %+v (onset shift %s)", truth.Faults, res.OnsetShift)
	}

	// No causal relationship, fault schedule or root cause in the BrainView.
	brain := brainJSON(t, r, res.EpisodeID)
	for _, banned := range []string{"causal", "relationship", "offset", "ttl", "root", "schedule", f4, f2,
		string(harnesstest.RefOrdersDB), string(harnesstest.RefCartControl)} {
		if bytes.Contains(bytes.ToLower(brain), []byte(strings.ToLower(banned))) {
			t.Fatalf("BrainView holds %q", banned)
		}
	}
}

func TestE4RejectsAScheduleThatIsNotCausalOrder(t *testing.T) {
	sc := e4(t, f4, f2)
	// Swap the schedule: the "effect" would now start first.
	sc.Plan.Faults[0], sc.Plan.Faults[1] = sc.Plan.Faults[1], sc.Plan.Faults[0]
	sc.Faults[0], sc.Faults[1] = sc.Faults[1], sc.Faults[0]
	if err := sc.Validate(); !errors.Is(err, episodeharness.ErrInvalidScenario) || !strings.Contains(err.Error(), string(episode.PlanInvalidOverlap)) {
		t.Fatalf("mis-ordered causal chain: %v", err)
	}
}

func TestE5RecoveryBeyondWindowIsRecoveryNotObserved(t *testing.T) {
	for _, id := range []string{f5, f1} { // TARGET_NATIVE_TTL and CONTROLLER_RECONCILE
		id := id
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, id)
			sc := e5(t, id)
			if sc.Edge != episodeharness.EdgeRecoveryBeyondWindow {
				t.Fatalf("edge %s", sc.Edge)
			}
			res, err := r.run(sc, "ep-0e5-"+strings.ToLower(strings.TrimPrefix(id, "F-")))
			archived(t, r, sc, res, err)

			// Existing CP1 semantics only: RECOVERY_VERIFIED with the
			// RECOVERY_NOT_OBSERVED outcome is the recovery_not_observed
			// finding on a VALID episode. No new state or verdict.
			rep := res.Faults[0]
			fullyRecovered(t, rep, episode.RecoveryNotObserved)
			want := episode.Verdict{Validity: episode.Valid,
				Findings: []episode.Finding{{FaultID: id, Kind: episode.FindingRecoveryNotObserved}}}
			if !reflect.DeepEqual(res.Verdict, want) {
				t.Fatalf("verdict %+v, want %+v", res.Verdict, want)
			}
			if !reflect.DeepEqual(res.Verdict, episode.DeriveVerdict([]episode.FaultOutcome{rep.Outcome})) {
				t.Fatal("verdict is not CP1 DeriveVerdict of the recorded outcome")
			}
			if rep.RemovedAt.Before(res.Window.End) {
				t.Fatalf("removal at %v before the window end %v", rep.RemovedAt, res.Window.End)
			}
			brain := brainJSON(t, r, res.EpisodeID)
			for _, banned := range []string{"recovery_not_observed", "RECOVERY_NOT_OBSERVED", "RECOVERY_BEYOND_WINDOW", "edge", id} {
				if bytes.Contains(brain, []byte(banned)) {
					t.Fatalf("BrainView holds %q", banned)
				}
			}
		})
	}
}

func TestE5UnverifiableRecoveryIsInvalidAndNotArchived(t *testing.T) {
	r := newRig(t, f5)
	sc := e5(t, f5)
	// The target is reachable while the fault acts and is removed, and
	// unreachable when recovery is verified.
	r.env.UnreachableAfter = map[provider.Ref]time.Duration{
		harnesstest.RefCartCache: sc.Plan.ObservationWindow + sc.Timing.RecoveryObservation/2,
	}
	res, err := r.run(sc, "ep-0e5-unverifiable")
	if err != nil {
		t.Fatalf("an INVALID verdict is a terminal outcome, not a run error: %v", err)
	}
	if res.State != episode.EpisodeInvalid || res.Finalized() {
		t.Fatalf("state %s finalized=%v", res.State, res.Finalized())
	}
	want := episode.Verdict{Validity: episode.Invalid,
		Reasons: []episode.InvalidReason{{FaultID: f5, Code: episode.ReasonRecoveryUnverifiable}}}
	if !reflect.DeepEqual(res.Verdict, want) {
		t.Fatalf("verdict %+v, want %+v", res.Verdict, want)
	}
	rep := res.Faults[0]
	if rep.Outcome.Actuation != episode.ActuationApplied || rep.Outcome.Effect != episode.EffectObserved ||
		rep.Outcome.Recovery != episode.RecoveryUnverifiable {
		t.Fatalf("outcome %+v", rep.Outcome)
	}
	wantHistory := append(episode.EpisodePath()[:10], episode.EpisodeInvalid)
	if !reflect.DeepEqual(res.History, wantHistory) {
		t.Fatalf("history %v, want %v", res.History, wantHistory)
	}
	if dirs := r.episodeDirs(); len(dirs) != 0 {
		t.Fatalf("INVALID episode archived: %v", dirs)
	}
	if _, err := r.store.OpenBrain(res.EpisodeID); !errors.Is(err, episodestore.ErrNotFinalized) {
		t.Fatalf("OpenBrain on an INVALID episode: %v", err)
	}
}

func brainJSON(t *testing.T, r *rig, id string) []byte {
	t.Helper()
	b, err := r.store.OpenBrain(id)
	if err != nil {
		t.Fatal(err)
	}

	return b.BrainViewJSON()
}

func TestCleanupIsTheSeparateRunEnvelope(t *testing.T) {
	for _, destroyErr := range []error{nil, errors.New("destroy failed")} {
		r := newRig(t, f5)
		sc := e2(t, f5)
		res, err := r.run(sc, "ep-0c1")
		archived(t, r, sc, res, err)
		dir := filepath.Join(r.storeRoot, "episodes", res.EpisodeID)
		before := snapshot(t, dir)

		r.env.Fail = map[harnesstest.Stage]error{harnesstest.StageDestroy: destroyErr}
		rec, err := episodeharness.Cleanup(context.Background(), r.store, res.Sealed, r.env.Destroy)
		wantState, wantHistory := episode.EnvelopeComplete, []episode.EnvelopeState{episode.EnvelopeArchived,
			episode.EnvelopeDestroying, episode.EnvelopeDestroyed, episode.EnvelopeComplete}
		if destroyErr != nil {
			wantState, wantHistory = episode.EnvelopeFailedCleanup, []episode.EnvelopeState{episode.EnvelopeArchived,
				episode.EnvelopeDestroying, episode.EnvelopeFailedCleanup}
			if !errors.Is(err, destroyErr) {
				t.Fatalf("cleanup error %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if rec.State != wantState || !reflect.DeepEqual(rec.History, wantHistory) || rec.ArchiveSHA256 != res.Archive.ArchiveSHA256 {
			t.Fatalf("envelope %+v", rec)
		}
		// The sealed episode and its archive never change.
		if after := snapshot(t, dir); !reflect.DeepEqual(before, after) {
			t.Fatal("cleanup changed the sealed episode directory")
		}
		if err := episodeharness.Verify(r.store, sc, res); err != nil {
			t.Fatalf("episode validity after cleanup: %v", err)
		}
	}
}

func snapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = b
	}

	return out
}

func TestStageFailureFailsClosed(t *testing.T) {
	for _, stage := range []harnesstest.Stage{harnesstest.StageMaterialize, harnesstest.StageDeploy, harnesstest.StageWarm,
		harnesstest.StageBaseline, harnesstest.StageTraffic, harnesstest.StageCollect} {
		stage := stage
		t.Run(string(stage), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, f1)
			r.env.Fail = map[harnesstest.Stage]error{stage: errors.New("stage broke")}
			res, err := r.run(e2(t, f1), "ep-0f-"+string(stage))
			if !errors.Is(err, episodeharness.ErrRunner) || res.State != episode.EpisodeFailed {
				t.Fatalf("err %v state %s", err, res.State)
			}
			if dirs := r.episodeDirs(); len(dirs) != 0 {
				t.Fatalf("failed episode archived: %v", dirs)
			}
			// No mutation is left behind by a failed episode.
			if c := r.env.Provider.Counters(harnesstest.RefOrdersPods); c.Present != 0 {
				t.Fatalf("mutation left present: %+v", c)
			}
			for _, rec := range r.journalRecords() {
				if !rec.State.Terminal() {
					t.Fatalf("journal left %s", rec.State)
				}
			}
		})
	}
}

// TestIncompleteCaptureIsCompletenessMetadata: a plane the scenario's policy
// does NOT require may be partial or missing; the episode stays a dataset and
// the Brain is told the plane's completeness. (Under the Gate-B policy the
// same capture fails the episode: TestRequiredTelemetry*.)
func TestIncompleteCaptureIsCompletenessMetadata(t *testing.T) {
	r := newRig(t, f5)
	r.env.Incomplete = map[harnesstest.Plane]time.Duration{harnesstest.PlaneMetrics: 5 * time.Minute}
	r.env.Unavailable = map[harnesstest.Plane]bool{harnesstest.PlaneKubernetes: true}
	policy := episodeharness.GateBTelemetry()
	policy.Required = []episodeharness.Plane{episodeharness.PlaneLogs, episodeharness.PlaneTraces}
	sc, err := e2(t, f5).WithTelemetry(policy)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.run(sc, "ep-0i1")
	archived(t, r, sc, res, err)

	b, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	c := b.BrainView().Completeness
	if c.Metrics.Status != brainview.PlaneIncomplete || c.Metrics.Covered == nil ||
		c.Metrics.Covered.End.Sub(c.Metrics.Covered.Start) != 5*time.Minute {
		t.Fatalf("metrics completeness %+v", c.Metrics)
	}
	if c.Kubernetes.Status != brainview.PlaneMissing || c.Logs.Status != brainview.PlaneComplete || c.Traces.Status != brainview.PlaneComplete {
		t.Fatalf("completeness %+v", c)
	}
	ev, err := r.store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := ev.Observation(episodestore.PlaneMetrics)
	var plane struct {
		Capture struct {
			Status string `json:"status"`
		} `json:"capture"`
	}
	if !ok || json.Unmarshal(raw, &plane) != nil || plane.Capture.Status != string(brainview.CaptureIncomplete) {
		t.Fatalf("raw metrics capture %s", raw)
	}
}
