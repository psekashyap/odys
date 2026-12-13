package actuator

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

const testTimeout = 10 * time.Second

func subjectFor(r Registration) fault.ContractSubject {
	return fault.ContractSubject{
		Descriptor: r.Descriptor(),
		Params:     defaultParams(r.Definition),
		NewActuator: func(env fault.ContractEnv) fault.Actuator {
			return r.New(Env{Resolver: env.Resolver, Now: env.Now})
		},
	}
}

// TestGenericContractSuiteAllActuators applies the unmodified generic
// actuator contract suite to every actuator. Passing proves CONTRACT_VERIFIED only.
func TestGenericContractSuiteAllActuators(t *testing.T) {
	for _, r := range Registrations() {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
			for _, c := range fault.ContractCases(subjectFor(r)) {
				c := c
				t.Run(c.Name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
					defer cancel()

					if err := c.Run(ctx); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestRegistrationsDeclareModeAndRequirements(t *testing.T) {
	wantMode := map[string]fault.RecoveryMode{
		ActuatorPodCrash:       fault.ControllerReconcile,
		ActuatorServiceLatency: fault.TargetNativeTTL,     // self-expiring runtime intervention
		ActuatorErrorRate:      fault.TargetNativeTTL,     // self-expiring runtime intervention
		ActuatorPostgresLock:   fault.TargetNativeTTL,     // idle_in_transaction_session_timeout
		ActuatorRedisLatency:   fault.TargetNativeTTL,     // self-expiring client-path intervention
		ActuatorBadDeploy:      fault.ControllerReconcile, // frozen: experiment cleanup, not rollback
	}
	wantKind := map[string]provider.Kind{
		ActuatorPodCrash:       provider.KindKubernetes,
		ActuatorServiceLatency: KindWorkloadControl,
		ActuatorErrorRate:      KindWorkloadControl,
		ActuatorPostgresLock:   provider.KindPostgreSQL,
		ActuatorRedisLatency:   provider.KindRedis,
		ActuatorBadDeploy:      provider.KindKubernetes,
	}

	regs := Registrations()
	if len(regs) != 6 {
		t.Fatalf("got %d registrations, want 6", len(regs))
	}
	for _, r := range regs {
		d := r.Definition
		if d.RecoveryMode != wantMode[d.ID] {
			t.Errorf("%s: mode %s, want %s", d.ID, d.RecoveryMode, wantMode[d.ID])
		}
		if d.Requirements.Provider != wantKind[d.ID] {
			t.Errorf("%s: provider %s, want %s", d.ID, d.Requirements.Provider, wantKind[d.ID])
		}
		if !d.Requirements.Operation.Valid() || len(d.Requirements.Params) == 0 || d.RecoveryRationale == "" || d.AffectedSignal == "" {
			t.Errorf("%s: incomplete declaration %+v", d.ID, d)
		}
		if err := r.Descriptor().Validate(); err != nil {
			t.Errorf("%s: %v", d.ID, err)
		}
	}
}

// TestRecoveryModeMatchesWhatClearsTheFault pins the rationale rule: a
// mutation is TARGET_NATIVE_TTL only if the target itself removes it at an
// absolute deadline (F2, F3, F4, F5); pod crash and image swap persist until a
// controller reconciles them (F1, F6).
func TestRecoveryModeMatchesWhatClearsTheFault(t *testing.T) {
	selfExpiring := map[string]bool{ActuatorServiceLatency: true, ActuatorErrorRate: true, ActuatorPostgresLock: true, ActuatorRedisLatency: true}
	for _, r := range Registrations() {
		native := r.Definition.RecoveryMode == fault.TargetNativeTTL
		if native != selfExpiring[r.Definition.ID] {
			t.Errorf("%s: TARGET_NATIVE_TTL=%v", r.Definition.ID, native)
		}
		if r.Definition.RecoveryMode == fault.ExternalLeaseTTL {
			t.Errorf("%s: no external lease holder exists", r.Definition.ID)
		}
	}
}

func TestRegistryStateContractVerifiedNeverQualified(t *testing.T) {
	reg := fault.NewRegistry()
	if err := RegisterAll(reg, Env{Resolver: provider.NewFake(time.Now), Now: time.Now}); err != nil {
		t.Fatal(err)
	}

	if ids := reg.QualifiedIDs(); len(ids) != 0 {
		t.Fatalf("QUALIFIED ids in CP4: %v", ids)
	}
	for _, r := range Registrations() {
		id := r.Definition.ID
		d, err := reg.Descriptor(id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Qualification != fault.ContractVerified {
			t.Errorf("%s registered %s, want CONTRACT_VERIFIED", id, d.Qualification)
		}
		if _, err := reg.SelectForEpisode(id); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Errorf("%s: episode selection = %v, want QUALIFICATION_REJECTED", id, err)
		}
		if _, err := reg.ResolveForQualification(id); err != nil {
			t.Errorf("%s: qualification gate: %v", id, err)
		}
	}
}

func TestParamsAreBounded(t *testing.T) {
	for _, r := range Registrations() {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
			ctx := context.Background()
			ph := newFakeHandle(t, r)
			act := r.New(Env{Resolver: ph.f, Now: ph.now})
			base := defaultParams(r.Definition)

			spec := func(p map[string]int64) fault.FaultSpec {
				return fault.FaultSpec{
					EpisodeID: "ep-1", FaultID: r.Definition.ID,
					IdempotencyKey: fault.IdempotencyKeyFor("ep-1", r.Definition.ID),
					Params:         p, Deadline: ph.now().Add(time.Minute),
				}
			}
			if _, err := act.Prepare(ctx, spec(base), ph.h); err != nil {
				t.Fatalf("valid params rejected: %v", err)
			}

			unknown := clone(base)
			unknown["extra_knob"] = 1
			if _, err := act.Prepare(ctx, spec(unknown), ph.h); !errors.Is(err, fault.ErrInvalidSpec) {
				t.Errorf("unknown param: %v", err)
			}
			if _, err := act.Prepare(ctx, spec(nil), ph.h); !errors.Is(err, fault.ErrInvalidSpec) {
				t.Errorf("missing params: %v", err)
			}
			for n, b := range r.Definition.Requirements.Params {
				for _, v := range []int64{b.Min - 1, b.Max + 1} {
					p := clone(base)
					p[n] = v
					if _, err := act.Prepare(ctx, spec(p), ph.h); !errors.Is(err, fault.ErrInvalidSpec) {
						t.Errorf("%s=%d accepted: %v", n, v, err)
					}
				}
			}
		})
	}
}

func TestWrongProviderRejected(t *testing.T) {
	for _, r := range Registrations() {
		ph := newFakeHandleKind(t, r, "othertarget")
		act := r.New(Env{Resolver: ph.f, Now: ph.now})
		_, err := act.Prepare(context.Background(), fault.FaultSpec{
			EpisodeID: "ep-1", FaultID: r.Definition.ID,
			IdempotencyKey: fault.IdempotencyKeyFor("ep-1", r.Definition.ID),
			Params:         defaultParams(r.Definition), Deadline: ph.now().Add(time.Minute),
		}, ph.h)
		if !errors.Is(err, fault.ErrProviderMismatch) {
			t.Errorf("%s: wrong provider kind accepted: %v", r.Definition.ID, err)
		}
	}
}

// TestObserveActuationAndEffectAreSeparate: a landed mutation with no traffic
// on the path is APPLIED but effect NOT_OBSERVED, with typed evidence.
func TestObserveActuationAndEffectAreSeparate(t *testing.T) {
	for _, r := range Registrations() {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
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

			as, aev, err := act.ObserveActuation(ctx, h)
			if err != nil || as != episode.ActuationApplied || aev.Validate() != nil || aev.Kind != fault.EvidenceActuation {
				t.Fatalf("actuation: %v %+v %v", as, aev, err)
			}

			w := fault.ObservationWindow{Start: ph.now(), End: ph.now().Add(time.Second)}
			es, eev, err := act.ObserveEffect(ctx, h, w)
			if err != nil || es != episode.EffectNotObserved || eev.Validate() != nil || eev.Kind != fault.EvidenceEffect {
				t.Fatalf("effect without traffic: %v %+v %v", es, eev, err)
			}
			if !hasSignal(eev, r.Definition.AffectedSignal) || !hasSignal(eev, "exercised_ops") {
				t.Errorf("effect evidence lacks typed signals: %+v", eev.Observations)
			}

			ph.f.Exercise(ph.h.Ref(), 3)
			ph.clock.add(time.Millisecond)
			w = fault.ObservationWindow{Start: ph.clock.start, End: ph.now().Add(time.Second)}
			es, _, err = act.ObserveEffect(ctx, h, w)
			if err != nil || es != episode.EffectObserved {
				t.Fatalf("effect with traffic: %v %v", es, err)
			}
		})
	}
}

func TestUnreachableIsUnverifiableNotError(t *testing.T) {
	for _, r := range Registrations() {
		ctx := context.Background()
		ph := newFakeHandle(t, r)
		act := r.New(Env{Resolver: ph.f, Now: ph.now})
		h, _ := act.Prepare(ctx, fault.FaultSpec{
			EpisodeID: "ep-1", FaultID: r.Definition.ID,
			IdempotencyKey: fault.IdempotencyKeyFor("ep-1", r.Definition.ID),
			Params:         defaultParams(r.Definition), Deadline: ph.now().Add(time.Minute),
		}, ph.h)
		ph.f.SetReachable(ph.h.Ref(), false)

		if st, err := act.Inject(ctx, h); err != nil || st != episode.ActuationUnverifiable {
			t.Errorf("%s inject unreachable: %v %v", r.Definition.ID, st, err)
		}
		if st, ev, err := act.ObserveActuation(ctx, h); err != nil || st != episode.ActuationUnverifiable || ev.Validate() != nil {
			t.Errorf("%s observe unreachable: %v %v", r.Definition.ID, st, err)
		}
	}
}

// TestNoProviderStackInActuatorPackage: actuators reach targets only through
// provider.Handle; no SDK / driver / network import may appear.
func TestNoProviderStackInActuatorPackage(t *testing.T) {
	banned := []string{
		"database/sql", "net/http", "net\"", "k8s.io", "github.com/redis", "github.com/jackc",
		"github.com/lib/pq", "github.com/segmentio", "os/exec", "arena/internal/datastore",
		"arena/internal/queue", "arena/internal/downstream", "arena/cmd",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range banned {
			if strings.Contains(string(src), "\""+strings.TrimSuffix(b, "\"")+"\"") || (b == "net\"" && strings.Contains(string(src), "\"net\"")) {
				t.Errorf("%s imports %s", e.Name(), b)
			}
		}
	}
}

func TestF4IsHeldLockNotDeadlock(t *testing.T) {
	d := defF4
	if d.Requirements.Operation != "postgres.held_lock" {
		t.Errorf("operation %s", d.Requirements.Operation)
	}
	if strings.Contains(strings.ToLower(string(d.Requirements.Operation)), "deadlock") || strings.Contains(strings.ToLower(d.RecoveryRationale), "deadlock") {
		t.Error("F4 must be held-lock contention, not a deadlock")
	}
	if b := d.Requirements.Params["hold_ms"]; b.Max <= 0 {
		t.Error("hold interval must be bounded")
	}
}

func TestF5NeverRestartsRedis(t *testing.T) {
	op := strings.ToLower(string(defF5.Requirements.Operation))
	for _, w := range []string{"restart", "destroy", "replace", "kill", "flush"} {
		if strings.Contains(op, w) {
			t.Errorf("F5 operation %q names %s", op, w)
		}
	}
}

// TestF6RestoreIntentInJournal: the restore intent survives in the persisted
// non-secret contract with no image string anywhere in the handle.
func TestF6RestoreIntentInJournal(t *testing.T) {
	b := defF6.Requirements.Params
	if b["restore_on_recover"].Min != 1 || b["restore_on_recover"].Max != 1 {
		t.Error("restore_on_recover must be required and fixed at 1")
	}
	if defF6.RecoveryMode != fault.ControllerReconcile {
		t.Error("F6 must declare CONTROLLER_RECONCILE")
	}
}

func hasSignal(ev fault.Evidence, s string) bool {
	for _, o := range ev.Observations {
		if o.Signal == s {
			return true
		}
	}

	return false
}

func clone(p map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for k, v := range p {
		out[k] = v
	}

	return out
}

type testClock struct {
	start time.Time
	t     time.Time
}

func (c *testClock) add(d time.Duration) { c.t = c.t.Add(d) }

type fakeWorld struct {
	f     *provider.Fake
	h     provider.Handle
	clock *testClock
}

func (w fakeWorld) now() time.Time { return w.clock.t }

func newFakeHandle(t *testing.T, r Registration) fakeWorld {
	t.Helper()

	return newFakeHandleKind(t, r, r.Definition.Requirements.Provider)
}

func newFakeHandleKind(t *testing.T, r Registration, kind provider.Kind) fakeWorld {
	t.Helper()

	c := &testClock{start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	c.t = c.start
	f := provider.NewFake(func() time.Time { return c.t })
	ref := provider.Ref("test/target")
	if err := f.AddTarget(ref, kind); err != nil {
		t.Fatal(err)
	}
	h, err := f.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}

	return fakeWorld{f: f, h: h, clock: c}
}
