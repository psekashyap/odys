package live

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// A runtime intervention lives in one pod's process. For a
// configured pod, an earlier version read the pod's UID once at Resolve and, when that read
// failed, kept a handle whose every answer carried an empty identity while
// Apply still claimed it known: the shape of a durable mutation. Neither the
// controller's replacement check nor qualification's continuity check can
// see a replacement through that.

// v7PodLookups fails `kubectl get pod`: the next failNext calls, or every
// call while down. Exec into the pod keeps working.
type v7PodLookups struct {
	kubectl.Runner
	failNext atomic.Int32
	down     atomic.Bool
}

func (f *v7PodLookups) Run(ctx context.Context, args ...string) (kubectl.Result, error) {
	if len(args) > 2 && args[0] == "get" && args[1] == "pod" && (f.down.Load() || f.failNext.Add(-1) >= 0) {
		return kubectl.Result{}, errors.New("transient apiserver error")
	}

	return f.Runner.Run(ctx, args...)
}

func withPodLookups(t *testing.T, r *Resolver, base kubectl.Runner) *v7PodLookups {
	t.Helper()
	f := &v7PodLookups{Runner: base}
	kube, err := kubectl.New(f)
	if err != nil {
		t.Fatal(err)
	}
	r.kube = kube

	return f
}

// replacePod stands for the configured pod being recreated under the same
// name (a StatefulSet pod): a new UID and, when fresh, a new process with
// an empty intervention registry.
func (c *cluster) replacePod(name string, fresh bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.seq++
	for _, p := range c.pods {
		if p.name == name {
			p.uid = fmt.Sprintf("uid-%d", c.seq)
			if fresh {
				c.registries[name] = intervention.NewRegistry(c.clk.now)
			}

			return p.uid
		}
	}

	return ""
}

// instanceTarget is one instance-bound handle kind under test.
type instanceTarget struct {
	ref      provider.Ref
	pod      string
	mutation func(w *world, key string) provider.Mutation
	// setup builds the world and its resolver, and returns the runner
	// beneath the resolver's kubectl adapter.
	setup func(t *testing.T) (*world, *Resolver, kubectl.Runner)
}

func instanceTargets() map[string]instanceTarget {
	plain := func(t *testing.T) (*world, *Resolver, kubectl.Runner) {
		w := newWorld()

		return w, w.resolver(), w.k
	}

	return map[string]instanceTarget{
		"workload control": {ref: refCtl, pod: "svc-a-0", mutation: latencyMutation, setup: plain},
		"redis slot": {ref: refRedis, pod: "svc-a-0", setup: plain, mutation: func(w *world, key string) provider.Mutation {
			return provider.Mutation{Key: provider.MutationKey(key), Operation: "redis.latency", Params: map[string]int64{"latency_ms": 100}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)}
		}},
		"kafka consumer": {ref: refKafka, pod: kafkaPod,
			mutation: func(_ *world, key string) provider.Mutation {
				return provider.Mutation{Key: provider.MutationKey(key), Operation: OperationKafkaFetchPause, Params: map[string]int64{"partition": -1}, Expiry: provider.ExpiryNone}
			},
			setup: func(t *testing.T) (*world, *Resolver, kubectl.Runner) {
				w, node, r := kafkaWorld(t)

				return w, r, router{base: w.k, node: node}
			}},
	}
}

func requireIdentity(t *testing.T, what, got, want string) {
	t.Helper()
	if got == "" || got != want {
		t.Fatalf("%s identity %q, want %q", what, got, want)
	}
}

// 1, 5. Normal resolution: every answer carries the pod's UID, and a stable
// pod keeps it.
func TestR3InstanceHandlesCarryTheirIdentityOnEveryAnswer(t *testing.T) {
	for name, it := range instanceTargets() {
		it := it
		t.Run(name, func(t *testing.T) {
			w, r, _ := it.setup(t)
			ctx := context.Background()
			want := w.k.podUID(it.pod)
			h, err := r.Resolve(ctx, it.ref)
			if err != nil {
				t.Fatal(err)
			}
			m := it.mutation(w, "ep-r3/stable")
			a, err := h.Apply(ctx, m)
			if err != nil {
				t.Fatal(err)
			}
			if !a.TargetIdentityKnown {
				t.Fatal("instance-bound Apply did not claim its identity known")
			}
			requireIdentity(t, "apply", a.TargetIdentity, want)
			in, err := h.Inspect(ctx, m.Key)
			if err != nil || in.Presence != provider.Present {
				t.Fatalf("inspect: %+v %v", in, err)
			}
			requireIdentity(t, "inspect", in.TargetIdentity, want)
			w.clk.advance(time.Second)
			s, err := h.Sample(ctx, m.Key, w.clk.now().Add(-time.Second), w.clk.now())
			if err != nil {
				t.Fatal(err)
			}
			requireIdentity(t, "sample", s.TargetIdentity, want)
		})
	}
}

// 2. A transient pod lookup failure at Resolve is not an identity: the
// handle reads it again at the mutation boundary.
func TestR3TransientPodLookupFailureAtResolveIsReadAgain(t *testing.T) {
	for name, it := range instanceTargets() {
		it := it
		t.Run(name, func(t *testing.T) {
			w, r, base := it.setup(t)
			ctx := context.Background()
			want := w.k.podUID(it.pod)
			f := withPodLookups(t, r, base)
			f.failNext.Store(1)
			h, err := r.Resolve(ctx, it.ref)
			if err != nil {
				t.Fatal(err)
			}
			a, err := h.Apply(ctx, it.mutation(w, "ep-r3/flaky"))
			if err != nil {
				t.Fatal(err)
			}
			if a.TargetIdentityKnown && a.TargetIdentity == "" {
				t.Fatal("instance-bound Apply claimed an empty identity known")
			}
			requireIdentity(t, "apply", a.TargetIdentity, want)
		})
	}
}

// 2. A pod whose identity cannot be read is never mutated, and is never
// described without an identity; removal still works.
func TestR3UnreadablePodIdentityRefusesToAnswer(t *testing.T) {
	for name, it := range instanceTargets() {
		it := it
		t.Run(name, func(t *testing.T) {
			w, r, base := it.setup(t)
			ctx := context.Background()
			f := withPodLookups(t, r, base)
			f.down.Store(true)
			h, err := r.Resolve(ctx, it.ref)
			if err != nil {
				t.Fatalf("a configured pod still resolves, as V6 allowed: %v", err)
			}
			m := it.mutation(w, "ep-r3/unreadable")
			a, err := h.Apply(ctx, m)
			if !provider.ErrUnreachable.Is(err) {
				t.Fatalf("apply without an identity: %+v %v, want UNREACHABLE", a, err)
			}
			if in, err := h.Inspect(ctx, m.Key); !provider.ErrUnreachable.Is(err) {
				t.Fatalf("inspect without an identity: %+v %v, want UNREACHABLE", in, err)
			}
			w.clk.advance(time.Second)
			if s, err := h.Sample(ctx, m.Key, w.clk.now().Add(-time.Second), w.clk.now()); !provider.ErrUnreachable.Is(err) {
				t.Fatalf("sample without an identity: %+v %v, want UNREACHABLE", s, err)
			}
			if _, err := h.Revert(ctx, m.Key); err != nil {
				t.Fatalf("removal must not depend on identity: %v", err)
			}

			f.down.Store(false)
			if in, err := h.Inspect(ctx, m.Key); err != nil || in.Applied || in.Presence != provider.Absent {
				t.Fatalf("a mutation landed on a pod whose identity was unknown: %+v %v", in, err)
			}
		})
	}
}

// 3. A configured pod recreated under the same name is a different
// instance, and every later answer says so, even when the identity read at
// Resolve failed.
func TestR3ConfiguredPodReplacementIsVisible(t *testing.T) {
	for name, it := range instanceTargets() {
		if it.ref == refKafka {
			continue // the Kafka pause lives in the node, not the pod registry
		}
		it := it
		t.Run(name, func(t *testing.T) {
			w, r, base := it.setup(t)
			ctx := context.Background()
			h, err := r.Resolve(ctx, it.ref)
			if err != nil {
				t.Fatal(err)
			}
			m := it.mutation(w, "ep-r3/replaced")
			a, err := h.Apply(ctx, m)
			if err != nil {
				t.Fatal(err)
			}

			next := w.k.replacePod(it.pod, true)
			f := withPodLookups(t, r, base)
			f.failNext.Store(1)
			h2, err := r.Resolve(ctx, it.ref)
			if err != nil {
				t.Fatal(err)
			}
			in, err := h2.Inspect(ctx, m.Key)
			if err != nil {
				t.Fatal(err)
			}
			requireIdentity(t, "inspect after replacement", in.TargetIdentity, next)
			if in.TargetIdentity == a.TargetIdentity {
				t.Fatal("the replacement answered with the mutated instance's identity")
			}
		})
	}
}

// flakyAtResolve makes the pod lookup of every Resolve fail once.
type flakyAtResolve struct {
	*Resolver
	f *v7PodLookups
}

func (x flakyAtResolve) Resolve(ctx context.Context, ref provider.Ref) (provider.Handle, error) {
	x.f.failNext.Store(1)

	return x.Resolver.Resolve(ctx, ref)
}

// 4. Qualification holds every answer to the identity at the Apply
// boundary. With the Resolve-time lookup failing, the earlier version's boundary identity was
// empty-but-known, and evidence from a different instance passed.
func TestR3QualificationDetectsContinuityBreakAfterTransientLookup(t *testing.T) {
	for name, replace := range map[string]bool{"stable pod": false, "pod replaced": true} {
		replace := replace
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			r := w.resolver()
			flaky := flakyAtResolve{Resolver: r, f: withPodLookups(t, r, w.k)}
			reg := fault.NewRegistry()
			if err := actuator.RegisterAll(reg, actuator.Env{Resolver: flaky, Now: w.clk.now}); err != nil {
				t.Fatal(err)
			}
			env, err := r.QualificationEnv(actuator.ActuatorServiceLatency, reg)
			if err != nil {
				t.Fatal(err)
			}
			env.Resolver = flaky
			traffic := env.Traffic
			env.Traffic = func(ctx context.Context, phase actuator.Phase) error {
				if replace && phase == actuator.PhaseFaulted {
					// A different instance, whose answers would otherwise
					// look like the fault's own.
					w.k.replacePod("svc-a-0", false)
				}

				return traffic(ctx, phase)
			}
			rep, err := actuator.Qualify(context.Background(), actuator.ActuatorServiceLatency, env)
			if !replace {
				if err != nil || !rep.Passed {
					t.Fatalf("stable pod: %v", err)
				}

				return
			}
			if err == nil || rep.Passed || !strings.Contains(err.Error(), "not continuous with Apply") {
				t.Fatalf("replaced pod qualified: passed=%v err=%v", rep.Passed, err)
			}
		})
	}
}

func (c *cluster) podUID(name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if p.name == name {
			return p.uid
		}
	}

	return ""
}
