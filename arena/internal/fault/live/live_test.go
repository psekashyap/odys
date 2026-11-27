package live

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

var allActuators = []string{
	actuator.ActuatorPodCrash, actuator.ActuatorServiceLatency, actuator.ActuatorErrorRate,
	actuator.ActuatorPostgresLock, actuator.ActuatorRedisLatency, actuator.ActuatorBadDeploy,
}

// TestEveryLiveHarnessRunsThroughTheRealResolver runs all six exact-ID
// harnesses over the real live.Resolver and real handles. Only the kubectl
// process and the pgx pool are simulated beneath them.
func TestEveryLiveHarnessRunsThroughTheRealResolver(t *testing.T) {
	for _, id := range allActuators {
		id := id
		t.Run(id, func(t *testing.T) {
			w := newWorld()
			r := w.resolver()

			rep, err := RunQualification(context.Background(), id, r)
			if err != nil || !rep.Passed {
				t.Fatalf("harness: %v\n%+v", err, rep)
			}

			var names []string
			for _, s := range rep.Steps {
				names = append(names, s.Name)
			}
			want := []string{actuator.StepPrepare, actuator.StepInject, actuator.StepObserveActuation, actuator.StepObserveEffect, actuator.StepRecover, actuator.StepVerifyRecovery}
			if strings.Join(names, ",") != strings.Join(want, ",") {
				t.Fatalf("steps %v", names)
			}

			// The handle came from the real resolver, not a fake world.
			h, err := r.Resolve(context.Background(), w.cfg.Qualify[id])
			if err != nil {
				t.Fatal(err)
			}
			switch h.(type) {
			case *kubeHandle, *controlHandle, *pgHandle:
			default:
				t.Fatalf("resolved %T", h)
			}
		})
	}
}

func TestLiveWiringHasNoFakeProvider(t *testing.T) {
	for _, name := range []string{"config.go", "control.go", "env.go", "kube.go", "ledger.go", "postgres.go", "resolver.go", "run.go"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, banned := range []string{"provider.NewFake", "provider.Fake", "controlstate.Fake", "k8s.io", "pgxpool", "go-redis", "database/sql"} {
			if strings.Contains(s, banned) {
				t.Errorf("%s references %s", name, banned)
			}
		}
	}
	// The only Kubernetes and Postgres access is the shared adapter and the
	// existing backend.
	var _ kubectl.Runner = kubectl.ExecRunner{}
	deps := ProductionDeps(func(string) string { return "" })
	runner, ok := deps.Kubectl.(kubectl.ExecRunner)
	if !ok || !runner.RequireExplicitContext {
		t.Fatalf("production kubectl runner must be the shared ExecRunner requiring an explicit context: %T", deps.Kubectl)
	}
	if deps.OpenPostgres == nil {
		t.Fatal("production wiring lacks the existing pgx backend opener")
	}
}

func TestMissingConfigurationIsTheOnlyReasonToSkip(t *testing.T) {
	none := func(string) string { return "" }
	if _, err := NewResolverFromEnv(none); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("no env: %v", err)
	}
	onlyFile := func(k string) string {
		if k == EnvTargets {
			return "/nonexistent.json"
		}

		return ""
	}
	if _, err := NewResolverFromEnv(onlyFile); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("missing kube context must be a configuration gap: %v", err)
	}

	// Supplied-but-broken configuration is a real failure, never a skip.
	broken := func(k string) string {
		switch k {
		case EnvTargets:
			return "/nonexistent.json"
		case EnvKubeContext:
			return "kind-arena"
		}

		return ""
	}
	if _, err := NewResolverFromEnv(broken); err == nil || errors.Is(err, ErrNotConfigured) {
		t.Fatalf("unreadable config file must fail, got %v", err)
	}
	if _, err := LoadConfig(strings.NewReader(`{"targets":{},"qualify":{},"extra":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := LoadConfig(strings.NewReader(`{"targets":{"pg/main":{"kind":"postgresql","postgres_dsn_env":"postgres://u:p@h/db"}},"qualify":{}}`)); err == nil {
		t.Fatal("a DSN was accepted where only an environment variable name is allowed")
	}
	if _, err := LoadConfig(strings.NewReader(`{"targets":{},"qualify":{"F-POD-CRASH":"nope/x"}}`)); err == nil {
		t.Fatal("qualify mapping to an unknown target accepted")
	}

	w := newWorld()
	delete(w.cfg.Qualify, "F-POD-CRASH")
	if _, err := w.resolver().QualificationEnv("F-POD-CRASH", fault.NewRegistry()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("unmapped actuator: %v", err)
	}
}

func TestExactIDGateStillEnforcedAndNothingQualified(t *testing.T) {
	w := newWorld()
	r := w.resolver()

	// An unregistered actuator cannot be run: the harness has no way around
	// the registry.
	env, err := r.QualificationEnv("F-POD-CRASH", fault.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := actuator.Qualify(context.Background(), "F-POD-CRASH", env); !errors.Is(err, fault.ErrUnknownActuator) {
		t.Fatalf("unregistered: %v", err)
	}

	reg := fault.NewRegistry()
	if err := actuator.RegisterAll(reg, actuator.Env{Resolver: r, Now: w.clk.now}); err != nil {
		t.Fatal(err)
	}
	// All harnesses share this one world, and F1 deletes the pod the
	// runtime-control targets are configured on. A handle on a pod that no
	// longer exists has no identity and fails closed (R3), so F1 goes last.
	ids := append([]string(nil), allActuators[1:]...)
	ids = append(ids, allActuators[0])
	for _, id := range ids {
		env, _ := r.QualificationEnv(id, reg)
		if rep, err := actuator.Qualify(context.Background(), id, env); err != nil || !rep.Passed {
			t.Fatalf("%s: %v", id, err)
		}
		if d, _ := reg.Descriptor(id); d.Qualification != fault.ContractVerified {
			t.Errorf("%s state %s after a passing run", id, d.Qualification)
		}
		if _, err := reg.SelectForEpisode(id); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Errorf("%s selectable for an episode: %v", id, err)
		}
	}
	if ids := reg.QualifiedIDs(); len(ids) != 0 {
		t.Fatalf("qualified: %v", ids)
	}
}

// ---- F1 ----

func podCrashMutation(key string) provider.Mutation {
	return provider.Mutation{Key: provider.MutationKey(key), Operation: opPodCrash, Params: map[string]int64{"pod_count": 1}, Expiry: provider.ExpiryNone}
}

func TestF1ExactPodDeletionReplacementVerifiedAndIdempotent(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refKube)
	m := podCrashMutation("ep1/F-POD-CRASH")

	first, err := h.Apply(ctx, m)
	if err != nil || !first.Created {
		t.Fatalf("apply: %+v %v", first, err)
	}
	// A restarted controller retries Inject.
	h2, _ := w.resolver().Resolve(ctx, refKube)
	again, err := h2.Apply(ctx, m)
	if err != nil || again.Created {
		t.Fatalf("duplicate apply: %+v %v", again, err)
	}

	if n := w.k.countCalls("delete pod"); n != 1 {
		t.Fatalf("%d deletions", n)
	}
	for _, c := range w.k.calls {
		if c[0] == "delete" && strings.Join(c, " ") != "delete pod svc-a-0 -n arena-w1 --wait=false" {
			t.Fatalf("not the exact intended pod: %v", c)
		}
	}

	in, _ := h.Inspect(ctx, m.Key)
	if in.Presence != provider.Present || !in.Applied {
		t.Fatalf("landed crash not reported present: %+v", in)
	}

	// Recovery verifies a Ready replacement (the simulated controller only
	// catches up while we poll), and repeating it is a no-op.
	res, err := h2.Revert(ctx, m.Key)
	if err != nil || !res.Removed {
		t.Fatalf("revert: %+v %v", res, err)
	}
	if w.k.countCalls("get pods") == 0 {
		t.Fatal("replacement was never verified")
	}
	writes := w.k.countCalls("annotate")
	res, err = h.Revert(ctx, m.Key)
	if err != nil || res.Removed || w.k.countCalls("annotate") != writes {
		t.Fatalf("duplicate revert: %+v %v", res, err)
	}
	if in, _ := h.Inspect(ctx, m.Key); in.Presence != provider.Absent || in.Cause != provider.ClearedByRevert {
		t.Fatalf("after recovery: %+v", in)
	}

	// A stale retry never crashes a second pod.
	if r, err := h.Apply(ctx, m); err != nil || r.Created || w.k.countCalls("delete pod") != 1 {
		t.Fatalf("stale retry: %+v %v", r, err)
	}
}

func TestF1ReplacementNotReadyIsNotRecovered(t *testing.T) {
	w := newWorld()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r := w.resolver()
	r.deps.Sleep = func(_ context.Context, d time.Duration) error { w.clk.advance(d); return nil } // never becomes ready
	h, _ := r.Resolve(ctx, refKube)
	m := podCrashMutation("ep1/F-POD-CRASH")
	_, _ = h.Apply(ctx, m)

	res, err := h.Revert(ctx, m.Key)
	if err != nil || res.Removed {
		t.Fatalf("recovery claimed without a ready replacement: %+v %v", res, err)
	}
	if in, _ := h.Inspect(ctx, m.Key); in.Presence != provider.Present {
		t.Fatalf("%+v", in)
	}
}

func TestF1RefusesWrongTargetsAndMissingPod(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refKube)

	bad := podCrashMutation("k1")
	bad.Params = map[string]int64{"pod_count": 2}
	if _, err := h.Apply(ctx, bad); !errors.Is(err, provider.ErrInvalidMutation) {
		t.Fatalf("pod_count 2: %v", err)
	}
	w.cfg.Targets[refKube] = func() Target { t := w.cfg.Targets[refKube]; t.Pod = "ghost-pod"; return t }()
	h, _ = w.resolver().Resolve(ctx, refKube)
	if _, err := h.Apply(ctx, podCrashMutation("k2")); !errors.Is(err, provider.ErrInvalidMutation) {
		t.Fatalf("missing pod: %v", err)
	}
	if w.k.countCalls("delete") != 0 {
		t.Fatal("deleted something despite refusing")
	}
}

// ---- F6 ----

func imageSwap(key string) provider.Mutation {
	return provider.Mutation{Key: provider.MutationKey(key), Operation: opImageSwap, Params: map[string]int64{"bad_variant": 1, "restore_on_recover": 1}, Expiry: provider.ExpiryNone}
}

func TestF6CapturesExactGoodImageAndRestoresExactlyThat(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refKube)
	m := imageSwap("ep1/F-BAD-DEPLOY")

	if r, err := h.Apply(ctx, m); err != nil || !r.Created {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if w.k.currentImage() != badImage {
		t.Fatalf("bad image not applied: %s", w.k.currentImage())
	}
	// The exact good image is journaled target-side; the persisted handle
	// pieces (key, params) carry no image at all.
	joined := ""
	for _, v := range w.k.annotations {
		joined += v
	}
	if !strings.Contains(joined, goodImage) {
		t.Fatalf("good image not captured: %s", joined)
	}
	for k := range m.Params {
		if strings.Contains(k, "image") {
			t.Fatalf("image identity leaked into params: %v", m.Params)
		}
	}

	// Duplicate apply from a fresh process: one swap only.
	h2, _ := w.resolver().Resolve(ctx, refKube)
	if r, err := h2.Apply(ctx, m); err != nil || r.Created || w.k.countCalls("set image") != 1 {
		t.Fatalf("duplicate apply: %+v %v (%d set image)", r, err, w.k.countCalls("set image"))
	}
	if in, _ := h2.Inspect(ctx, m.Key); in.Presence != provider.Present {
		t.Fatalf("regression not present: %+v", in)
	}

	// Restart reconciliation: a third fresh process restores from the journal.
	h3, _ := w.resolver().Resolve(ctx, refKube)
	if r, err := h3.Revert(ctx, m.Key); err != nil || !r.Removed {
		t.Fatalf("revert: %+v %v", r, err)
	}
	if w.k.currentImage() != goodImage {
		t.Fatalf("restored %q, want exactly %q", w.k.currentImage(), goodImage)
	}
	sets := w.k.countCalls("set image")
	if r, err := h.Revert(ctx, m.Key); err != nil || r.Removed || w.k.countCalls("set image") != sets {
		t.Fatalf("duplicate recovery: %+v %v", r, err)
	}
	// Stale Apply after restoration must not re-inject.
	if r, err := h.Apply(ctx, m); err != nil || r.Created || w.k.currentImage() != goodImage {
		t.Fatalf("stale apply re-injected: %+v %v %s", r, err, w.k.currentImage())
	}
}

func TestF6CompletesAnInterruptedSwapWithoutASecondOne(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refKube)
	m := imageSwap("ep1/F-BAD-DEPLOY")
	_, _ = h.Apply(ctx, m)
	w.k.images[testContainer] = goodImage // crash between journal and set image: image is still good

	r, err := h.Apply(ctx, m)
	if err != nil || r.Created || w.k.currentImage() != badImage {
		t.Fatalf("interrupted swap not completed: %+v %v %s", r, err, w.k.currentImage())
	}
}

func TestF6RejectsUnregisteredVariantAndNeverTouchesOtherContainers(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refKube)
	m := imageSwap("k1")
	m.Params["bad_variant"] = 9
	if _, err := h.Apply(ctx, m); !errors.Is(err, provider.ErrInvalidMutation) || w.k.countCalls("set image") != 0 {
		t.Fatalf("%v", err)
	}
	for _, c := range w.k.calls {
		if c[0] == "set" && !strings.HasPrefix(strings.Join(c, " "), "set image deployment/svc-a arena=") {
			t.Fatalf("unexpected target: %v", c)
		}
	}
}

// ---- F2 / F3 / F5 ----

func latencyMutation(w *world, key string) provider.Mutation {
	return provider.Mutation{Key: provider.MutationKey(key), Operation: "workload.latency", Params: map[string]int64{"latency_ms": 100}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)}
}

func TestControlHandleUsesOnlyTheControlCommandWithNoShell(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refCtl)
	if _, err := h.Apply(ctx, latencyMutation(w, "k1")); err != nil {
		t.Fatal(err)
	}
	_, _ = h.Inspect(ctx, "k1")
	_, _ = h.Revert(ctx, "k1")

	// Resolving a runtime-control target first reads the pod, so that every
	// answer can carry the identity of the instance that gave it
	// (DB5-010). Everything after that is the control command itself.
	var execs [][]string
	for _, c := range w.k.calls {
		if c[0] == "exec" {
			execs = append(execs, c)

			continue
		}
		if c[0] != "get" || c[1] != "pod" {
			t.Fatalf("unexpected kubectl call: %v", c)
		}
	}
	if len(execs) != 3 {
		t.Fatalf("%d control calls", len(execs))
	}
	for i, action := range []string{"apply", "inspect", "remove"} {
		c := execs[i]
		if c[0] != "exec" || c[6] != "--" && c[5] != "--" {
			t.Fatalf("not an exec: %v", c)
		}
		joined := strings.Join(c, " ")
		if !strings.Contains(joined, "-- /arena-node control "+action+" {") {
			t.Errorf("call %d: %s", i, joined)
		}
		for _, banned := range []string{" sh ", " bash", "-c ", "curl", "wget"} {
			if strings.Contains(strings.Replace(joined, "-c arena", "", 1), banned) {
				t.Errorf("call %d uses %q: %s", i, banned, joined)
			}
		}
	}
}

func TestControlSelfExpiryNeedsNoController(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refCtl)
	m := latencyMutation(w, "k1")
	if r, err := h.Apply(ctx, m); err != nil || !r.Created {
		t.Fatalf("%+v %v", r, err)
	}

	// Duplicate apply from a fresh process returns the existing intervention.
	h2, _ := w.resolver().Resolve(ctx, refCtl)
	if r, err := h2.Apply(ctx, m); err != nil || r.Created {
		t.Fatalf("duplicate: %+v %v", r, err)
	}
	if in, _ := h2.Inspect(ctx, m.Key); in.Presence != provider.Present {
		t.Fatalf("%+v", in)
	}

	w.clk.advance(2 * time.Minute) // the controller is gone; the deadline passes
	in, err := h2.Inspect(ctx, m.Key)
	if err != nil || in.Presence != provider.Absent || in.Cause != provider.ClearedByTargetTTL {
		t.Fatalf("expiry: %+v %v", in, err)
	}
	if r, err := h2.Revert(ctx, m.Key); err != nil || r.Removed {
		t.Fatalf("revert after self-expiry must be a no-op: %+v %v", r, err)
	}
	// A stale retry after the deadline cannot re-inject.
	if _, err := h2.Apply(ctx, m); err != nil {
		var pe *provider.Error
		if !errors.As(err, &pe) {
			t.Fatal(err)
		}
	}
	if in, _ := h2.Inspect(ctx, m.Key); in.Presence == provider.Present {
		t.Fatal("stale apply re-injected")
	}
}

func TestControlRejectsWrongExpiryOperationsAndConflicts(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refCtl)

	m := latencyMutation(w, "k1")
	m.Expiry, m.ExpiresAt = provider.ExpiryNone, time.Time{}
	if _, err := h.Apply(ctx, m); !errors.Is(err, provider.ErrInvalidMutation) {
		t.Errorf("non-self-expiring mutation accepted: %v", err)
	}
	m = latencyMutation(w, "k1")
	m.Operation = "workload.run_command"
	if _, err := h.Apply(ctx, m); !errors.Is(err, provider.ErrInvalidMutation) {
		t.Errorf("operation outside the allowlist: %v", err)
	}
	if _, err := h.Apply(ctx, latencyMutation(w, "k1")); err != nil {
		t.Fatal(err)
	}
	diff := latencyMutation(w, "k1")
	diff.Params["latency_ms"] = 999
	if _, err := h.Apply(ctx, diff); !errors.Is(err, provider.ErrKeyConflict) {
		t.Errorf("same key different spec: %v", err)
	}
	if _, err := h.Apply(ctx, latencyMutation(w, "k2")); !errors.Is(err, provider.ErrKeyConflict) {
		t.Errorf("second concurrent intervention on the operation: %v", err)
	}
}

func TestDisabledControlIsUnreachableNotSuccess(t *testing.T) {
	w := newWorld()
	w.k.controlOn = false
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refCtl)

	if _, err := h.Apply(ctx, latencyMutation(w, "k1")); !errors.Is(err, provider.ErrUnreachable) {
		t.Fatalf("apply: %v", err)
	}
	if _, err := h.Inspect(ctx, "k1"); !errors.Is(err, provider.ErrUnreachable) {
		t.Fatalf("inspect: %v", err)
	}
}

func TestF5TargetsOnlyItsLocalSlotAndLeaksNoMapping(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	r := w.resolver()
	ph, _ := r.Resolve(ctx, refRedis)
	act := actuator.Registrations()[4].New(actuator.Env{Resolver: r, Now: w.clk.now})

	h, err := act.Prepare(ctx, fault.FaultSpec{
		EpisodeID: "ep1", FaultID: actuator.ActuatorRedisLatency, IdempotencyKey: fault.IdempotencyKeyFor("ep1", actuator.ActuatorRedisLatency),
		Params: map[string]int64{"latency_ms": 100}, Deadline: w.clk.now().Add(time.Minute),
	}, ph)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing persisted names the slot or the real resource.
	persisted := string(h.ProviderRef) + string(h.IdempotencyKey)
	for k := range h.Params {
		persisted += k
	}
	if strings.Contains(persisted, "d0") || strings.Contains(strings.ToLower(persisted), "redis.internal") {
		t.Fatalf("handle leaks the private slot mapping: %s", persisted)
	}
	if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %v %v", st, err)
	}

	reg := w.k.registry("svc-a-0")
	if d := reg.Datastore("d1"); d != 0 {
		t.Fatalf("other slot delayed %v", d)
	}
	if d := reg.Datastore("d0"); d != 100*time.Millisecond {
		t.Fatalf("targeted slot delay %v", d)
	}
	if d := reg.Request("x"); d.Delay != 0 {
		t.Fatal("F5 delayed ordinary business requests, which is F2's surface")
	}

	// Evidence describes client-path latency and only client-path latency.
	w.clk.advance(time.Second)
	reg.Datastore("d0")
	es, ev, err := act.ObserveEffect(ctx, h, fault.ObservationWindow{Start: w.clk.now().Add(-time.Minute), End: w.clk.now().Add(time.Second)})
	if err != nil || es != episode.EffectObserved {
		t.Fatalf("%v %v", es, err)
	}
	found := false
	for _, o := range ev.Observations {
		if o.Signal == "client_path_delayed_ops" {
			found = true
		}
		if strings.Contains(o.Signal, "redis_server") {
			t.Errorf("evidence claims a Redis server effect: %s", o.Signal)
		}
	}
	if !found {
		t.Fatalf("no client-path evidence: %+v", ev.Observations)
	}
}

// ---- F4 ----

func lockMutation(w *world, key string, holdMs int64) provider.Mutation {
	return provider.Mutation{Key: provider.MutationKey(key), Operation: "postgres.held_lock", Params: map[string]int64{"hold_ms": holdMs, "lock_rows": 1}, Expiry: provider.ExpiryTargetNative, ExpiresAt: w.clk.now().Add(time.Minute)}
}

func TestF4HeldLockIsOneBoundedSessionAndRecoversIdempotently(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, err := w.resolver().Resolve(ctx, refPG)
	if err != nil {
		t.Fatal(err)
	}
	m := lockMutation(w, "ep1/F-PG-LOCK-CONTENTION", 30000)

	if r, err := h.Apply(ctx, m); err != nil || !r.Created {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := h.Apply(ctx, m); err != nil || r.Created || w.pg.starts != 1 {
		t.Fatalf("duplicate apply: %+v %v starts=%d", r, err, w.pg.starts)
	}
	if in, _ := h.Inspect(ctx, m.Key); in.Presence != provider.Present || !in.Applied {
		t.Fatalf("%+v", in)
	}

	if r, err := h.Revert(ctx, m.Key); err != nil || !r.Removed {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := h.Revert(ctx, m.Key); err != nil || r.Removed {
		t.Fatalf("duplicate recovery: %+v %v", r, err)
	}
	if in, _ := h.Inspect(ctx, m.Key); in.Presence != provider.Absent || in.Cause != provider.ClearedByRevert {
		t.Fatalf("%+v", in)
	}
	if r, err := h.Apply(ctx, m); err != nil || r.Created {
		t.Fatalf("stale retry re-held the lock: %+v %v", r, err)
	}
}

func TestF4HoldIsBoundedByTheFaultDeadlineAndSelfReleases(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refPG)
	m := lockMutation(w, "k1", 300000) // asks for 5m, deadline is 1m
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	if end := w.pg.holds["k1"]; end.After(m.ExpiresAt) {
		t.Fatalf("hold outlives the deadline: %v > %v", end, m.ExpiresAt)
	}
	w.clk.advance(2 * time.Minute)
	if in, _ := h.Inspect(ctx, "k1"); in.Presence != provider.Absent || in.Cause != provider.ClearedByTargetTTL {
		t.Fatalf("hold did not self-release: %+v", in)
	}
}

func TestF4FailurePathsAndContention(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	h, _ := w.resolver().Resolve(ctx, refPG)

	m := lockMutation(w, "k1", 30000)
	m.Operation = "postgres.deadlock"
	if _, err := h.Apply(ctx, m); !errors.Is(err, provider.ErrInvalidMutation) {
		t.Fatalf("deadlock-like operation accepted: %v", err)
	}
	m = lockMutation(w, "k1", 30000)
	m.Expiry, m.ExpiresAt = provider.ExpiryNone, time.Time{}
	if _, err := h.Apply(ctx, m); !errors.Is(err, provider.ErrInvalidMutation) {
		t.Fatalf("non-native expiry accepted: %v", err)
	}

	// The contender waits exactly while the lock is held.
	if c, _ := w.pg.locker().ContendRowLock(ctx, 1, time.Second); !c.Acquired || c.Waited != 0 {
		t.Fatalf("waited with nothing held: %+v", c)
	}
	_, _ = h.Apply(ctx, lockMutation(w, "k2", 30000))
	if c, _ := w.pg.locker().ContendRowLock(ctx, 1, time.Second); c.Acquired || c.Waited != time.Second {
		t.Fatalf("contender did not wait behind the held lock: %+v", c)
	}

	// Database down maps to UNREACHABLE, never success.
	w.pg.down = true
	if _, err := h.Inspect(ctx, "k2"); !errors.Is(err, provider.ErrUnreachable) {
		t.Fatalf("inspect: %v", err)
	}
	if _, err := h.Revert(ctx, "k2"); !errors.Is(err, provider.ErrUnreachable) {
		t.Fatalf("revert: %v", err)
	}
	w.cfg.Targets[refPG] = Target{Kind: "postgresql", PostgresDSNEnv: "UNSET_ENV_NAME"}
	if _, err := w.resolver().Resolve(ctx, refPG); !errors.Is(err, provider.ErrUnreachable) {
		t.Fatalf("missing DSN env: %v", err)
	}
}

func TestResolverRejectsUnknownAndMalformedRefs(t *testing.T) {
	r := newWorld().resolver()
	if _, err := r.Resolve(context.Background(), "no/such"); !errors.Is(err, provider.ErrUnknownRef) {
		t.Fatal(err)
	}
	if _, err := r.Resolve(context.Background(), "http://x:1/"); !errors.Is(err, provider.ErrInvalidRef) {
		t.Fatal(err)
	}
}

// ---- runtime-control enablement (qualification setup) ----

func envSetCalls(w *world) int { return w.k.countCalls("set env") }

func TestDefaultWorkloadHasRuntimeControlDisabled(t *testing.T) {
	// The manifest generator and materializer never mention the control
	// environment variable or port, so a default workload has it disabled.
	for _, root := range []string{"../../materialize", "../../worldgen"} {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			b, _ := os.ReadFile(root + "/" + e.Name())
			if strings.Contains(string(b), "ARENA_RUNTIME_CONTROL") || strings.Contains(string(b), "17071") {
				t.Errorf("%s/%s enables or exposes runtime control", root, e.Name())
			}
		}
	}

	w := dynWorld(false)
	if _, present := w.k.envValue(); present || w.k.controlOn {
		t.Fatal("a default workload must start with control disabled")
	}
}

func TestExplicitOptInEnablesControlForF2F3F5AndRestores(t *testing.T) {
	for _, id := range []string{actuator.ActuatorServiceLatency, actuator.ActuatorErrorRate, actuator.ActuatorRedisLatency} {
		id := id
		t.Run(id, func(t *testing.T) {
			w := dynWorld(true)
			r := w.resolver()

			rep, err := RunQualification(context.Background(), id, r)
			if err != nil || !rep.Passed {
				t.Fatalf("%v\n%+v", err, rep)
			}

			names := []string{}
			for _, s := range rep.Steps {
				names = append(names, s.Name)
			}
			if names[0] != StepSetupRuntimeControl || names[len(names)-1] != StepRestoreRuntimeControl {
				t.Fatalf("setup and restore must bracket the harness: %v", names)
			}

			// Exactly one enable and one restore, and the original (absent)
			// configuration is back with no journal left behind.
			if n := envSetCalls(w); n != 2 {
				t.Fatalf("%d set env calls, want 2 (enable, restore)", n)
			}
			if _, present := w.k.envValue(); present || w.k.controlOn {
				t.Fatal("original configuration not restored")
			}
			if _, left := w.k.annotations[setupAnnotation]; left {
				t.Fatal("setup journal left behind")
			}
		})
	}
}

func TestRuntimeControlSetupIsIdempotent(t *testing.T) {
	w := dynWorld(true)
	r := w.resolver()
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if err := r.EnableRuntimeControl(ctx, refCtl); err != nil {
			t.Fatal(err)
		}
	}
	if n := envSetCalls(w); n != 1 {
		t.Fatalf("repeated setup mutated %d times", n)
	}
	for i := 0; i < 3; i++ {
		if err := r.RestoreRuntimeControl(ctx, refCtl); err != nil {
			t.Fatal(err)
		}
	}
	if n := envSetCalls(w); n != 2 {
		t.Fatalf("repeated restore mutated again: %d", n)
	}
	if _, present := w.k.envValue(); present {
		t.Fatal("not restored")
	}
}

func TestSetupRestoresAPreviouslyEnabledWorkloadUntouched(t *testing.T) {
	w := dynWorld(true)
	w.k.mu.Lock()
	w.k.env["ARENA_RUNTIME_CONTROL"] = "enabled"
	w.k.rolloutLocked()
	w.k.mu.Unlock()

	rep, err := RunQualification(context.Background(), actuator.ActuatorServiceLatency, w.resolver())
	if err != nil || !rep.Passed {
		t.Fatalf("%v", err)
	}
	if n := envSetCalls(w); n != 0 {
		t.Fatalf("an already-enabled workload was mutated %d times", n)
	}
	if v, ok := w.k.envValue(); !ok || v != "enabled" {
		t.Fatal("operator's own setting was disturbed")
	}
}

func TestMissingOptInCannotSilentlySucceed(t *testing.T) {
	for _, id := range []string{actuator.ActuatorServiceLatency, actuator.ActuatorErrorRate, actuator.ActuatorRedisLatency} {
		w := dynWorld(false)
		_, err := RunQualification(context.Background(), id, w.resolver())
		if err == nil {
			t.Fatalf("%s passed with control disabled and no opt-in", id)
		}
		// Actuators report an unreachable target as UNVERIFIABLE, and the
		// harness refuses to pass on anything but APPLIED.
		if !strings.Contains(err.Error(), "UNVERIFIABLE") {
			t.Errorf("%s: %v", id, err)
		}
		if envSetCalls(w) != 0 {
			t.Errorf("%s: mutated the workload without an explicit opt-in", id)
		}
	}

	// Direct setup without the opt-in is refused outright.
	w := dynWorld(false)
	if err := w.resolver().EnableRuntimeControl(context.Background(), refCtl); err == nil {
		t.Fatal("setup ran without the opt-in")
	}
}

func TestSetupIsRestoredEvenWhenTheHarnessFails(t *testing.T) {
	w := dynWorld(true)
	r := w.resolver()
	r.deps.NewProber = func(Target, RowLocker) Prober { return failingProber{} }

	rep, err := RunQualification(context.Background(), actuator.ActuatorErrorRate, r)
	if err == nil || rep.Passed {
		t.Fatalf("a failing harness must fail: %v", err)
	}
	if _, present := w.k.envValue(); present {
		t.Fatal("configuration not restored after a failed run")
	}
	if last := rep.Steps[len(rep.Steps)-1]; last.Name != StepRestoreRuntimeControl || last.Status != "OK" {
		t.Fatalf("restore not recorded: %+v", rep.Steps)
	}
}

type failingProber struct{}

func (failingProber) Probe(context.Context) (bool, error) {
	return false, errors.New("traffic source down")
}

func TestSetupTouchesOnlyTheAllowlistedVariableAndNeverAService(t *testing.T) {
	w := dynWorld(true)
	if _, err := RunQualification(context.Background(), actuator.ActuatorServiceLatency, w.resolver()); err != nil {
		t.Fatal(err)
	}
	for _, c := range w.k.calls {
		j := strings.Join(c, " ")
		if c[0] == "set" && c[1] == "env" && !strings.Contains(j, "ARENA_RUNTIME_CONTROL") {
			t.Errorf("unexpected env mutation: %s", j)
		}
		for _, banned := range []string{"expose", "service", "port-forward", "apply", "create"} {
			if c[0] == banned {
				t.Errorf("unexpected kubectl verb: %s", j)
			}
		}
	}
}

func TestConfigRejectsOptInWithoutADeployment(t *testing.T) {
	c := newWorld().cfg
	tgt := c.Targets[refCtl]
	tgt.Deployment, tgt.EnableRuntimeControl = "", true
	c.Targets[refCtl] = tgt
	if err := c.Validate(); err == nil {
		t.Fatal("opt-in without a deployment accepted")
	}
}

func TestDeploymentResolvedPodMustBeUnambiguous(t *testing.T) {
	w := dynWorld(true)
	w.k.mu.Lock()
	w.k.rolloutLocked()
	w.k.addPod("svc-a-extra", true) // two Ready pods
	w.k.mu.Unlock()

	if _, err := w.resolver().Resolve(context.Background(), refCtl); !errors.Is(err, provider.ErrUnreachable) {
		t.Fatalf("ambiguous workload resolved: %v", err)
	}
}

// TestF4EffectIsEvidenceOfWaitingNotARefusal: the harness observes contention
// as contenders that waited behind the lock, and recovery as contenders that
// no longer wait.
func TestF4EffectIsEvidenceOfWaitingNotARefusal(t *testing.T) {
	w := newWorld()
	ctx := context.Background()
	r := w.resolver()
	ph, _ := r.Resolve(ctx, refPG)
	act := actuator.Registrations()[3].New(actuator.Env{Resolver: r, Now: w.clk.now})

	h, err := act.Prepare(ctx, fault.FaultSpec{
		EpisodeID: "ep1", FaultID: actuator.ActuatorPostgresLock, IdempotencyKey: fault.IdempotencyKeyFor("ep1", actuator.ActuatorPostgresLock),
		Params: map[string]int64{"hold_ms": 120000, "lock_rows": 1}, Deadline: w.clk.now().Add(30 * time.Minute),
	}, ph)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationApplied {
		t.Fatal(st, err)
	}

	start := w.clk.now()
	if err := r.Drive(ctx, refPG, 4*time.Second, probeInterval); err != nil {
		t.Fatal(err)
	}
	es, ev, err := act.ObserveEffect(ctx, h, fault.ObservationWindow{Start: start, End: w.clk.now()})
	if err != nil || es != episode.EffectObserved {
		t.Fatalf("%v %v", es, err)
	}
	var exercised, waiting int64
	for _, o := range ev.Observations {
		switch o.Signal {
		case "exercised_ops":
			exercised = o.Value
		case "lock_waiting_ops":
			waiting = o.Value
		}
	}
	if exercised == 0 || waiting != exercised {
		t.Fatalf("every contender behind the lock must have waited: exercised=%d waiting=%d", exercised, waiting)
	}

	// A contender that waits less than the threshold is not contention.
	fast := pgProber{rl: w.pg.locker(), threshold: time.Hour}
	if degraded, _ := fast.Probe(ctx); degraded {
		t.Fatal("a short wait counted as contention")
	}

	if err := act.Recover(ctx, h); err != nil {
		t.Fatal(err)
	}
	start = w.clk.now()
	if err := r.Drive(ctx, refPG, 3*time.Second, probeInterval); err != nil {
		t.Fatal(err)
	}
	rs, _, err := act.VerifyRecovery(ctx, h, fault.ObservationWindow{Start: start, End: w.clk.now()})
	if err != nil || rs != episode.RecoveryRecovered {
		t.Fatalf("%v %v", rs, err)
	}
}
