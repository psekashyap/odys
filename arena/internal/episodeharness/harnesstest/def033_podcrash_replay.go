package harnesstest

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// DEF-033 replay of the sealed E3-attempt-1 F-POD-CRASH timeline
// (DIAGNOSTIC/UNQUALIFIED). The fixture is derived read-only from the sealed
// evidence by day8eng/def033/derive_def033_fixtures.py; its sources and their
// sha256 are recorded in day8eng/def033/PROVENANCE.json.
//
//go:embed def033_e3_podcrash_replay.json
var e3PodCrashReplayJSON []byte

// PodCrashTimeline is a self-clearing pod crash as the world saw it: every
// natural-workload call the target's in-world callers made, offset from the
// fault's application, whether it failed, and when the workload controller
// had the replacement pod Ready (the controller clearance).
type PodCrashTimeline struct {
	EpisodeID    string
	ClearedAfter time.Duration
	Calls        []ReplayCall
	// NeverReconciles models a controller that never brings a replacement
	// back: the mutation stays present, Recover removes nothing, and every
	// call from the first failure on fails.
	NeverReconciles bool
}

// ReplayCall is one natural-workload call to the target.
type ReplayCall struct {
	Offset time.Duration
	Failed bool
}

// E3PodCrashTimeline is the sealed E3-attempt-1 timeline.
func E3PodCrashTimeline() PodCrashTimeline {
	var raw struct {
		EpisodeID      string     `json:"episode_id"`
		ClearedAfterUS int64      `json:"cleared_after_us"`
		Calls          [][2]int64 `json:"calls"`
	}
	if err := json.Unmarshal(e3PodCrashReplayJSON, &raw); err != nil {
		panic(fmt.Sprintf("harnesstest: def033 replay fixture: %v", err))
	}
	t := PodCrashTimeline{EpisodeID: raw.EpisodeID, ClearedAfter: time.Duration(raw.ClearedAfterUS) * time.Microsecond}
	for _, c := range raw.Calls {
		t.Calls = append(t.Calls, ReplayCall{Offset: time.Duration(c[0]) * time.Microsecond, Failed: c[1] != 0})
	}
	sort.SliceStable(t.Calls, func(i, j int) bool { return t.Calls[i].Offset < t.Calls[j].Offset })

	return t
}

// WithoutFailures is the same workload with no call affected: a pod crash
// the callers never noticed.
func (t PodCrashTimeline) WithoutFailures() PodCrashTimeline {
	out := t
	out.Calls = make([]ReplayCall, len(t.Calls))
	for i, c := range t.Calls {
		out.Calls[i] = ReplayCall{Offset: c.Offset}
	}

	return out
}

// Unreconciled is the same crash with a controller that never reconciles.
func (t PodCrashTimeline) Unreconciled() PodCrashTimeline {
	out := t
	out.NeverReconciles = true
	out.Calls = make([]ReplayCall, len(t.Calls))
	failing := false
	for i, c := range t.Calls {
		failing = failing || c.Failed
		out.Calls[i] = ReplayCall{Offset: c.Offset, Failed: failing}
	}

	return out
}

// Inner is what a PodCrashReplay delegates actuation to: the registered
// F-POD-CRASH actuator over the fake provider.
type Inner interface {
	fault.Actuator
	fault.BoundaryActuator
}

// PodCrashReplay is a test-only F-POD-CRASH actuator that answers effect,
// actuation-clearing and recovery questions from a PodCrashTimeline, and
// delegates Prepare/Inject/Recover to the real actuator over the fake
// provider. It never drives traffic and never alters the controller.
//
// Its zero instant is the first actuation read after the boundary injection.
// The runner takes that read right after it records the application instant,
// and the controller journals application before returning, so the sealed
// relative timeline (clearance +1.874 s, last failed call +3.760 s) is
// preserved exactly and cannot be reordered by scaled-clock jitter.
type PodCrashReplay struct {
	Inner    Inner
	Timeline PodCrashTimeline
	Now      func() time.Time
	// VerifyHook (test-only, C13) may replace the answer of a VerifyRecovery
	// read taken after the controller's own verification read (the first
	// read whose window starts at the clearance instant): after is 1 for
	// the next read (the harness's anchored confirmation read), 2 for the
	// one after it (its attribution read), and so on. It returns the
	// replacement answer and true, or false to keep the replay's answer.
	VerifyHook func(after int, w fault.ObservationWindow, ev fault.Evidence) (episode.RecoveryOutcome, fault.Evidence, error, bool)

	mu       sync.Mutex
	injected bool
	zero     time.Time
	reverted bool
	// controllerRead / afterController count the reads for VerifyHook.
	controllerRead  bool
	afterController int
}

func (p *PodCrashReplay) Prepare(ctx context.Context, spec fault.FaultSpec, ph provider.Handle) (fault.FaultHandle, error) {
	return p.Inner.Prepare(ctx, spec, ph)
}

func (p *PodCrashReplay) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	st, err := p.Inner.Inject(ctx, h)
	p.markInjected()

	return st, err
}

func (p *PodCrashReplay) InjectAtBoundary(ctx context.Context, h fault.FaultHandle) (fault.InjectionResult, error) {
	r, err := p.Inner.InjectAtBoundary(ctx, h)
	p.markInjected()

	return r, err
}

func (p *PodCrashReplay) markInjected() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.injected = true
}

// zeroLocked fixes the replay's application instant on first use.
func (p *PodCrashReplay) zeroLocked() time.Time {
	if p.zero.IsZero() && p.injected {
		p.zero = p.Now()
	}

	return p.zero
}

func (p *PodCrashReplay) clearedAtLocked() time.Time {
	z := p.zeroLocked()
	if z.IsZero() || p.Timeline.NeverReconciles {
		return time.Time{}
	}
	at := z.Add(p.Timeline.ClearedAfter)
	if p.Now().Before(at) {
		return time.Time{}
	}

	return at
}

// ObserveActuation: the crashed pod stays "landed" until Recover, as the
// live kube target reports it; once the controller's replacement is Ready
// the target dates that instant (ClearedAt), as the live Inspect does.
func (p *PodCrashReplay) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	st, ev, err := p.Inner.ObserveActuation(ctx, h)
	if err != nil {
		return st, ev, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ev.ClearedAt = p.clearedAtLocked()

	return st, ev, nil
}

// Recover is the controller's removal. With a reconciling controller the
// replacement is already Ready, so the fault is removed and dated at that
// Ready instant (as the live kube Revert does); without one nothing is
// removed and the mutation stays present.
func (p *PodCrashReplay) Recover(ctx context.Context, h fault.FaultHandle) error {
	p.mu.Lock()
	never := p.Timeline.NeverReconciles
	cleared := p.clearedAtLocked()
	p.mu.Unlock()
	if never || cleared.IsZero() {
		return nil
	}
	if err := p.Inner.Recover(ctx, h); err != nil {
		return err
	}
	p.mu.Lock()
	p.reverted = true
	p.mu.Unlock()

	return nil
}

// sample counts the timeline's calls in [w.Start, w.End).
func (p *PodCrashReplay) sample(w fault.ObservationWindow) (exercised, affected int64) {
	p.mu.Lock()
	z := p.zeroLocked()
	p.mu.Unlock()
	if z.IsZero() {
		return 0, 0
	}
	from, to := w.Start.Sub(z), w.End.Sub(z)
	for _, c := range p.Timeline.Calls {
		if c.Offset < from || c.Offset >= to {
			continue
		}
		exercised++
		if c.Failed {
			affected++
		}
	}

	return exercised, affected
}

func counts(exercised, affected int64) []fault.Observation {
	return []fault.Observation{
		{Signal: "exercised_ops", Value: exercised, Unit: fault.UnitCount},
		{Signal: "crashed_path_ops", Value: affected, Unit: fault.UnitCount},
	}
}

// ObserveEffect: OBSERVED iff a call in the window failed.
func (p *PodCrashReplay) ObserveEffect(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error) {
	_, ev, err := p.Inner.ObserveEffect(ctx, h, w)
	if err != nil {
		return "", ev, err
	}
	exercised, affected := p.sample(w)
	ev.Observations = counts(exercised, affected)
	if affected > 0 {
		return episode.EffectObserved, ev, nil
	}

	return episode.EffectNotObserved, ev, nil
}

// VerifyRecovery: RECOVERED iff the mutation is gone and the window's calls
// were exercised and none failed, exactly the live actuator's rule.
func (p *PodCrashReplay) VerifyRecovery(ctx context.Context, h fault.FaultHandle, w fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error) {
	_, ev, err := p.Inner.VerifyRecovery(ctx, h, w)
	if err != nil {
		return "", ev, err
	}
	exercised, affected := p.sample(w)
	p.mu.Lock()
	present := !p.reverted
	ev.ClearedAt = p.clearedAtLocked()
	p.mu.Unlock()
	ev.Observations = append(counts(exercised, affected), fault.Observation{Signal: "mutation_present", Value: b2i(present), Unit: fault.UnitBool})
	if p.VerifyHook != nil {
		p.mu.Lock()
		cleared := p.clearedAtLocked()
		after := 0
		switch {
		case p.controllerRead:
			p.afterController++
			after = p.afterController
		case !cleared.IsZero() && w.Start.Equal(cleared):
			p.controllerRead = true
		}
		p.mu.Unlock()
		if after > 0 {
			if o, hev, herr, ok := p.VerifyHook(after, w, ev); ok {
				return o, hev, herr
			}
		}
	}
	if !present && exercised > 0 && affected == 0 {
		return episode.RecoveryRecovered, ev, nil
	}

	return episode.RecoveryNotObserved, ev, nil
}

func b2i(b bool) int64 {
	if b {
		return 1
	}

	return 0
}
