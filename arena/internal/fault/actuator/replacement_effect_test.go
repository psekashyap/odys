package actuator

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// replacedResolver serves the fake target, but every Sample carries the
// control plane's account that the target instance was replaced.
type replacedResolver struct{ inner provider.Resolver }

func (r replacedResolver) Resolve(ctx context.Context, ref provider.Ref) (provider.Handle, error) {
	h, err := r.inner.Resolve(ctx, ref)
	if err != nil {
		return nil, err
	}

	return replacedHandle{h}, nil
}

type replacedHandle struct{ provider.Handle }

func (h replacedHandle) Sample(ctx context.Context, key provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	s, err := h.Handle.Sample(ctx, key, from, to)
	s.TargetReplaced = true

	return s, err
}

func signalValue(ev fault.Evidence, signal string) (int64, bool) {
	for _, o := range ev.Observations {
		if o.Signal == signal {
			return o.Value, true
		}
	}

	return 0, false
}

// TestPodCrashReplacementIsTheEffect: for F1 the Kubernetes plane showing the
// target pod terminated and replaced is the observed effect, with no failed
// call needed; for every other actuator plane replacement is not an effect.
func TestPodCrashReplacementIsTheEffect(t *testing.T) {
	for _, r := range Registrations() {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
			ctx := context.Background()
			ph := newFakeHandle(t, r)
			act := r.New(Env{Resolver: replacedResolver{ph.f}, Now: ph.now})
			h, err := act.Prepare(ctx, fault.FaultSpec{
				EpisodeID: "ep-1", FaultID: r.Definition.ID,
				IdempotencyKey: fault.IdempotencyKeyFor("ep-1", r.Definition.ID),
				Params:         defaultParams(r.Definition), Deadline: ph.now().Add(time.Minute),
			}, replacedHandle{ph.h})
			if err != nil {
				t.Fatal(err)
			}
			if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
				t.Fatalf("inject: %v %v", st, err)
			}

			// No traffic at all: no call can have failed.
			w := fault.ObservationWindow{Start: ph.now(), End: ph.now().Add(time.Second)}
			es, ev, err := act.ObserveEffect(ctx, h, w)
			if err != nil || ev.Validate() != nil {
				t.Fatalf("effect: %v %v", ev, err)
			}
			if affected, _ := signalValue(ev, r.Definition.AffectedSignal); affected != 0 {
				t.Fatalf("%s=%d, want 0 (no traffic)", r.Definition.AffectedSignal, affected)
			}
			replaced, recorded := signalValue(ev, SignalTargetPodReplaced)
			if r.Definition.ID == ActuatorPodCrash {
				if es != episode.EffectObserved {
					t.Fatalf("pod crash replaced by the plane, no failed call: %s, want %s", es, episode.EffectObserved)
				}
				if !recorded || replaced != 1 {
					t.Fatalf("pod crash effect evidence lacks %s=1: %+v", SignalTargetPodReplaced, ev.Observations)
				}

				return
			}
			if es != episode.EffectNotObserved {
				t.Fatalf("plane replacement is not %s's effect: %s, want %s", r.Definition.ID, es, episode.EffectNotObserved)
			}
			if recorded {
				t.Fatalf("%s records %s, only a replacement-is-effect actuator does", r.Definition.ID, SignalTargetPodReplaced)
			}
		})
	}
}

// TestPodCrashWithoutReplacementNeedsAFailedCall: without the plane's
// replacement a pod crash is still observed only through a failed call, and
// its evidence records target_pod_replaced=0.
func TestPodCrashWithoutReplacementNeedsAFailedCall(t *testing.T) {
	var r Registration
	for _, c := range Registrations() {
		if c.Definition.ID == ActuatorPodCrash {
			r = c
		}
	}
	if r.Definition.ID == "" {
		t.Fatal("F-POD-CRASH not registered")
	}
	ctx := context.Background()
	ph := newFakeHandle(t, r)
	act := r.New(Env{Resolver: ph.f, Now: ph.now})
	h, err := act.Prepare(ctx, fault.FaultSpec{
		EpisodeID: "ep-1", FaultID: r.Definition.ID,
		IdempotencyKey: fault.IdempotencyKeyFor("ep-1", r.Definition.ID),
		Params:         defaultParams(r.Definition), Deadline: ph.now().Add(time.Minute),
	}, ph.h)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %v %v", st, err)
	}
	w := fault.ObservationWindow{Start: ph.now(), End: ph.now().Add(time.Second)}
	es, ev, err := act.ObserveEffect(ctx, h, w)
	if err != nil || es != episode.EffectNotObserved {
		t.Fatalf("no replacement, no failed call: %v %v, want %s", es, err, episode.EffectNotObserved)
	}
	if v, recorded := signalValue(ev, SignalTargetPodReplaced); !recorded || v != 0 {
		t.Fatalf("evidence lacks %s=0: %+v", SignalTargetPodReplaced, ev.Observations)
	}
	ph.f.Exercise(ph.h.Ref(), 3)
	ph.clock.add(time.Millisecond)
	w = fault.ObservationWindow{Start: ph.clock.start, End: ph.now().Add(time.Second)}
	if es, _, err := act.ObserveEffect(ctx, h, w); err != nil || es != episode.EffectObserved {
		t.Fatalf("failed calls, no replacement: %v %v, want %s", es, err, episode.EffectObserved)
	}
}
