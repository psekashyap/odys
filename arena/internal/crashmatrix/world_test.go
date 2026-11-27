package crashmatrix

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

var epoch = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

const (
	faultTTL      = 30 * time.Second
	recoveryGrace = 30 * time.Second
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

// SetAtLeast moves the clock forward to t; it never moves backwards.
func (c *clock) SetAtLeast(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if t.After(c.t) {
		c.t = t
	}
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

// world is the set of external provider targets. Each target is a sequence
// of provider.Fake generations: restarting a target starts a new generation
// that remembers nothing (no present mutation, no applied key). A handle
// resolved against an older generation is unreachable, like a connection to
// a replaced pod.
type world struct {
	clock *clock

	mu       sync.Mutex
	targets  map[provider.Ref]*target
	landed   map[provider.MutationKey]int // Apply calls that created a mutation
	reverted map[provider.MutationKey]int // Revert calls that removed one
	gates    map[string]*gate
	losses   map[string]error
}

type target struct {
	kind provider.Kind
	gens []*provider.Fake
}

// gate holds one effect before it is counted and performed.
type gate struct {
	entered chan struct{}
	release chan struct{}
}

func newWorld(c *clock) *world {
	return &world{
		clock:    c,
		targets:  map[provider.Ref]*target{},
		landed:   map[provider.MutationKey]int{},
		reverted: map[provider.MutationKey]int{},
		gates:    map[string]*gate{},
		losses:   map[string]error{},
	}
}

func (w *world) addTarget(t *testing.T, ref provider.Ref, kind provider.Kind) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()

	if _, ok := w.targets[ref]; ok {
		return
	}
	tg := &target{kind: kind}
	w.targets[ref] = tg
	if err := w.newGenLocked(ref, tg); err != nil {
		t.Fatal(err)
	}
}

func (w *world) newGenLocked(ref provider.Ref, tg *target) error {
	f := provider.NewFake(w.clock.Now)
	if err := f.AddTarget(ref, tg.kind); err != nil {
		return err
	}
	tg.gens = append(tg.gens, f)

	return nil
}

// restartTarget replaces the target process: every target-local mutation
// and every remembered key is lost.
func (w *world) restartTarget(t *testing.T, ref provider.Ref) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.newGenLocked(ref, w.targets[ref]); err != nil {
		t.Fatal(err)
	}
}

func (w *world) current(ref provider.Ref) (*provider.Fake, int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	tg, ok := w.targets[ref]
	if !ok {
		return nil, 0, false
	}

	return tg.gens[len(tg.gens)-1], len(tg.gens) - 1, true
}

func (w *world) setReachable(ref provider.Ref, reachable bool) {
	if f, _, ok := w.current(ref); ok {
		f.SetReachable(ref, reachable)
	}
}

func (w *world) exercise(ref provider.Ref, n int) {
	if f, _, ok := w.current(ref); ok {
		f.Exercise(ref, n)
	}
}

func (w *world) expireLeases() {
	w.mu.Lock()
	var fakes []*provider.Fake
	for _, tg := range w.targets {
		fakes = append(fakes, tg.gens[len(tg.gens)-1])
	}
	w.mu.Unlock()

	for _, f := range fakes {
		f.ExpireLeases()
	}
}

// present reports whether key's mutation is in place on the live target.
func (w *world) present(t *testing.T, ref provider.Ref, key provider.MutationKey) bool {
	t.Helper()
	f, _, _ := w.current(ref)
	f.SetReachable(ref, true)
	h, err := f.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	in, err := h.Inspect(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}

	return in.Presence == provider.Present
}

func (w *world) counts(key provider.MutationKey) (landed, reverted int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.landed[key], w.reverted[key]
}

// holdNext gates the next op ("APPLY"/"REVERT") on ref.
func (w *world) holdNext(op string, ref provider.Ref) *gate {
	w.mu.Lock()
	defer w.mu.Unlock()

	g := &gate{entered: make(chan struct{}), release: make(chan struct{})}
	w.gates[op+" "+string(ref)] = g

	return g
}

// loseNextResult makes the next op on ref land and then report err, as a
// target whose reply is lost after the mutation happened.
func (w *world) loseNextResult(op string, ref provider.Ref, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.losses[op+" "+string(ref)] = err
}

func (w *world) take(op string, ref provider.Ref) (*gate, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	k := op + " " + string(ref)
	g, err := w.gates[k], w.losses[k]
	delete(w.gates, k)
	delete(w.losses, k)

	return g, err
}

// resolver is one process's provider.Resolver over the world.
type resolver struct {
	w    *world
	plan *crashPlan
}

func (r resolver) Resolve(ctx context.Context, ref provider.Ref) (provider.Handle, error) {
	if err := r.plan.alive(); err != nil {
		return nil, err
	}
	f, gen, ok := r.w.current(ref)
	if !ok {
		return nil, &provider.Error{Kind: provider.ErrorUnknownRef, Ref: ref, Detail: "no such target"}
	}
	inner, err := f.Resolve(ctx, ref)
	if err != nil {
		return nil, err
	}

	return &handle{inner: inner, w: r.w, gen: gen, plan: r.plan}, nil
}

type handle struct {
	inner provider.Handle
	w     *world
	gen   int
	plan  *crashPlan
}

func (h *handle) Ref() provider.Ref   { return h.inner.Ref() }
func (h *handle) Kind() provider.Kind { return h.inner.Kind() }

func (h *handle) live() error {
	if err := h.plan.alive(); err != nil {
		return err
	}
	if _, gen, _ := h.w.current(h.Ref()); gen != h.gen {
		return &provider.Error{Kind: provider.ErrorUnreachable, Ref: h.Ref(), Detail: "target replaced"}
	}

	return nil
}

// effect runs the bookkeeping of one Apply/Revert: a gate (held before the
// effect is counted, so a crash plan can target what follows the held
// effect), the crash plan, and liveness. It returns the scripted lost-reply
// error, if any, separately from the error that stops the effect.
func (h *handle) effect(ctx context.Context, op string) (lostReply error, err error) {
	g, loss := h.w.take(op, h.Ref())
	if g != nil {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := h.plan.effect(op + " " + string(h.Ref())); err != nil {
		return nil, err
	}

	return loss, h.live()
}

func (h *handle) Apply(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	loss, err := h.effect(ctx, "APPLY")
	if err != nil {
		return provider.ApplyResult{}, err
	}
	res, err := h.inner.Apply(ctx, m)
	if err == nil && res.Created {
		h.w.mu.Lock()
		h.w.landed[m.Key]++
		h.w.mu.Unlock()
	}
	if err == nil && loss != nil {
		return provider.ApplyResult{}, loss
	}

	return res, err
}

func (h *handle) Revert(ctx context.Context, key provider.MutationKey) (provider.RevertResult, error) {
	loss, err := h.effect(ctx, "REVERT")
	if err != nil {
		return provider.RevertResult{}, err
	}
	res, err := h.inner.Revert(ctx, key)
	if err == nil && res.Removed {
		h.w.mu.Lock()
		h.w.reverted[key]++
		h.w.mu.Unlock()
	}
	if err == nil && loss != nil {
		return provider.RevertResult{}, loss
	}

	return res, err
}

func (h *handle) Inspect(ctx context.Context, key provider.MutationKey) (provider.Inspection, error) {
	if err := h.live(); err != nil {
		return provider.Inspection{}, err
	}

	return h.inner.Inspect(ctx, key)
}

func (h *handle) Sample(ctx context.Context, key provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	if err := h.live(); err != nil {
		return provider.Sample{}, err
	}

	return h.inner.Sample(ctx, key, from, to)
}

// subject is one registered actuator under test.
type subject struct {
	id         string
	kind       provider.Kind
	mode       fault.RecoveryMode
	params     map[string]int64
	unverified bool
	new        func(actuator.Env) fault.Actuator
}

func (s subject) descriptor() fault.Descriptor {
	q := fault.ContractVerified
	if s.unverified {
		q = fault.ImplementedUnverified
	}

	return fault.Descriptor{ID: s.id, Provider: s.kind, RecoveryMode: s.mode, Qualification: q}
}

func fromRegistration(r actuator.Registration) subject {
	params := map[string]int64{}
	for name, b := range r.Definition.Requirements.Params {
		params[name] = b.Min
	}

	return subject{
		id:         r.Definition.ID,
		kind:       r.Definition.Requirements.Provider,
		mode:       r.Definition.RecoveryMode,
		params:     params,
		unverified: r.Unverified,
		new:        r.New,
	}
}

// allSubjects is every landed actuator (F1-F6 CONTRACT_VERIFIED, the three
// IMPLEMENTED_UNVERIFIED ones through their provider-qualification gate) plus
// the test lease actuator, the only EXTERNAL_LEASE_TTL implementation.
func allSubjects() []subject {
	var out []subject
	for _, r := range actuator.Registrations() {
		out = append(out, fromRegistration(r))
	}
	for _, r := range actuator.UnverifiedRegistrations() {
		out = append(out, fromRegistration(r))
	}

	return append(out, leaseSubject())
}

func subjectByID(t *testing.T, id string) subject {
	t.Helper()
	for _, s := range allSubjects() {
		if s.id == id {
			return s
		}
	}
	t.Fatalf("no subject %s", id)

	return subject{}
}

// faultCase is one scheduled fault in a harness.
type faultCase struct {
	s    subject
	ref  provider.Ref
	spec fault.FaultSpec
}

func (fc faultCase) key() controlstate.Key {
	return controlstate.Key{EpisodeID: fc.spec.EpisodeID, FaultID: fc.spec.FaultID}
}

// harness is one disk and one provider world shared by every process of a
// scenario.
type harness struct {
	t       *testing.T
	clock   *clock
	disk    *disk
	world   *world
	journal string
	faults  []faultCase
}

type placement struct {
	s   subject
	ref provider.Ref
}

func on(s subject, ref provider.Ref) placement { return placement{s: s, ref: ref} }

func ownTarget(s subject) placement {
	return placement{s: s, ref: provider.Ref("target/" + strings.ToLower(s.id))}
}

func newHarness(t *testing.T, episodeID string, ps ...placement) *harness {
	t.Helper()
	c := &clock{t: epoch}
	d := newDisk(t)
	h := &harness{t: t, clock: c, disk: d, world: newWorld(c), journal: d.path("journal")}
	for _, p := range ps {
		h.world.addTarget(t, p.ref, p.s.kind)
		h.faults = append(h.faults, faultCase{s: p.s, ref: p.ref, spec: fault.FaultSpec{
			EpisodeID:      episodeID,
			FaultID:        p.s.id,
			IdempotencyKey: fault.IdempotencyKeyFor(episodeID, p.s.id),
			Params:         p.s.params,
			Deadline:       epoch.Add(faultTTL),
		}})
	}

	return h
}

// ackStore records the highest version each record was acknowledged at: a
// write the store returned without error. It can also kill its process
// immediately before a write that would move a record to crashBefore, a
// crash point named by journal progress rather than effect number.
type ackStore struct {
	controlstate.Store

	plan        *crashPlan
	crashBefore episode.FaultState

	mu    sync.Mutex
	acked map[controlstate.Key]uint64
}

// Unwrap exposes the durable store, so the controller discovers and takes
// its journal ownership.
func (a *ackStore) Unwrap() controlstate.Store { return a.Store }

func (a *ackStore) note(rec controlstate.Record, err error) (controlstate.Record, error) {
	if err == nil {
		a.mu.Lock()
		if rec.Version > a.acked[rec.Key()] {
			a.acked[rec.Key()] = rec.Version
		}
		a.mu.Unlock()
	}

	return rec, err
}

func (a *ackStore) Create(ctx context.Context, rec controlstate.Record) (controlstate.Record, error) {
	return a.note(a.Store.Create(ctx, rec))
}

func (a *ackStore) CompareAndSwap(ctx context.Context, next controlstate.Record) (controlstate.Record, error) {
	if a.crashBefore != "" && next.State == a.crashBefore {
		a.plan.kill("before journaling " + string(next.State))

		return controlstate.Record{}, errCrashed
	}

	return a.note(a.Store.CompareAndSwap(ctx, next))
}

func (a *ackStore) ackedVersion(k controlstate.Key) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.acked[k]
}

// process is one controller process: a fresh journal store, registry,
// actuators, resolver and controller.
type process struct {
	h        *harness
	plan     *crashPlan
	store    *ackStore
	reg      *fault.Registry
	ctrl     *fault.Controller
	resolver resolver
}

func (h *harness) open(plan *crashPlan) (*process, error) {
	st, err := controlstate.NewFSStore(h.journal, h.disk.view(plan))
	if err != nil {
		return nil, err
	}
	p := &process{
		h:        h,
		plan:     plan,
		store:    &ackStore{Store: st, plan: plan, acked: map[controlstate.Key]uint64{}},
		reg:      fault.NewRegistry(),
		resolver: resolver{w: h.world, plan: plan},
	}
	env := actuator.Env{Resolver: p.resolver, Now: h.clock.Now}
	for _, fc := range h.faults {
		if _, err := p.reg.Descriptor(fc.s.id); err == nil {
			continue
		}
		if err := p.reg.Register(fc.s.descriptor(), fc.s.new(env)); err != nil {
			return nil, err
		}
	}
	p.ctrl, err = fault.NewController(fault.ControllerConfig{
		Store: p.store, Resolve: p.resolve, Now: h.clock.Now, RecoveryGrace: recoveryGrace,
	})
	if err != nil {
		return nil, err
	}
	h.t.Cleanup(p.exit)

	return p, nil
}

// exit ends the process. Its journal ownership is a kernel lock that dies
// with the process, crashed or not; the dead process does nothing else.
func (p *process) exit() { _ = p.ctrl.Close() }

func (h *harness) mustOpen(plan *crashPlan) *process {
	h.t.Helper()
	p, err := h.open(plan)
	if err != nil {
		h.t.Fatalf("open process: %v", err)
	}

	return p
}

func (p *process) resolve(id string) (fault.Resolved, error) {
	for _, fc := range p.h.faults {
		if fc.s.id == id && fc.s.unverified {
			optIn, err := fault.NewOperatorOptIn("cp7-matrix", id)
			if err != nil {
				return fault.Resolved{}, err
			}

			return p.reg.ResolveForProviderQualification(id, optIn)
		}
	}

	return p.reg.ResolveForQualification(id)
}

func (p *process) inject(ctx context.Context, fc faultCase) (controlstate.Record, error) {
	ph, err := p.resolver.Resolve(ctx, fc.ref)
	if err != nil {
		return controlstate.Record{}, err
	}
	res, err := p.resolve(fc.s.id)
	if err != nil {
		return controlstate.Record{}, err
	}

	return p.ctrl.Inject(ctx, res, fc.spec, ph)
}

// step reconciles one fault once and then moves the world the way its
// lifecycle needs: the clock to the fault deadline (and the external lease
// holder) while it is active.
func (p *process) step(ctx context.Context, fc faultCase) (controlstate.Record, error) {
	rec, err := p.ctrl.Reconcile(ctx, fc.key())
	if err != nil {
		return rec, err
	}
	if rec.State == episode.FaultActive || rec.State == episode.FaultRecoveryRequested {
		p.h.clock.SetAtLeast(rec.Deadline)
		p.h.world.expireLeases()
	}

	return rec, nil
}

// complete drives every journaled fault to a terminal state. Faults with no
// record are skipped. Every round ends with traffic reaching every target
// and one second passing. With tolerate set, a reconcile error is expected
// (unreachable targets). A round without progress lets five more seconds
// pass, as a real world clock would; a reachable fault stuck until its
// recovery deadline surfaces as RECOVERY_FAILED, which checkFinal rejects.
func (p *process) complete(ctx context.Context, tolerate bool) error {
	for round := 0; round < 40; round++ {
		open, progressed := 0, false
		for _, fc := range p.h.faults {
			rec, err := p.store.Get(ctx, fc.key())
			if errors.Is(err, controlstate.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if rec.State.Terminal() {
				continue
			}
			open++
			next, err := p.step(ctx, fc)
			if err != nil && (p.plan.isDead() || !tolerate) {
				return err
			}
			if err == nil && next.Version != rec.Version {
				progressed = true
			}
		}
		if open == 0 {
			return nil
		}
		if !progressed {
			p.h.clock.Advance(5 * time.Second)
		}
		for _, fc := range p.h.faults {
			p.h.world.exercise(fc.ref, 5)
		}
		p.h.clock.Advance(time.Second)
	}

	return fmt.Errorf("faults did not reach a terminal state in 40 rounds")
}

// runOriginal is the first process's script: inject every fault in order,
// then drive them all to completion.
func (p *process) runOriginal(ctx context.Context) error {
	for _, fc := range p.h.faults {
		if _, err := p.inject(ctx, fc); err != nil {
			return err
		}
	}

	return p.complete(ctx, false)
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	return ctx
}

// journalRecords reads every record through the ownerless read-only view,
// as an observer that never competes for the journal.
func (h *harness) journalRecords(ctx context.Context) (map[controlstate.Key]controlstate.Record, error) {
	recs, err := controlstate.ReadFSJournal(ctx, h.journal, h.disk.view(newPlan(0)))
	if err != nil {
		return nil, err
	}
	out := map[controlstate.Key]controlstate.Record{}
	for _, r := range recs {
		out[r.Key()] = r
	}

	return out, nil
}

// scenario describes what happens between a crashed process and its
// replacement.
type scenario struct {
	// powerLoss discards every non-durable filesystem state.
	powerLoss bool
	// targetRestart replaces every target process (target-local fault state
	// and key memory lost).
	targetRestart bool
	// late: the replacement starts after every recovery deadline; the
	// targets' own TTLs and the external lease holder have run meanwhile.
	late bool
	// unreachable: every target is unreachable for the replacement.
	unreachable bool
	// sparseTraffic: concurrent drivers share one clock, so a recovery
	// window may legitimately hold no traffic (RECOVERY_NOT_OBSERVED).
	sparseTraffic bool
}

func (sc scenario) String() string {
	var parts []string
	for _, f := range []struct {
		on   bool
		name string
	}{
		{sc.powerLoss, "power-loss"}, {sc.targetRestart, "target-restart"},
		{sc.late, "late-restart"}, {sc.unreachable, "unreachable-target"},
	} {
		if f.on {
			parts = append(parts, f.name)
		}
	}
	if len(parts) == 0 {
		return "process-crash"
	}

	return strings.Join(parts, "+")
}

func (h *harness) restart(sc scenario) {
	if sc.powerLoss {
		h.disk.PowerLoss(h.t)
	}
	for _, fc := range h.faults {
		if sc.targetRestart {
			h.world.restartTarget(h.t, fc.ref)
		}
		if sc.unreachable {
			h.world.setReachable(fc.ref, false)
		}
	}
	if sc.late {
		// The world kept running while no controller did: leases lapsed and
		// healthy traffic flowed shortly before the replacement starts.
		late := epoch.Add(faultTTL + recoveryGrace + time.Minute)
		h.clock.SetAtLeast(late.Add(-time.Second))
		h.world.expireLeases()
		for _, fc := range h.faults {
			h.world.exercise(fc.ref, 5)
		}
		h.clock.SetAtLeast(late)
	}
}

// checkDurable: every write the crashed process was told succeeded is still
// in the journal after the restart.
func (h *harness) checkDurable(ctx context.Context, crashed *process) error {
	recs, err := h.journalRecords(ctx)
	if err != nil {
		return fmt.Errorf("journal unreadable after restart: %w", err)
	}
	for _, fc := range h.faults {
		want := crashed.store.ackedVersion(fc.key())
		if got := recs[fc.key()].Version; got < want {
			return fmt.Errorf("%s: acknowledged version %d lost, journal has %d", fc.key(), want, got)
		}
	}

	return nil
}

// checkFinal asserts the frozen invariants once every fault is terminal.
func (h *harness) checkFinal(ctx context.Context, sc scenario) error {
	recs, err := h.journalRecords(ctx)
	if err != nil {
		return err
	}
	var problems []string
	bad := func(fc faultCase, format string, args ...any) {
		problems = append(problems, fc.s.id+": "+fmt.Sprintf(format, args...))
	}
	for _, fc := range h.faults {
		landed, reverted := h.world.counts(fc.spec.IdempotencyKey)
		rec, found := recs[fc.key()]
		if landed > 1 {
			bad(fc, "%d mutations landed for one idempotency key", landed)
		}
		// A RECOVERY_FAILED controller-reconciled fault on a target that was
		// unreachable until its recovery deadline is the declared bounded
		// outcome; the RunEnvelope destroy owns what remains.
		if h.world.present(h.t, fc.ref, fc.spec.IdempotencyKey) &&
			!(sc.unreachable && rec.State == episode.FaultRecoveryFailed && fc.s.mode == fault.ControllerReconcile) {
			bad(fc, "mutation still present on the target (leak)")
		}
		if fc.s.mode != fault.ControllerReconcile && reverted != 0 {
			bad(fc, "controller removed a %s fault (%d reverts)", fc.s.mode, reverted)
		}
		if !found {
			if landed != 0 {
				bad(fc, "mutation landed but no journal record exists")
			}

			continue
		}
		if !rec.State.Terminal() {
			bad(fc, "record not terminal: %s", rec.State)
		}
		if !rec.Deadline.Equal(fc.spec.Deadline) || !rec.RecoveryDeadline.Equal(fc.spec.Deadline.Add(recoveryGrace)) ||
			rec.RecoveryMode != fc.s.mode || rec.ProviderRef != fc.ref || rec.IdempotencyKey != string(fc.spec.IdempotencyKey) {
			bad(fc, "identity or absolute deadlines changed: %+v", rec)
		}
		switch rec.State {
		case episode.FaultRecoveryVerified:
			// A replaced target has no traffic history for a recovery window
			// that began before the replacement, so NOT_OBSERVED is honest.
			// Verification that ran against an unreachable target honestly
			// reports RECOVERY_UNVERIFIABLE (CP1: VERIFIED = verification ran).
			recovered := rec.Recovery == episode.RecoveryRecovered ||
				((sc.targetRestart || sc.sparseTraffic) && rec.Recovery == episode.RecoveryNotObserved) ||
				(sc.unreachable && rec.Recovery == episode.RecoveryUnverifiable)
			if landed != 1 || rec.Actuation != episode.ActuationApplied || !recovered {
				bad(fc, "verified with landed=%d actuation=%s recovery=%s", landed, rec.Actuation, rec.Recovery)
			}
		case episode.FaultActuationFailed:
			if rec.Actuation != episode.ActuationNotApplied {
				bad(fc, "ACTUATION_FAILED records %s", rec.Actuation)
			}
			// NOT_APPLIED is what the target reports. It can follow a landed
			// mutation only if the target lost it (restart) or cleared it
			// itself (TTL or lease, controller down past the deadline).
			lostByTarget := sc.targetRestart || (sc.late && fc.s.mode != fault.ControllerReconcile)
			if landed != 0 && !lostByTarget {
				bad(fc, "ACTUATION_FAILED/NOT_APPLIED although the mutation landed on a surviving target")
			}
		case episode.FaultRecoveryFailed:
			if !sc.unreachable {
				bad(fc, "RECOVERY_FAILED with a reachable target")
			}
			if rec.Recovery != episode.RecoveryUnverifiable || h.clock.Now().Before(rec.RecoveryDeadline) {
				bad(fc, "RECOVERY_FAILED recovery=%s before deadline=%v", rec.Recovery, h.clock.Now().Before(rec.RecoveryDeadline))
			}
		default:
			bad(fc, "unexpected terminal state %s", rec.State)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}

	return nil
}

// checkQuiescent: one more fresh process resumes and finds nothing to do.
func (h *harness) checkQuiescent(ctx context.Context) error {
	before, err := h.journalRecords(ctx)
	if err != nil {
		return err
	}
	plan := newPlan(0)
	p, err := h.open(plan)
	if err != nil {
		return err
	}
	defer p.exit()
	base := plan.effects()
	if _, err := p.ctrl.Resume(ctx); err != nil {
		return fmt.Errorf("idle resume: %w", err)
	}
	if n := plan.effects() - base; n != 0 {
		return fmt.Errorf("idle resume performed %d effects:\n  %s", n, plan)
	}
	after, err := h.journalRecords(ctx)
	if err != nil {
		return err
	}
	for k, r := range before {
		if after[k].Version != r.Version {
			return fmt.Errorf("idle resume changed %s", k)
		}
	}

	return nil
}
