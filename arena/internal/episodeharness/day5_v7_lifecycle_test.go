package episodeharness_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

type v7RunResult struct {
	result episodeharness.Result
	err    error
}

func v7StartRun(t *testing.T, r *rig, sc episodeharness.Scenario, id string) (context.CancelFunc, <-chan v7RunResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	done := make(chan v7RunResult, 1)
	go func() {
		res, err := r.runner().Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: episodeSeed})
		done <- v7RunResult{res, err}
	}()
	return cancel, done
}

func v7Wait(t *testing.T, what string, ready func() bool) {
	t.Helper()
	end := time.Now().Add(15 * time.Second)
	for time.Now().Before(end) {
		if ready() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func v7Receive(t *testing.T, done <-chan v7RunResult) v7RunResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(15 * time.Second):
		t.Fatal("runner did not stop after cancellation")
		return v7RunResult{}
	}
}

// T6 covers cancellation at the runner boundary, where the signal context
// reaches the scheduler and cleanup must use its own detached context.
func TestV7RunnerCancellationCleansActiveMutations(t *testing.T) {
	for _, tc := range []struct {
		name, fault  string
		ref          provider.Ref
		beforeInject bool
	}{
		{"world started", actuator.ActuatorBadDeploy, harnesstest.RefFrontPods, true},
		{"bad deploy active", actuator.ActuatorBadDeploy, harnesstest.RefFrontPods, false},
		{"runtime control active", actuator.ActuatorServiceLatency, harnesstest.RefCartControl, false},
		{"postgres lock active", actuator.ActuatorPostgresLock, harnesstest.RefOrdersDB, false},
		{"provider mutation active", actuator.ActuatorRedisLatency, harnesstest.RefCartCache, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.fault)
			sc := e2(t, tc.fault)
			cancel, done := v7StartRun(t, r, sc, "ep-v7-cancel-"+strings.ReplaceAll(tc.name, " ", "-"))
			if tc.beforeInject {
				v7Wait(t, "world traffic", func() bool {
					for _, s := range r.env.Calls() {
						if s == harnesstest.StageTraffic {
							return true
						}
					}
					return false
				})
			} else {
				v7Wait(t, "active mutation", func() bool { return r.env.Provider.Counters(tc.ref).Present > 0 })
			}
			cancel()
			got := v7Receive(t, done)
			if got.err == nil || got.result.State != episode.EpisodeAborted {
				t.Fatalf("cancel result state=%s err=%v", got.result.State, got.err)
			}
			if r.env.Provider.Counters(tc.ref).Present != 0 {
				t.Fatalf("%s mutation survived cancellation", tc.fault)
			}
			for _, rec := range r.journalRecords() {
				if rec.State == episode.FaultActive || rec.State == episode.FaultPrepared {
					t.Fatalf("active journal survived cleanup: %+v", rec)
				}
			}
		})
	}
}

func TestV7RunnerCancellationReportsCleanupFailureAndCanResume(t *testing.T) {
	r := newRig(t, actuator.ActuatorBadDeploy)
	cancel, done := v7StartRun(t, r, e2(t, actuator.ActuatorBadDeploy), "ep-v7-cleanup-failure")
	v7Wait(t, "bad image", func() bool { return r.env.Provider.Counters(harnesstest.RefFrontPods).Present > 0 })
	r.env.Provider.SetReachable(harnesstest.RefFrontPods, false)
	cancel()
	got := v7Receive(t, done)
	if got.err == nil || !strings.Contains(got.err.Error(), "best-effort recovery") || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("original cancellation and cleanup failure were not both diagnosed: %v", got.err)
	}
	if len(r.journalRecords()) != 1 {
		t.Fatalf("unreconciled mutation has no visible journal record")
	}
	r.env.Provider.SetReachable(harnesstest.RefFrontPods, true)
	// A later normal resume is safe and converges the same journalled key.
	ctl, err := fault.NewController(fault.ControllerConfig{Store: r.journal, Resolve: r.reg.SelectForEpisode, Now: r.clock.Now,
		EpisodeID: "ep-v7-cleanup-failure", WorldOwnerID: mustV7WorldOwnerID(t), RecoveryGrace: episodeharness.DefaultTiming.RecoveryGrace})
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	if _, err := ctl.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.env.Provider.Counters(harnesstest.RefFrontPods).Present != 0 {
		t.Fatal("second cleanup did not remove mutation")
	}
}

func mustV7WorldOwnerID(t *testing.T) string {
	t.Helper()
	id, err := harnesstest.FakeWorld().OperationalOwnerID()
	if err != nil {
		t.Fatal(err)
	}

	return id
}

type v7BlockingActuator struct {
	fault.Actuator
	phase   string
	entered chan struct{}
	first   atomic.Bool
}

type v7EarlyClearingActuator struct {
	fault.Actuator
	now            func() time.Time
	effectWindow   fault.ObservationWindow
	recoveryWindow fault.ObservationWindow
}

func (a *v7EarlyClearingActuator) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	status, ev, err := a.Actuator.ObserveActuation(ctx, h)
	// Supply the early Ready instant to check runner timestamp plumbing.
	// The fake's mutation persists until Recover, so its later traffic is
	// deliberately contradictory and cannot prove recovery by itself.
	if err == nil && !a.now().Before(h.Deadline) {
		ev.ClearedAt = h.Deadline.Add(-2 * time.Minute)
	}
	return status, ev, err
}

func (a *v7EarlyClearingActuator) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	a.effectWindow = w
	return a.Actuator.ObserveEffect(ctx, h, w)
}

func (a *v7EarlyClearingActuator) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	a.recoveryWindow = w
	return a.Actuator.VerifyRecovery(ctx, h, w)
}

func TestV7FastF1BoundsEpisodeEffectAndRecoveryWindows(t *testing.T) {
	clk := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clk)
	reg := fault.NewRegistry()
	wrapped := &v7EarlyClearingActuator{now: clk.Now}
	for _, registration := range actuator.Registrations() {
		if registration.Descriptor().ID != actuator.ActuatorPodCrash {
			continue
		}
		desc := registration.Descriptor()
		desc.Qualification = fault.Qualified
		wrapped.Actuator = registration.New(actuator.Env{Resolver: env.Resolver(), Now: clk.Now})
		if err := reg.Register(desc, wrapped); err != nil {
			t.Fatal(err)
		}
	}
	r := newRigWith(t, clk, env, reg)
	// This pins the deadline path (the target's own clearing instant), so
	// adaptive early effect closure is kept out of reach.
	r.phases = episodeharness.DefaultPhasePolicy
	r.phases.EffectMinEvidence = time.Hour
	res, err := r.run(e2(t, actuator.ActuatorPodCrash), "ep-v7-fast-f1-windows")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Faults) != 1 {
		t.Fatalf("faults %+v", res.Faults)
	}
	rep := res.Faults[0]
	if !wrapped.effectWindow.End.Equal(rep.RemovedAt) || !wrapped.recoveryWindow.Start.Equal(rep.RemovedAt) {
		t.Fatalf("effect %s, removal %s, recovery %s", wrapped.effectWindow.End, rep.RemovedAt, wrapped.recoveryWindow.Start)
	}
	if !rep.AppliedAt.Before(rep.RemovedAt) || !rep.RemovedAt.Before(rep.Journal.Deadline) {
		t.Fatalf("AppliedAt %s RemovedAt %s deadline %s", rep.AppliedAt, rep.RemovedAt, rep.Journal.Deadline)
	}
}

func (a *v7BlockingActuator) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	if a.phase == "effect" && !a.first.Swap(true) {
		close(a.entered)
		<-ctx.Done()
		return "", fault.Evidence{}, ctx.Err()
	}
	return a.Actuator.ObserveEffect(ctx, h, w)
}

func (a *v7BlockingActuator) Recover(ctx context.Context, h fault.FaultHandle) error {
	if a.phase == "recovery" && !a.first.Swap(true) {
		close(a.entered)
		<-ctx.Done()
		return ctx.Err()
	}
	return a.Actuator.Recover(ctx, h)
}

func TestV7RunnerCancellationInsideEffectAndRecovery(t *testing.T) {
	for _, phase := range []string{"effect", "recovery"} {
		t.Run(phase, func(t *testing.T) {
			clk := harnesstest.NewScaledClock(scale)
			env := harnesstest.NewEnvironment(clk)
			reg := fault.NewRegistry()
			block := &v7BlockingActuator{phase: phase, entered: make(chan struct{})}
			for _, registration := range actuator.Registrations() {
				if registration.Descriptor().ID != actuator.ActuatorBadDeploy {
					continue
				}
				desc := registration.Descriptor()
				desc.Qualification = fault.Qualified
				block.Actuator = registration.New(actuator.Env{Resolver: env.Resolver(), Now: clk.Now})
				if err := reg.Register(desc, block); err != nil {
					t.Fatal(err)
				}
			}
			r := newRigWith(t, clk, env, reg)
			cancel, done := v7StartRun(t, r, e2(t, actuator.ActuatorBadDeploy), "ep-v7-cancel-inside-"+phase)
			select {
			case <-block.entered:
			// Real-time bound; at the rig's scale the phase is reached in
			// about 1.5s.
			case <-time.After(15 * time.Second):
				cancel()
				t.Fatal("fault never reached " + phase)
			}
			cancel()
			got := v7Receive(t, done)
			if got.err == nil || got.result.State != episode.EpisodeAborted {
				t.Fatalf("state=%s err=%v", got.result.State, got.err)
			}
			if env.Provider.Counters(harnesstest.RefFrontPods).Present != 0 {
				t.Fatal("bad deploy survived cancellation")
			}
			for _, rec := range r.journalRecords() {
				if rec.State == episode.FaultActive || rec.State == episode.FaultPrepared {
					t.Fatalf("journal left active: %+v", rec)
				}
			}
		})
	}
}

// T9: a replacement process has no runtime mutation. Its healthy samples
// cannot be scored as NO_EFFECT or recovery of the original target.
func TestV7RunnerTargetReplacementIsScientificallyInvalid(t *testing.T) {
	const id = actuator.ActuatorServiceLatency
	r := newRig(t, id)
	r.env.Provider.SetInstance(harnesstest.RefCartControl, "pod-uid-original")
	cancel, done := v7StartRun(t, r, e2(t, id), "ep-v7-target-replaced")
	defer cancel()
	v7Wait(t, "runtime mutation", func() bool { return r.env.Provider.Counters(harnesstest.RefCartControl).Present > 0 })
	r.env.Provider.ReplaceInstance(harnesstest.RefCartControl)
	got := v7Receive(t, done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.result.State != episode.EpisodeInvalid || len(got.result.Faults) != 1 {
		t.Fatalf("replacement result state=%s faults=%+v", got.result.State, got.result.Faults)
	}
	rep := got.result.Faults[0]
	if rep.Outcome.Effect != episode.EffectUnverifiable || rep.Outcome.Recovery != episode.RecoveryUnverifiable {
		t.Fatalf("replacement was scored as ordinary effect/recovery: %+v", rep.Outcome)
	}
	found := false
	for _, s := range rep.Steps {
		if s.Name == actuator.StepObserveEffect && s.Status == "TARGET_REPLACED" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no TARGET_REPLACED step: %+v", rep.Steps)
	}
	if rep.Journal.State != episode.FaultRecoveryFailed {
		t.Fatalf("journal state %s", rep.Journal.State)
	}
}

func TestV7RunnerStableTargetControl(t *testing.T) {
	const id = actuator.ActuatorServiceLatency
	r := newRig(t, id)
	r.env.Provider.SetInstance(harnesstest.RefCartControl, "pod-uid-stable")
	res, err := r.run(e2(t, id), "ep-v7-target-stable")
	if err != nil {
		t.Fatal(err)
	}
	if res.State != episode.EpisodeArchived || res.Faults[0].Outcome.Effect != episode.EffectObserved {
		t.Fatalf("stable target not observed: state=%s outcome=%+v", res.State, res.Faults[0].Outcome)
	}
}
