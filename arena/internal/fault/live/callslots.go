package live

import (
	"context"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

var _ provider.CallSlotCounter = (*Resolver)(nil)

// ObserveCallSlots reads the in-pod call counters of explicit (caller, call
// slot) pairs of the bound episode world over [from, to) (C14-COMPOUND DC-1
// edge reads: X's callers, the X->Y edge, Y's callers). It is the F01
// workload observer's read, per slot instead of summed: read-only, every
// caller's Ready pods, fail closed (a caller with no Ready pod, an
// unreadable caller or a slot outside the world's call map is an error,
// never a smaller count). via must be an episode-scoped Kubernetes target
// of this world; its container is the one every world service runs.
func (r *Resolver) ObserveCallSlots(ctx context.Context, via provider.Ref, slots []provider.CallSlotRef, from, to time.Time) ([]provider.CallSlotCount, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if from.IsZero() || !to.After(from) {
		return nil, fmt.Errorf("live: call-slot window must be a non-empty absolute interval")
	}
	ep := r.boundEpisode()
	t, ok := r.cfg.Targets[via]
	if ep == nil || !ok || t.Scope != ScopeEpisode || t.Kind != provider.KindKubernetes || t.Container == "" {
		return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: via, Detail: "call slots are read through a bound episode kubernetes target"}
	}
	known := map[callerSlot]bool{}
	for _, cs := range ep.callers {
		for _, c := range cs {
			known[c] = true
		}
	}
	out := make([]provider.CallSlotCount, 0, len(slots))
	for _, s := range slots {
		c := callerSlot{service: s.Service, slot: s.Slot}
		if !known[c] {
			return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: via, Detail: "slot " + s.Service + "/" + s.Slot + " is not a synchronous call slot of the world"}
		}
		o := workloadObserver{ref: via, kube: r.kube, namespace: ep.namespace, container: t.Container, callers: []callerSlot{c}}
		sample, err := o.sample(ctx, from, to)
		if err != nil {
			return nil, err
		}
		out = append(out, provider.CallSlotCount{Service: s.Service, Slot: s.Slot, Exercised: sample.Exercised, Failed: sample.Affected})
	}

	return out, nil
}
