package episodeharness

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// Release candidate v10: unit tests of the E4 v11 deferral wait and of the
// effect-member predicates, on the unexported run state.

// mapJournal is a read-only control-state journal: Get answers from recs.
type mapJournal struct {
	mu   sync.Mutex
	recs map[string]controlstate.Record
}

func (j *mapJournal) Create(context.Context, controlstate.Record) (controlstate.Record, error) {
	return controlstate.Record{}, errors.New("read-only")
}

func (j *mapJournal) Get(_ context.Context, k controlstate.Key) (controlstate.Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, ok := j.recs[k.FaultID]
	if !ok {
		return controlstate.Record{}, controlstate.ErrNotFound
	}

	return r, nil
}

func (j *mapJournal) CompareAndSwap(context.Context, controlstate.Record) (controlstate.Record, error) {
	return controlstate.Record{}, errors.New("read-only")
}

func (j *mapJournal) List(context.Context) ([]controlstate.Record, error) { return nil, nil }

// stopWaitClock is virtual time whose SleepUntil blocks until the context
// ends, signalling entered first: a wait that sleeps is provably inside.
type stopWaitClock struct {
	now     time.Time
	entered chan struct{}
	once    sync.Once
}

func (c *stopWaitClock) Now() time.Time { return c.now }

func (c *stopWaitClock) SleepUntil(ctx context.Context, _ time.Time) error {
	c.once.Do(func() { close(c.entered) })
	<-ctx.Done()

	return ctx.Err()
}

// causalRun is an episodeRun of an E4 v11 (cause F-ERROR-RATE, effect
// F-POD-CRASH) over j and clock, started at phaseT0.
func causalRun(t *testing.T, j controlstate.Store, clock Clock, effectMode fault.RecoveryMode) *episodeRun {
	t.Helper()
	sc := Scenario{ID: E4, Version: CausalChainVersion, Timing: CompoundTiming}
	plan := episode.EpisodePlan{ID: "ep-rc10-unit", Faults: []episode.FaultSchedule{
		{FaultID: actuator.ActuatorErrorRate, Offset: e4CauseOffset, TTL: e4CauseTTL},
		{FaultID: DC1MemberB, Offset: e4EffectOffset, TTL: e4EffectTTL},
	}}

	return &episodeRun{r: Runner{Journal: j, Clock: clock}, sc: sc, plan: plan, t0: phaseT0,
		modes: map[string]fault.RecoveryMode{actuator.ActuatorErrorRate: fault.TargetNativeTTL, DC1MemberB: effectMode}}
}

// review E4V9 MINOR-1, unit level: both fail-closed paths of the wait, and
// the anchored success path for contrast.
func TestAwaitCauseRemovalFailsClosed(t *testing.T) {
	start := phaseT0.Add(5 * time.Minute)
	removed := phaseT0.Add(8 * time.Minute)
	for name, tc := range map[string]struct {
		cause  controlstate.Record
		ok     bool
		at     time.Time
		anchor string
	}{
		"bound passed (cause still active)": {controlstate.Record{State: episode.FaultRecoveryRequested}, false, start, RecoveryAnchorEffectEnd},
		"zero RemovedAt (RECOVERY_FAILED)":  {controlstate.Record{State: episode.FaultRecoveryFailed}, false, start, RecoveryAnchorEffectEnd},
		"zero RemovedAt (ACTUATION_FAILED)": {controlstate.Record{State: episode.FaultActuationFailed}, false, start, RecoveryAnchorEffectEnd},
		"removed and dated":                 {controlstate.Record{State: episode.FaultRemoved, RemovedAt: removed}, true, removed.Add(CausalChainPostCauseOffset), RecoveryAnchorAfterCauseRemoval},
	} {
		t.Run(name, func(t *testing.T) {
			j := &mapJournal{recs: map[string]controlstate.Record{actuator.ActuatorErrorRate: tc.cause}}
			clock := &stepClock{now: start}
			e := causalRun(t, j, clock, fault.ControllerReconcile)
			at, anchor, ok, err := e.awaitCauseRemoval(context.Background(), DC1MemberB, start, RecoveryAnchorEffectEnd)
			if err != nil || ok != tc.ok || !at.Equal(tc.at) || anchor != tc.anchor {
				t.Fatalf("at %s anchor %q ok %v err %v; want %s %q %v", at, anchor, ok, err, tc.at, tc.anchor, tc.ok)
			}
			if name == "bound passed (cause still active)" {
				// It waited exactly to its bound: the cause's planned end
				// plus the recovery observation.
				if want := phaseT0.Add(e4CauseOffset + e4CauseTTL + CompoundTiming.RecoveryObservation); !clock.now.Equal(want) {
					t.Fatalf("gave up at %s, bound %s", clock.now, want)
				}
			}
		})
	}
}

// review E4V9 MINOR-3: a STOP (context cancellation) while the wait is
// provably inside awaitCauseRemoval (sleeping between O2 polls) returns
// ctx.Err() promptly, with no recovery start.
func TestAwaitCauseRemovalReturnsCtxErrPromptly(t *testing.T) {
	j := &mapJournal{recs: map[string]controlstate.Record{actuator.ActuatorErrorRate: {State: episode.FaultActive}}}
	clock := &stopWaitClock{now: phaseT0.Add(5 * time.Minute), entered: make(chan struct{})}
	e := causalRun(t, j, clock, fault.ControllerReconcile)
	ctx, cancel := context.WithCancel(context.Background())
	type out struct {
		ok  bool
		err error
	}
	done := make(chan out, 1)
	go func() {
		_, _, ok, err := e.awaitCauseRemoval(ctx, DC1MemberB, clock.now, "")
		done <- out{ok, err}
	}()
	select {
	case <-clock.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the wait never slept")
	}
	cancel()
	cancelled := time.Now()
	select {
	case o := <-done:
		if !errors.Is(o.err, context.Canceled) || o.ok {
			t.Fatalf("wait returned ok=%v err=%v, want ctx.Err()", o.ok, o.err)
		}
		if d := time.Since(cancelled); d > time.Second {
			t.Fatalf("the wait returned %s after the cancellation", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not return after the cancellation")
	}
	// Already cancelled: it returns ctx.Err() before reading anything.
	if _, _, ok, err := e.awaitCauseRemoval(ctx, DC1MemberB, clock.now, ""); !errors.Is(err, context.Canceled) || ok {
		t.Fatalf("pre-cancelled wait ok=%v err=%v", ok, err)
	}
}

// review E4V9 MINOR-5: the deferral and the member rule require the
// registry's declared CONTROLLER_RECONCILE mode at run time, and the
// scenario check requires the catalog to declare it.
func TestEffectMemberRequiresControllerReconcile(t *testing.T) {
	j := &mapJournal{recs: map[string]controlstate.Record{}}
	if e := causalRun(t, j, &stepClock{now: phaseT0}, fault.ControllerReconcile); !e.defersToCause(DC1MemberB) || !e.compoundAdaptiveMember(DC1MemberB) ||
		e.defersToCause(actuator.ActuatorErrorRate) || e.compoundAdaptiveMember(actuator.ActuatorErrorRate) {
		t.Fatal("the v11 effect member predicates are wrong")
	}
	for _, m := range []fault.RecoveryMode{fault.TargetNativeTTL, fault.ExternalLeaseTTL, ""} {
		e := causalRun(t, j, &stepClock{now: phaseT0}, m)
		if e.defersToCause(DC1MemberB) || e.compoundAdaptiveMember(DC1MemberB) {
			t.Fatalf("mode %q: the effect member rule applies", m)
		}
	}
	// Version 4 and 7 never get either rule.
	for _, v := range []int{Version, FactoryIndependentCompoundVersion, RetiredCausalChainVersion} {
		e := causalRun(t, j, &stepClock{now: phaseT0}, fault.ControllerReconcile)
		e.sc.Version = v
		if e.defersToCause(DC1MemberB) || e.compoundAdaptiveMember(DC1MemberB) {
			t.Fatalf("version %d gets the member rule", v)
		}
	}
	// E3 v10: the member rule, never the deferral.
	e := causalRun(t, j, &stepClock{now: phaseT0}, fault.ControllerReconcile)
	e.sc.ID, e.sc.Version = E3, IndependentF01MemberVersion
	if !e.compoundAdaptiveMember(DC1MemberB) || e.defersToCause(DC1MemberB) {
		t.Fatal("E3 v10 predicates are wrong")
	}
	catalog := provisionalCatalog()
	if err := reconcilingMember(catalog, DC1MemberB, CausalChainVersion); err != nil {
		t.Fatal(err)
	}
	def := catalog[DC1MemberB]
	def.RecoveryMode = fault.TargetNativeTTL
	catalog[DC1MemberB] = def
	if err := reconcilingMember(catalog, DC1MemberB, CausalChainVersion); err == nil || !strings.Contains(err.Error(), "CONTROLLER_RECONCILE") {
		t.Fatalf("a TTL-mode effect member passed the scenario check: %v", err)
	}
	if err := reconcilingMember(catalog, "F-NOT-AN-ACTUATOR", IndependentF01MemberVersion); err == nil {
		t.Fatal("an unknown member passed the scenario check")
	}
}
