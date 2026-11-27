package episodeharness_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sort"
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
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// viewShape is everything about a BrainView's form that does not depend on
// what the world did: the window length and, per plane, how many records
// there are and where they sit relative to the window start.
type viewShape struct {
	Duration     time.Duration
	Completeness brainview.Completeness
	Series       []string
	LogOffsets   []time.Duration
	SpanOffsets  []time.Duration
	Pods, Deploy int
	KubeOffset   time.Duration
}

func shapeOf(t *testing.T, r *rig, id string) viewShape {
	t.Helper()
	brain, err := r.store.OpenBrain(id)
	if err != nil {
		t.Fatal(err)
	}
	v := brain.BrainView()
	w := v.Window
	rel := func(at time.Time) time.Duration { return at.Sub(w.Start) }
	s := viewShape{Duration: w.End.Sub(w.Start), Pods: len(v.Kubernetes.Pods), Deploy: len(v.Kubernetes.Deployments)}
	// Coverage bounds are instants; rebase them so two windows compare.
	s.Completeness = v.Completeness
	for _, pc := range []*brainview.PlaneCompleteness{&s.Completeness.Logs, &s.Completeness.Metrics, &s.Completeness.Traces, &s.Completeness.Kubernetes} {
		if pc.Covered != nil {
			c := brainview.Window{Start: time.Unix(0, int64(rel(pc.Covered.Start))), End: time.Unix(0, int64(rel(pc.Covered.End)))}
			pc.Covered = &c
		}
	}
	for _, m := range v.Metrics {
		offs := make([]time.Duration, 0, len(m.Samples))
		for _, smp := range m.Samples {
			offs = append(offs, rel(smp.At))
		}
		s.Series = append(s.Series, fmt.Sprintf("%s/%s:%v", m.Name, m.Service, offs))
	}
	for _, l := range v.Logs {
		s.LogOffsets = append(s.LogOffsets, rel(l.At))
	}
	for _, sp := range v.Traces {
		s.SpanOffsets = append(s.SpanOffsets, rel(sp.Start))
	}
	for _, p := range v.Kubernetes.Pods {
		s.KubeOffset = rel(p.ObservedAt)
	}

	return s
}

// F1-01: the Brain-visible window (its length, end and sample shape) is the
// predeclared capture window for every arm. A healthy control, a single
// fault, an independent compound and a causal chain close their SCIENTIFIC
// observation at different adaptive instants, but their archived BrainViews
// have the identical shape, so the window cannot reveal the arm, the fault
// timing or the recovery.
func TestF101BrainViewWindowShapeIsArmIndependent(t *testing.T) {
	type arm struct {
		name string
		sc   func(t *testing.T) episodeharness.Scenario
		q    []string
	}
	arms := []arm{
		{"E1", func(t *testing.T) episodeharness.Scenario { return e1(t) }, nil},
		{"E2", func(t *testing.T) episodeharness.Scenario { return e2(t, f2) }, []string{f2}},
		{"E3", func(t *testing.T) episodeharness.Scenario { return e3(t, f1, f5) }, []string{f1, f5}},
		{"E4", func(t *testing.T) episodeharness.Scenario { return e4(t, f4, f2) }, []string{f4, f2}},
	}
	var (
		want       viewShape
		scientific = map[string]time.Duration{}
	)
	for i, a := range arms {
		// TestF101 root cause (reports/TESTF101-ROOT-CAUSE.md): on the 250x
		// scaled clock a ~120 ms real-time stall of the E4 cause's driver
		// goroutine is 30 virtual seconds, enough to time the adaptive
		// recovery criterion out (TestF101RecoveryPhaseTimeoutUnderDriver-
		// Stall), so this test failed under host contention. It now runs on
		// the discrete-event stepped clock: virtual time cannot move while
		// the harness is working, so real-time starvation cannot change it.
		clock := harnesstest.NewSteppedClock()
		t.Cleanup(clock.Stop)
		r, calls := recordingRigOn(t, clock, a.q...)
		sc := a.sc(t)
		res, err := runStepped(r, sc, "ep-f101-"+a.name)
		f101Phases(t, a.name, res)
		defer f101Diagnose(t, a.name, r, calls, &res)
		// Each arm's clock stops with its run (an idle clock never polls;
		// stopping it also keeps it out of later arms' quiescence reads).
		forced, steps, detail := clock.ForcedSteps(), clock.Steps(), clock.ForcedDetail()
		clock.Stop()
		if forced != 0 {
			t.Fatalf("%s: STEPPED_CLOCK_FORCED: %d of %d steps advanced without quiescence; the run is not deterministic; busy:\n%s", a.name, forced, steps, strings.Join(detail, "\n---\n"))
		}
		archived(t, r, sc, res, err)
		if got := res.Window.End.Sub(res.Window.Start); got != sc.Plan.ObservationWindow {
			t.Fatalf("%s: capture window %s, want the predeclared %s", a.name, got, sc.Plan.ObservationWindow)
		}
		scientific[a.name] = time.Duration(res.Phases.Observation.DurationNS)
		got := shapeOf(t, r, res.EpisodeID)
		if got.Duration != sc.Plan.ObservationWindow {
			t.Fatalf("%s: BrainView window %s", a.name, got.Duration)
		}
		if i == 0 {
			want = got

			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("BRAINVIEW_WINDOW_ARM_DEPENDENCE: %s shape differs from the healthy control\n got %+v\nwant %+v", a.name, got, want)
		}
	}
	// The scientific (label-side) closes really were adaptive and differ.
	if scientific["E1"] == scientific["E2"] || scientific["E2"] >= episodeharness.ObservationWindow {
		t.Fatalf("scientific observation durations %v are not adaptive", scientific)
	}
}

// runStepped is rig.run with a real-time bound long enough that CPU
// starvation alone cannot cancel a stepped-clock run (rig.run's 60 s is
// sized for the 250x scaled clock; the slowest v3 stepped run measured under
// --cpus 0.5 + a CPU hog took 7 s); virtual time does not depend on it. A
// hang fails within 5 minutes.
func runStepped(r *rig, sc episodeharness.Scenario, episodeID string) (episodeharness.Result, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	return r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: episodeID, EpisodeSeed: episodeSeed})
}

// f101Phases logs one line per fault with its adaptive EFFECT and RECOVERY
// phase records, on every run (visible with -v), so passing runs give the
// distribution of the recovery criterion's margin, not only failing ones.
func f101Phases(t *testing.T, arm string, res episodeharness.Result) {
	t.Helper()
	for _, f := range res.Faults {
		t.Logf("F101-PHASE arm=%s fault=%s outcome=%s/%s journal=%s/%s removed=%s effect=%s recovery=%s",
			arm, f.FaultID, f.Outcome.Effect, f.Outcome.Recovery, f.Journal.State, f.Journal.Recovery,
			f.Journal.RemovedAt.Format(time.RFC3339Nano), phaseLine(f.Effect), phaseLine(f.Recovery))
	}
}

func phaseLine(p *episodeharness.PhaseRecord) string {
	if p == nil {
		return "<nil>"
	}

	return fmt.Sprintf("{start=%s dur=%s stop=%s criterion=%s samples=%d consecutive=%d}",
		p.Start.Format(time.RFC3339Nano), time.Duration(p.DurationNS), p.StopReason, p.Criterion, p.Samples, p.Consecutive)
}

func diagJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("<marshal: %v>", err)
	}

	return string(b)
}

// f101Diagnose, on a failed test only, logs everything needed to attribute
// a recovery verdict: per fault the recovery PhaseRecord (StopReason,
// Samples, Consecutive), the effect PhaseRecord, the scientific outcome,
// the mirrored journal record and steps; every actuator call with its
// virtual window, outcome and real (wall) instant; the run's phases; and
// the authoritative journal as read back from disk. It decides nothing.
func f101Diagnose(t *testing.T, arm string, r *rig, calls *callLog, res *episodeharness.Result) {
	if !t.Failed() {
		return
	}
	t.Logf("F101-DIAG arm=%s episode=%s state=%s verdict=%s window=%s", arm, res.EpisodeID, res.State, diagJSON(res.Verdict), diagJSON(res.Window))
	t.Logf("F101-DIAG arm=%s phases=%s", arm, diagJSON(res.Phases))
	for _, f := range res.Faults {
		t.Logf("F101-DIAG arm=%s fault=%s mode=%s applied=%s recovery_requested=%s removed=%s anchor=%q outcome=%s",
			arm, f.FaultID, f.RecoveryMode, f.AppliedAt.Format(time.RFC3339Nano), f.RecoveryRequestedAt.Format(time.RFC3339Nano),
			f.RemovedAt.Format(time.RFC3339Nano), f.RecoveryAnchor, diagJSON(f.Outcome))
		t.Logf("F101-DIAG arm=%s fault=%s recovery_phase=%s", arm, f.FaultID, diagJSON(f.Recovery))
		t.Logf("F101-DIAG arm=%s fault=%s effect_phase=%s", arm, f.FaultID, diagJSON(f.Effect))
		t.Logf("F101-DIAG arm=%s fault=%s journal_mirror=%s", arm, f.FaultID, diagJSON(f.Journal))
		for _, s := range f.Steps {
			t.Logf("F101-DIAG arm=%s fault=%s step %s=%s at %s", arm, f.FaultID, s.Name, s.Status, s.At.Format(time.RFC3339Nano))
		}
	}
	for _, c := range calls.snapshot() {
		t.Logf("F101-DIAG arm=%s call %s", arm, c)
	}
	recs, err := controlstate.ReadFSJournal(context.Background(), r.journalRoot, nil)
	if err != nil {
		t.Logf("F101-DIAG arm=%s journal read error: %v", arm, err)

		return
	}
	for _, rec := range recs {
		t.Logf("F101-DIAG arm=%s journal %s", arm, diagJSON(rec))
	}
}

// callLog records actuator calls in order. Recording adds one mutex and an
// append per call; it changes no report and no timing contract.
type callLog struct {
	mu    sync.Mutex
	start time.Time
	lines []string
}

func (l *callLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf("real=+%s ", time.Since(l.start).Round(time.Microsecond))+fmt.Sprintf(format, args...))
}

func (l *callLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.lines...)
}

// recordingActuator passes every call through to the registered actuator
// and records the effect, removal and recovery reads with their virtual
// windows and outcomes.
type recordingActuator struct {
	inner interface {
		fault.Actuator
		fault.BoundaryActuator
	}
	id  string
	now func() time.Time
	log *callLog
}

func (a *recordingActuator) Prepare(ctx context.Context, spec fault.FaultSpec, ph provider.Handle) (fault.FaultHandle, error) {
	return a.inner.Prepare(ctx, spec, ph)
}
func (a *recordingActuator) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	return a.inner.Inject(ctx, h)
}
func (a *recordingActuator) InjectAtBoundary(ctx context.Context, h fault.FaultHandle) (fault.InjectionResult, error) {
	return a.inner.InjectAtBoundary(ctx, h)
}
func (a *recordingActuator) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	st, ev, err := a.inner.ObserveActuation(ctx, h)
	a.log.add("%s ObserveActuation now=%s -> %s cleared=%s err=%v", a.id, a.now().Format(time.RFC3339Nano), st, ev.ClearedAt.Format(time.RFC3339Nano), err)

	return st, ev, err
}
func (a *recordingActuator) Recover(ctx context.Context, h fault.FaultHandle) error {
	err := a.inner.Recover(ctx, h)
	a.log.add("%s Recover now=%s err=%v", a.id, a.now().Format(time.RFC3339Nano), err)

	return err
}
func (a *recordingActuator) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	st, ev, err := a.inner.ObserveEffect(ctx, h, w)
	a.log.add("%s ObserveEffect now=%s window=[%s,%s) -> %s obs=%s err=%v", a.id, a.now().Format(time.RFC3339Nano),
		w.Start.Format(time.RFC3339Nano), w.End.Format(time.RFC3339Nano), st, diagJSON(ev.Observations), err)

	return st, ev, err
}
func (a *recordingActuator) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	out, ev, err := a.inner.VerifyRecovery(ctx, h, w)
	a.log.add("%s VerifyRecovery now=%s window=[%s,%s) -> %s obs=%s err=%v", a.id, a.now().Format(time.RFC3339Nano),
		w.Start.Format(time.RFC3339Nano), w.End.Format(time.RFC3339Nano), out, diagJSON(ev.Observations), err)

	return out, ev, err
}

// recordingRigOn is newRigAtScale on the given clock, with every qualified
// actuator wrapped in a recordingActuator.
func recordingRigOn(t *testing.T, clock *harnesstest.ScaledClock, qualified ...string) (*rig, *callLog) {
	t.Helper()

	return wrappedRigOn(t, clock, nil, qualified...)
}

// wrappedRigOn is recordingRigOn with wrap applied over each recording
// actuator.
func wrappedRigOn(t *testing.T, clock *harnesstest.ScaledClock, wrap func(id string, a *recordingActuator) fault.Actuator, qualified ...string) (*rig, *callLog) {
	t.Helper()
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	log := &callLog{start: time.Now()}
	q := map[string]bool{}
	for _, id := range qualified {
		q[id] = true
	}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		a := r.New(aenv)
		if q[d.ID] {
			d.Qualification = fault.Qualified
			inner, ok := a.(interface {
				fault.Actuator
				fault.BoundaryActuator
			})
			if !ok {
				t.Fatalf("%s is not a boundary actuator", d.ID)
			}
			rec := &recordingActuator{inner: inner, id: d.ID, now: clock.Now, log: log}
			a = rec
			if wrap != nil {
				a = wrap(d.ID, rec)
			}
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := actuator.RegisterUnverified(reg, aenv); err != nil {
		t.Fatal(err)
	}

	return newRigWith(t, clock, env, reg), log
}

// stallingActuator delays, by stall of VIRTUAL time on the run's clock, the
// first removal observation the controller makes at or after the fault's
// deadline. That is a late resume of the fault's driver goroutine between
// the target's own clearing instant (the journal's RemovedAt, unchanged) and
// the start of the adaptive recovery wait: exactly what a descheduled
// goroutine is on the scaled clock, where 1 real ms is 250 virtual ms.
type stallingActuator struct {
	*recordingActuator
	sleep   func(ctx context.Context, t time.Time) error
	stall   time.Duration
	mu      sync.Mutex
	stalled bool
}

func (s *stallingActuator) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	s.mu.Lock()
	now := s.now()
	due := !s.stalled && !h.Deadline.IsZero() && !now.Before(h.Deadline)
	if due {
		s.stalled = true
	}
	s.mu.Unlock()
	if due && s.stall > 0 {
		s.log.add("%s STALL %s at now=%s (deadline %s)", s.id, s.stall, now.Format(time.RFC3339Nano), h.Deadline.Format(time.RFC3339Nano))
		if err := s.sleep(ctx, now.Add(s.stall)); err != nil {
			return "", fault.Evidence{}, err
		}
	}

	return s.recordingActuator.ObserveActuation(ctx, h)
}

func stalledE4(t *testing.T, stall time.Duration) (*rig, *harnesstest.ScaledClock, episodeharness.Scenario, episodeharness.Result, error) {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	r, calls := wrappedRigOn(t, clock, func(id string, a *recordingActuator) fault.Actuator {
		if id != f4 {
			return a
		}

		return &stallingActuator{recordingActuator: a, sleep: clock.SleepUntil, stall: stall}
	}, f4, f2)
	sc := e4(t, f4, f2)
	res, err := runStepped(r, sc, fmt.Sprintf("ep-f101-stall-%ds", int(stall/time.Second)))
	f101Phases(t, fmt.Sprintf("E4-stall-%s", stall), res)
	t.Cleanup(func() { f101Diagnose(t, fmt.Sprintf("E4-stall-%s", stall), r, calls, &res) })
	if n := clock.ForcedSteps(); n != 0 {
		t.Fatalf("STEPPED_CLOCK_FORCED: %d of %d steps", n, clock.Steps())
	}

	return r, clock, sc, res, err
}

func faultReport(t *testing.T, res episodeharness.Result, id string) episodeharness.FaultReport {
	t.Helper()
	for _, f := range res.Faults {
		if f.FaultID == id {
			return f
		}
	}
	t.Fatalf("no report for %s in %+v", id, res.Faults)

	return episodeharness.FaultReport{}
}

// TestF101 root cause, reproduced deterministically: the M-1 failure
// ("verify E4: fault F-PG-LOCK-CONTENTION recovery RECOVERY_NOT_OBSERVED,
// want RECOVERED") is the adaptive RECOVERY criterion's hard timeout, not a
// controller verdict. Under DefaultPhasePolicy (first check at removed +
// RecoveryMinEvidence 20 s, then every RecoveryPoll 10 s, 3 consecutive) and
// DefaultTiming (hard timeout removed + RecoveryObservation 60 s; removal
// reconciles PollInterval 2 s apart), the criterion closes only if its
// second check comes before the timeout: a driver that resumes d after the
// removal instant has its checks at max(20 s, d), +10 s, +10 s, so any
// d + 10 s >= 60 s -- d >= 50 s, i.e. 200 ms of real time at 250x, or ~30 s
// spread over the waits -- leaves two checks and StopPhaseTimeout, and
// scientificRecovery then records RECOVERY_NOT_OBSERVED over the
// controller's own RECOVERED. A stall of 45 s (d < 50 s for every reconcile
// phase in [0, PollInterval)) still recovers.
func TestF101RecoveryPhaseTimeoutUnderDriverStall(t *testing.T) {
	policy, timing := episodeharness.DefaultPhasePolicy, episodeharness.DefaultTiming
	// The boundary this test pins is derived from the defaults; if they
	// change, the stalls below must be re-derived.
	limit := timing.RecoveryObservation - time.Duration(policy.RecoveryConsecutive-2)*policy.RecoveryPoll
	if limit != 50*time.Second || policy.RecoveryMinEvidence != 20*time.Second || timing.PollInterval != 2*time.Second {
		t.Fatalf("defaults moved (limit %s, policy %+v, timing %+v): re-derive the stall boundary", limit, policy, timing)
	}

	t.Run("tolerated", func(t *testing.T) {
		stall := limit - 5*time.Second
		r, _, sc, res, err := stalledE4(t, stall)
		archived(t, r, sc, res, err)
		rep := faultReport(t, res, f4)
		if rep.Recovery == nil || rep.Recovery.StopReason != episodeharness.StopRecoveryEstablished || rep.Outcome.Recovery != episode.RecoveryRecovered {
			t.Fatalf("a %s stall inside the margin did not recover: phase %+v outcome %+v", stall, rep.Recovery, rep.Outcome)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		r, _, sc, res, err := stalledE4(t, limit)
		if err != nil || res.State != episode.EpisodeArchived || !res.Finalized() {
			t.Fatalf("run: err %v state %s finalized %v", err, res.State, res.Finalized())
		}
		rep := faultReport(t, res, f4)
		if rep.Recovery == nil || rep.Recovery.StopReason != episodeharness.StopPhaseTimeout ||
			rep.Recovery.Samples != policy.RecoveryConsecutive-1 || rep.Recovery.Consecutive != policy.RecoveryConsecutive-1 {
			t.Fatalf("recovery phase %+v, want PHASE_TIMEOUT after %d met checks", rep.Recovery, policy.RecoveryConsecutive-1)
		}
		if !rep.Recovery.Start.Equal(rep.Journal.RemovedAt.UTC()) || rep.Recovery.End.Sub(rep.Recovery.Start) != timing.RecoveryObservation {
			t.Fatalf("recovery phase [%s, %s), want [removed %s, +%s)", rep.Recovery.Start, rep.Recovery.End, rep.Journal.RemovedAt, timing.RecoveryObservation)
		}
		if rep.Journal.State != episode.FaultRecoveryVerified || rep.Journal.Recovery != episode.RecoveryRecovered {
			t.Fatalf("controller verdict %s/%s, want the controller's own RECOVERED", rep.Journal.State, rep.Journal.Recovery)
		}
		if rep.Outcome.Recovery != episode.RecoveryNotObserved {
			t.Fatalf("scientific recovery %s, want RECOVERY_NOT_OBSERVED", rep.Outcome.Recovery)
		}
		verr := episodeharness.Verify(r.store, sc, res)
		if verr == nil || !strings.Contains(verr.Error(), "fault "+f4+" recovery RECOVERY_NOT_OBSERVED, want RECOVERED") {
			t.Fatalf("Verify = %v, want the M-1 failure signature", verr)
		}
		t.Logf("M-1 signature reproduced: %v", verr)
	})
}

// The stepped clock makes the four-arm run a function of the scenario only:
// two E4 runs, the second with GOMAXPROCS=1, produce identical adaptive
// phases, journal instants and actuator-call sequences.
func TestF101SteppedClockIsDeterministic(t *testing.T) {
	type outcome struct {
		Phases []string
		Calls  []string
	}
	one := func(procs int) outcome {
		prev := runtime.GOMAXPROCS(procs)
		defer runtime.GOMAXPROCS(prev)
		clock := harnesstest.NewSteppedClock()
		defer clock.Stop()
		r, calls := recordingRigOn(t, clock, f4, f2)
		sc := e4(t, f4, f2)
		res, err := runStepped(r, sc, "ep-f101-det")
		archived(t, r, sc, res, err)
		if n := clock.ForcedSteps(); n != 0 {
			t.Fatalf("STEPPED_CLOCK_FORCED: %d", n)
		}
		var o outcome
		for _, f := range res.Faults {
			o.Phases = append(o.Phases, f.FaultID+" "+phaseLine(f.Effect)+" "+phaseLine(f.Recovery)+" removed="+f.Journal.RemovedAt.UTC().Format(time.RFC3339Nano))
		}
		for _, c := range calls.snapshot() {
			o.Calls = append(o.Calls, c[strings.Index(c, " ")+1:]) // drop the real-time prefix
		}
		sort.Strings(o.Calls) // concurrent drivers may record the same virtual instant in either order

		return o
	}
	a, b := one(runtime.GOMAXPROCS(0)), one(1)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("STEPPED_CLOCK_NONDETERMINISTIC:\n a %v\n b %v", a, b)
	}
}

// scriptedActuator is a registered actuator whose effect or recovery
// reports follow a script, over the real fake-world actuator underneath (so
// its evidence is the natural-workload evidence of the asked window).
type scriptedActuator struct {
	inner interface {
		fault.Actuator
		fault.BoundaryActuator
	}
	recoveryHorizon time.Duration

	mu            sync.Mutex
	effectCalls   int
	recoveryCalls int
	unstableEff   bool
	unstableRec   bool
}

func (s *scriptedActuator) Prepare(ctx context.Context, spec fault.FaultSpec, ph provider.Handle) (fault.FaultHandle, error) {
	return s.inner.Prepare(ctx, spec, ph)
}
func (s *scriptedActuator) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	return s.inner.Inject(ctx, h)
}
func (s *scriptedActuator) InjectAtBoundary(ctx context.Context, h fault.FaultHandle) (fault.InjectionResult, error) {
	return s.inner.InjectAtBoundary(ctx, h)
}
func (s *scriptedActuator) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	return s.inner.ObserveActuation(ctx, h)
}
func (s *scriptedActuator) Recover(ctx context.Context, h fault.FaultHandle) error {
	return s.inner.Recover(ctx, h)
}

// ObserveEffect: an unstable effect alternates OBSERVED / NOT_OBSERVED, so
// the consecutive criterion never holds, while the terminal observation at
// the planned deadline is favourable.
func (s *scriptedActuator) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	st, ev, err := s.inner.ObserveEffect(ctx, h, w)
	if err != nil || !s.unstableEff {
		return st, ev, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effectCalls++
	if !w.End.Before(h.Deadline) || s.effectCalls%2 == 1 {
		return episode.EffectObserved, ev, nil
	}

	return episode.EffectNotObserved, ev, nil
}

// VerifyRecovery: an unstable recovery alternates NOT_OBSERVED / RECOVERED
// before the hard timeout, so three consecutive never hold, while every
// read over a window at least the hard timeout long (the controller's
// authoritative reconcile) is RECOVERED.
func (s *scriptedActuator) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	out, ev, err := s.inner.VerifyRecovery(ctx, h, w)
	if err != nil || !s.unstableRec {
		return out, ev, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recoveryCalls++
	if w.End.Sub(w.Start) >= s.recoveryHorizon || s.recoveryCalls%2 == 0 {
		return episode.RecoveryRecovered, ev, nil
	}

	return episode.RecoveryNotObserved, ev, nil
}

func scriptedRig(t *testing.T, id string, configure func(*scriptedActuator)) *rig {
	t.Helper()
	clock := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		a := r.New(aenv)
		if d.ID == id {
			d.Qualification = fault.Qualified
			inner, ok := a.(interface {
				fault.Actuator
				fault.BoundaryActuator
			})
			if !ok {
				t.Fatalf("%s is not a boundary actuator", id)
			}
			s := &scriptedActuator{inner: inner}
			configure(s)
			a = s
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}

	return newRigWith(t, clock, env, reg)
}

// F1-03 (effect): an unstable effect sequence whose terminal observation is
// favourable is NOT an established effect. The adaptive criterion timed
// out, so the scientific outcome is UNVERIFIABLE and the episode is not a
// valid faulted dataset; the terminal read never upgrades it.
func TestF103UnstableEffectWithFavourableFinalReadIsNotEstablished(t *testing.T) {
	r := scriptedRig(t, f2, func(s *scriptedActuator) { s.unstableEff = true })
	sc := e2(t, f2)
	res, _ := r.run(sc, "ep-f103-effect")
	if len(res.Faults) != 1 || res.Faults[0].Effect == nil {
		t.Fatalf("faults %+v", res.Faults)
	}
	rep := res.Faults[0]
	if rep.Effect.StopReason == episodeharness.StopEffectEstablished {
		t.Fatalf("an alternating effect closed as established: %+v", rep.Effect)
	}
	if rep.Effect.Samples < 3 {
		t.Fatalf("the adaptive criterion was not exercised: %+v", rep.Effect)
	}
	if rep.Outcome.Effect == episode.EffectObserved || rep.Effect.Criterion == string(episode.EffectObserved) {
		t.Fatalf("ADAPTIVE_TIMEOUT_UPGRADE_TO_SUCCESS: effect %s criterion %s", rep.Outcome.Effect, rep.Effect.Criterion)
	}
	if res.Verdict.Validity == episode.Valid || res.Finalized() {
		t.Fatalf("an unestablished effect produced a valid archived episode: %+v", res.Verdict)
	}
}

// F1-03 (recovery): an unstable recovery sequence followed by a successful
// controller reconcile is not scientifically RECOVERED. The controller's
// verdict still drives cleanup (the journal says RECOVERED and the fault is
// removed); the episode records RECOVERY_NOT_OBSERVED.
func TestF103UnstableRecoveryWithSuccessfulReconcileIsNotRecovered(t *testing.T) {
	sc := e2(t, f2)
	r := scriptedRig(t, f2, func(s *scriptedActuator) {
		s.unstableRec = true
		s.recoveryHorizon = sc.Timing.RecoveryObservation
	})
	res, err := r.run(sc, "ep-f103-recovery")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	rep := res.Faults[0]
	if rep.Recovery == nil || rep.Recovery.StopReason == episodeharness.StopRecoveryEstablished || rep.Recovery.Samples < 3 {
		t.Fatalf("recovery phase %+v", rep.Recovery)
	}
	if rep.Journal.State != episode.FaultRecoveryVerified || rep.Journal.Recovery != episode.RecoveryRecovered {
		t.Fatalf("operational reconcile %s/%s, want the controller's RECOVERED cleanup verdict", rep.Journal.State, rep.Journal.Recovery)
	}
	if rep.Outcome.Recovery != episode.RecoveryNotObserved {
		t.Fatalf("ADAPTIVE_TIMEOUT_UPGRADE_TO_SUCCESS: scientific recovery %s, want %s", rep.Outcome.Recovery, episode.RecoveryNotObserved)
	}
	if rep.Recovery.Criterion == string(episode.RecoveryRecovered) {
		t.Fatalf("recovery phase criterion upgraded to the controller verdict: %+v", rep.Recovery)
	}
}

// F1-03 control: a stable recovery is still RECOVERED, scientifically and
// operationally.
func TestF103StableRecoveryStaysRecovered(t *testing.T) {
	r := scriptedRig(t, f2, func(*scriptedActuator) {})
	sc := e2(t, f2)
	res, err := r.run(sc, "ep-f103-stable")
	archived(t, r, sc, res, err)
	if rep := res.Faults[0]; rep.Outcome.Recovery != episode.RecoveryRecovered || rep.Outcome.Effect != episode.EffectObserved {
		t.Fatalf("stable fault outcome %+v", rep.Outcome)
	}
}

// F1-10 at run time: an INDEPENDENT compound whose targets the materialized
// world does not prove independent (the fake front door calls svc-orders,
// so an error-rate fault on svc-front alters the workload reaching the
// svc-orders lock) is refused right after materialization: no journal
// record, no provider mutation, no archive. The separated pair is admitted
// by the same runner (TestIndependentCompoundRunsAdaptivelyWithTruthOnly-
// Relationship), with no independence relation in its BrainView.
func TestF110UnprovenCompoundIndependenceIsRefusedBeforeInjection(t *testing.T) {
	r := newRig(t, f3, f4)
	e, v := variant(t, episodeharness.SIndependentCompound, "IC-2")
	sc, _, err := e.BuildVariant(v.ID, []episodeharness.FaultChoice{harnesstest.Choice(f3), harnesstest.Choice(f4)})
	if err != nil {
		t.Fatalf("textual target guards: %v", err)
	}
	res, err := r.run(sc, "ep-f110-dependent")
	if !errors.Is(err, episodeharness.ErrIndependenceUnproven) {
		t.Fatalf("UNPROVEN_COMPOUND_INDEPENDENCE_ADMITTED: err %v", err)
	}
	if res.State != episode.EpisodeFailed || res.Finalized() || len(r.journalRecords()) != 0 {
		t.Fatalf("state %s finalized %v journal %+v", res.State, res.Finalized(), r.journalRecords())
	}
	for _, ref := range []provider.Ref{harnesstest.Choice(f3).Target.ProviderRef, harnesstest.Choice(f4).Target.ProviderRef} {
		if c := r.env.Provider.Counters(ref); c.Present != 0 || c.ApplyCalls != 0 {
			t.Fatalf("%s was mutated: %+v", ref, c)
		}
	}
	for _, stage := range r.env.Calls() {
		if stage == harnesstest.StageDeploy {
			t.Fatal("the world was deployed for an unproven compound")
		}
	}
}
