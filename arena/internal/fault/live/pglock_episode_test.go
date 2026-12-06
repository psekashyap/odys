package live

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// CP9-GATE-B-SOURCE-REPAIR, Repair F at the provider seam: F4 in an episode
// is bound to a world datastore by logical identity only, its effect and
// recovery come from the world's own contention-row updates, and nothing on
// the episode path can be, or read, the qualification contender.

const (
	f4Datastore = "orders-db"
	f4IP        = "10.96.44.7"
)

// worldLocker is the world datastore as the resolver attaches to it: the
// real F4 hold semantics of pgWorld plus the contention row's presence. Its
// contender entry point fails the test: nothing on the episode path may
// contend.
type worldLocker struct {
	*fakeLocker
	t        *testing.T
	present  bool
	contends int
}

func (l *worldLocker) ContentionRowPresent(context.Context) (bool, error) { return l.present, nil }

func (l *worldLocker) ContendRowLock(context.Context, int, time.Duration) (datastore.RowLockContention, error) {
	l.contends++
	l.t.Errorf("the qualification contender ran on the episode path")

	return datastore.RowLockContention{}, errors.New("contender forbidden in an episode")
}

// f4World is the episode world of the F4 tests: svc-orders and svc-cart both
// use orders-db (their slot d0); svc-front uses a redis cache on d0.
type f4World struct {
	*epRig
	pg      *pgWorld
	locker  *worldLocker
	dsns    []string
	pending []func() // updates blocked behind the held row lock
	mu      sync.Mutex
}

func newF4World(t *testing.T, reachable bool) *f4World {
	t.Helper()
	cfg := episodeTargets()
	cfg.Targets["ep/orders-db"] = Target{Kind: provider.KindPostgreSQL, Scope: ScopeEpisode, Deployment: "svc-orders", Slot: "d0", Container: epContainer}
	cfg.Targets["ep/front-cache-as-pg"] = Target{Kind: provider.KindPostgreSQL, Scope: ScopeEpisode, Deployment: "svc-front", Slot: "d0", Container: epContainer}
	cfg.Targets["ep/orders-d9"] = Target{Kind: provider.KindPostgreSQL, Scope: ScopeEpisode, Deployment: "svc-orders", Slot: "d9", Container: epContainer}
	w := &f4World{epRig: newEpRig(t, cfg)}
	w.pg = newPGWorld(w.clk)
	w.locker = &worldLocker{fakeLocker: &fakeLocker{w: w.pg}, t: t, present: true}
	w.r.deps.AttachPostgres = func(_ context.Context, dsn string) (RowLocker, func() error, error) {
		w.mu.Lock()
		w.dsns = append(w.dsns, dsn)
		w.mu.Unlock()

		return w.locker, nil, nil
	}
	w.r.deps.OpenPostgres = func(context.Context, string) (RowLocker, func() error, error) {
		t.Error("the episode path opened (and would have initialized) the datastore")

		return nil, nil, errors.New("forbidden")
	}
	bound := w.c.world()
	bound.Datastores = map[string]map[string]string{
		"svc-orders": {"d0": f4Datastore},
		"svc-cart":   {"d0": f4Datastore},
		"svc-front":  {"d0": "front-cache"},
	}
	bound.ContentionReachable = map[string]bool{f4Datastore: reachable}
	bound.DatastoreAddresses = map[string]string{f4Datastore: f4IP}
	if err := w.r.BindEpisode(bound); err != nil {
		t.Fatalf("bind: %v", err)
	}

	return w
}

// held reports whether any F4 hold is in place in the world database.
func (w *f4World) held() bool {
	w.pg.mu.Lock()
	defer w.pg.mu.Unlock()
	for key := range w.pg.holds {
		if (&fakeLocker{w: w.pg}).live(key) {
			return true
		}
	}

	return false
}

// tick is one second of the world's own PostgreSQL workload: each user of
// orders-db serves one request and so runs one contention-row update. With
// the row lock held the update blocks (it stays in flight); otherwise it
// completes at once. Blocked updates complete when the lock is released.
func (w *f4World) tick() {
	blocked := w.held()
	for _, svc := range []string{"svc-orders", "svc-cart"} {
		pod := w.c.podsOf(svc)[0].name
		end := w.c.regs[pod].BeginUpdate("d0")
		if blocked {
			w.pending = append(w.pending, end)
		} else {
			end()
		}
	}
	if !blocked {
		for _, end := range w.pending {
			end()
		}
		w.pending = nil
	}
	w.clk.advance(time.Second)
}

func (w *f4World) drive(n int) {
	for i := 0; i < n; i++ {
		w.tick()
	}
}

var f4Params = map[string]int64{"hold_ms": 120000, "lock_rows": 1}

// TestEpisodePGLockLateBindsTheWorldDatastore (F4 tests 14, 15, 16): the
// target names a service and its local slot; the datastore, its address and
// its connection string are resolved privately after the world exists; the
// audit names the datastore but never the connection string.
func TestEpisodePGLockLateBindsTheWorldDatastore(t *testing.T) {
	t.Parallel()
	w := newF4World(t, true)

	act := w.actuator(t, actuator.ActuatorPostgresLock)
	h := w.prepare(t, act, actuator.ActuatorPostgresLock, "ep/orders-db", f4Params)
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	if !w.held() {
		t.Fatal("the F4 hold is not in place")
	}
	if len(w.dsns) != 1 || !strings.Contains(w.dsns[0], "@"+f4IP+":5432/") {
		t.Fatalf("the datastore was not reached at its cluster IP: %d attach(es)", len(w.dsns))
	}

	res := w.r.Resolutions()
	if len(res) != 1 || res[0].Datastore != f4Datastore || res[0].Service != "svc-orders" || res[0].Namespace != epNS {
		t.Fatalf("resolution audit %+v", res)
	}
	for _, leaked := range []string{"arena:arena", "postgres://", f4IP} {
		for _, r := range res {
			if strings.Contains(strings.Join([]string{string(r.Ref), string(r.Key), r.Namespace, r.Service, r.Datastore, r.Pod}, " "), leaked) {
				t.Fatalf("the resolution audit carries %q", leaked)
			}
		}
		if strings.Contains(string(h.ProviderRef), leaked) {
			t.Fatalf("the fault handle carries %q", leaked)
		}
	}
}

// TestEpisodePGLockRefusesEveryUnsoundDatastore (F4 test 14): a slot the
// service does not have, a slot naming a non-PostgreSQL datastore, a
// datastore no admitted workload path reaches, a datastore Service that
// does not exist, and a datastore the world never seeded all fail closed at
// resolution, so nothing is ever held on a guess.
func TestEpisodePGLockRefusesEveryUnsoundDatastore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	w := newF4World(t, true)
	for _, ref := range []provider.Ref{"ep/orders-d9", "ep/front-cache-as-pg"} {
		if _, err := w.r.Resolve(ctx, ref); !provider.ErrUnreachable.Is(err) {
			t.Errorf("%s resolved: %v", ref, err)
		}
	}

	if _, err := newF4World(t, false).r.Resolve(ctx, "ep/orders-db"); !provider.ErrUnreachable.Is(err) {
		t.Errorf("a datastore no admitted workload path reaches resolved: %v", err)
	}

	noAddress := newF4World(t, true)
	noAddress.r.mu.Lock()
	noAddress.r.episode.addresses = map[string]string{}
	noAddress.r.mu.Unlock()
	if _, err := noAddress.r.Resolve(ctx, "ep/orders-db"); !provider.ErrUnreachable.Is(err) {
		t.Errorf("a datastore with no known address resolved: %v", err)
	}
	for ns := range w.c.namespaces {
		if ns != "" && ns != epNS {
			t.Errorf("kubectl addressed %q", ns)
		}
	}
	for _, call := range w.c.execs {
		if strings.Contains(call, "service") {
			t.Errorf("the fault path touched a Service: %s", call)
		}
	}

	unseeded := newF4World(t, true)
	unseeded.locker.present = false
	if _, err := unseeded.r.Resolve(ctx, "ep/orders-db"); !provider.ErrUnreachable.Is(err) {
		t.Errorf("a datastore without its contention row resolved: %v", err)
	}
	if unseeded.held() {
		t.Fatal("a lock was held on an unsound datastore")
	}
}

// TestEpisodePGLockEffectAndRecoveryComeFromTheWorkload (F4 tests 4-10, 13):
// the unchanged hold is applied; the world's own updates wait behind it and
// are observed, without the observer contending; recover releases it; the
// same updates are fast again and recovery is verified from them.
func TestEpisodePGLockEffectAndRecoveryComeFromTheWorkload(t *testing.T) {
	t.Parallel()
	w := newF4World(t, true)
	// A ledger full of degraded probes must never be evidence.
	for i := 0; i < 50; i++ {
		w.r.ledger.record("ep/orders-db", w.clk.now().Add(time.Duration(i)*time.Second), true)
	}

	w.drive(20) // BASELINE: fast updates
	act := w.actuator(t, actuator.ActuatorPostgresLock)
	h := w.prepare(t, act, actuator.ActuatorPostgresLock, "ep/orders-db", f4Params)
	applied := w.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	if as, _, err := act.ObserveActuation(context.Background(), h); err != nil || as != episode.ActuationApplied {
		t.Fatalf("actuation: %s %v", as, err)
	}
	w.drive(30) // every update now waits behind the held row lock

	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: w.clk.now()})
	if err != nil || es != episode.EffectObserved {
		t.Fatalf("effect: %s %v %+v", es, err, ev.Observations)
	}
	// 2 users x 30 ticks started; every one but the last tick's pair has
	// already waited at least the threshold (the last pair started 1s ago,
	// which is also past it).
	if obs(ev, "exercised_ops") != 60 || obs(ev, "lock_waiting_ops") != 60 {
		t.Fatalf("effect evidence %+v", ev.Observations)
	}

	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if w.held() {
		t.Fatal("the row lock is still held after Recover")
	}
	removed := w.clk.now()
	w.drive(30)
	if len(w.pending) != 0 {
		t.Fatalf("%d updates still waiting after recovery", len(w.pending))
	}
	rs, rev, err := act.VerifyRecovery(context.Background(), h, fault.ObservationWindow{Start: removed, End: w.clk.now()})
	if err != nil || rs != episode.RecoveryRecovered {
		t.Fatalf("recovery: %s %v %+v", rs, err, rev.Observations)
	}
	if obs(rev, "mutation_present") != 0 || obs(rev, "exercised_ops") != 60 || obs(rev, "lock_waiting_ops") != 0 {
		t.Fatalf("recovery evidence %+v", rev.Observations)
	}
	if w.locker.contends != 0 {
		t.Fatal("the qualification contender ran")
	}
	w.ledgerEmptyExceptPrefill(t, 50)
}

func (w *f4World) ledgerEmptyExceptPrefill(t *testing.T, want int) {
	t.Helper()
	w.r.ledger.mu.Lock()
	defer w.r.ledger.mu.Unlock()
	if n := len(w.r.ledger.samples["ep/orders-db"]); n != want || len(w.r.ledger.samples) != 1 {
		t.Fatalf("the probe ledger changed during an episode: %v", w.r.ledger.samples)
	}
}

// TestEpisodePGLockWithoutWorkloadIsInvalid (F4 test 8): the hold is in
// place, but no workload ran: nothing was exercised, the effect is NOT
// OBSERVED and the episode INVALID. The observer never makes up the wait.
func TestEpisodePGLockWithoutWorkloadIsInvalid(t *testing.T) {
	t.Parallel()
	w := newF4World(t, true)
	act := w.actuator(t, actuator.ActuatorPostgresLock)
	h := w.prepare(t, act, actuator.ActuatorPostgresLock, "ep/orders-db", f4Params)
	applied := w.clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	w.clk.advance(time.Minute)

	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: w.clk.now()})
	if err != nil || es != episode.EffectNotObserved || obs(ev, "exercised_ops") != 0 || obs(ev, "lock_waiting_ops") != 0 {
		t.Fatalf("zero-workload effect: %s %v %+v", es, err, ev.Observations)
	}
	v := episode.DeriveVerdict([]episode.FaultOutcome{{
		FaultID: actuator.ActuatorPostgresLock, Expected: episode.ExpectedRequired,
		Actuation: episode.ActuationApplied, Effect: es, Recovery: episode.RecoveryRecovered,
	}})
	if v.Validity != episode.Invalid {
		t.Fatalf("verdict %+v", v)
	}
	if w.locker.contends != 0 {
		t.Fatal("the observer created a contender")
	}
	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatal(err)
	}
}

// TestEpisodePGLockRecoveryNeedsPostReleaseWorkload (Repair G test 12): the
// hold is released, but no ordinary update ran after it: nothing shows the
// datastore serving the workload again, so recovery is NOT OBSERVED, never
// RECOVERED on the release alone. Static eligibility changes nothing here.
func TestEpisodePGLockRecoveryNeedsPostReleaseWorkload(t *testing.T) {
	t.Parallel()
	w := newF4World(t, true)
	act := w.actuator(t, actuator.ActuatorPostgresLock)
	h := w.prepare(t, act, actuator.ActuatorPostgresLock, "ep/orders-db", f4Params)
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	w.drive(10)
	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if w.held() {
		t.Fatal("the row lock is still held after Recover")
	}
	w.drive(1) // the updates that waited behind the hold now complete
	removed := w.clk.now()
	w.clk.advance(time.Minute) // no workload at all after the release

	rs, rev, err := act.VerifyRecovery(context.Background(), h, fault.ObservationWindow{Start: removed, End: w.clk.now()})
	if err != nil || rs != episode.RecoveryNotObserved {
		t.Fatalf("zero-workload recovery: %s %v %+v", rs, err, rev.Observations)
	}
	if obs(rev, "exercised_ops") != 0 || obs(rev, "mutation_present") != 0 {
		t.Fatalf("recovery evidence %+v", rev.Observations)
	}
	if w.locker.contends != 0 {
		t.Fatal("the qualification contender ran")
	}
}

// TestQualificationF4ContractIsUnchanged (F4 test 12): a fixed PostgreSQL
// target, unbound resolver: the same Inject/Recover mutation, and effect from
// the qualification contender probes it drives, exactly as Gate A.
func TestQualificationF4ContractIsUnchanged(t *testing.T) {
	t.Parallel()
	clk := newClock()
	pg := newPGWorld(clk)
	cfg := Config{Targets: map[provider.Ref]Target{"q/pg": {Kind: provider.KindPostgreSQL, PostgresDSNEnv: "ARENA_QUALIFY_PG_DSN"}}}
	r, err := NewResolver(cfg, Deps{
		Kubectl: newCluster(clk), Now: clk.now, Sleep: clk.sleep,
		Getenv:       func(string) string { return "postgres://qualify" },
		OpenPostgres: func(context.Context, string) (RowLocker, func() error, error) { return pg.locker(), nil, nil },
		AttachPostgres: func(context.Context, string) (RowLocker, func() error, error) {
			t.Error("qualification attached through the episode path")

			return nil, nil, errors.New("forbidden")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var act fault.Actuator
	for _, reg := range actuator.Registrations() {
		if reg.Definition.ID == actuator.ActuatorPostgresLock {
			act = reg.New(actuator.Env{Resolver: r, Now: clk.now})
		}
	}
	ph, err := r.Resolve(context.Background(), "q/pg")
	if err != nil {
		t.Fatal(err)
	}
	h, err := act.Prepare(context.Background(), fault.FaultSpec{
		EpisodeID: "ep-qualify", FaultID: actuator.ActuatorPostgresLock, IdempotencyKey: "ep-qualify/F-PG-LOCK-CONTENTION",
		Params: f4Params, Deadline: clk.now().Add(10 * time.Minute),
	}, ph)
	if err != nil {
		t.Fatal(err)
	}
	applied := clk.now()
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	for i := 0; i < 5; i++ {
		r.ledger.record("q/pg", clk.now(), true)
		clk.advance(time.Second)
	}
	es, ev, err := act.ObserveEffect(context.Background(), h, fault.ObservationWindow{Start: applied, End: clk.now()})
	if err != nil || es != episode.EffectObserved || obs(ev, "lock_waiting_ops") != 5 {
		t.Fatalf("qualification effect: %s %v %+v", es, err, ev.Observations)
	}
	if err := act.Recover(context.Background(), h); err != nil {
		t.Fatal(err)
	}
}
