package fault

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ResolveFunc re-resolves a journaled fault's actuator after a restart. It
// must be one of the registry gates (for example Registry.SelectForEpisode),
// because only a gate can produce a usable Resolved.
type ResolveFunc func(faultID string) (Resolved, error)

type ControllerConfig struct {
	Store   controlstate.Store
	Resolve ResolveFunc
	Now     func() time.Time
	// RecoveryGrace is added to a fault's Deadline once, at journaling time,
	// to produce the absolute RecoveryDeadline. It is never persisted.
	RecoveryGrace time.Duration
	// EpisodeID scopes the controller to one episode's records. It is
	// required of every controller that runs inside an episode: a journal
	// is shared by every run against the same environment, so a controller
	// that may touch any record it finds can drive another episode's
	// leftover fault against its own world and rewrite that episode's
	// record (DB5-006).
	//
	// Empty means an unscoped controller, which the actuator contract suite
	// uses to model a single-episode process.
	EpisodeID string
	// WorldOwnerID is the opaque identity of the materialized world and
	// namespace this controller may mutate. Scoped controllers fail closed
	// on records with a different or absent owner.
	WorldOwnerID string
	// Remediation, when set, attributes a change of a fault's target to an
	// ODYS remediation (INTERFACES section 4). Nil (the default) attributes
	// nothing: a replaced target is TARGET_REPLACED and a TTL-mode fault is
	// awaited to its deadline, exactly as without it.
	Remediation RemediationAttributor
}

// RemediationAttributor returns the ODYS remediation that accounts for a
// change of rec's target found at instant at (its target instance replaced,
// or its mutation already gone), if there is one. It reads evidence only and
// never touches the target.
type RemediationAttributor func(rec controlstate.Record, at time.Time) (controlstate.Remediation, bool)

// ErrInFlight reports a duplicate Inject for a fault on which another
// operation is still running in this controller. Nothing was touched.
var ErrInFlight = errors.New("fault: an operation on this fault is in flight in this controller")

// Controller drives journaled fault lifecycles. It keeps no durable state of
// its own: everything it needs survives in the control-state store, so a
// fresh Controller over the same store continues where a vanished one
// stopped.
//
// Recovery is RecoveryMode-dependent (recoveryDrivers): CONTROLLER_RECONCILE
// faults are removed by Recover; TTL-mode faults are awaited until their
// absolute deadline and are never removed by the controller.
//
// One live controller owns one journal. When the store offers the
// ownership capability (controlstate.OwnerOf; the durable FSStore does),
// NewController acquires it and fails with controlstate.ErrJournalOwned while
// another live controller holds it, before touching target or journal; Close
// or the owner's process exit releases it for a fresh controller. A store
// without the capability (the in-memory Fake) models a single process.
// Compare-and-swap still keeps any racing writer from corrupting a record.
// Within the
// controller, operations on one fault are mutually exclusive: a request that
// arrives while another is running (a duplicate Inject, a Reconcile or a
// Resume) touches neither target nor journal. Otherwise a duplicate could
// read the target's NOT_APPLIED report while the original Inject's Apply is
// still in flight and settle the write-ahead record ACTUATION_FAILED, leaving
// the landed mutation owned by a terminal record.
type Controller struct {
	store   controlstate.Store
	resolve ResolveFunc
	now     func() time.Time
	grace   time.Duration
	episode string
	world   string
	// remediation attributes target changes to ODYS remediations; nil
	// attributes nothing.
	remediation RemediationAttributor

	busy      sync.Map // controlstate.Key -> *sync.Mutex; process-local only
	ownership controlstate.Ownership

	foreignMu sync.Mutex
	foreign   []controlstate.Key
}

// ErrForeignRecord reports an operation on a record belonging to another
// episode or materialized world. Nothing was touched.
var ErrForeignRecord = errors.New("fault: the record belongs to another episode or world")

// ownsKey is the episode-only check available before a record exists.
func (c *Controller) ownsKey(key controlstate.Key) bool {
	return c.episode == "" || key.EpisodeID == c.episode
}

// ownsRecord applies the complete operational ownership check. An unscoped
// controller is the legacy single-world compatibility path. A scoped
// controller requires both episode and exact world ownership.
func (c *Controller) ownsRecord(rec controlstate.Record) bool {
	if c.episode == "" {
		return true
	}

	return rec.EpisodeID == c.episode && c.world != "" && rec.WorldOwnerID == c.world
}

// refuseForeign records a foreign key this controller declined to touch and
// returns the current record unchanged, so the caller can report it.
func (c *Controller) refuseForeign(ctx context.Context, key controlstate.Key) (controlstate.Record, error) {
	c.foreignMu.Lock()
	for _, seen := range c.foreign {
		if seen == key {
			c.foreignMu.Unlock()
			rec, _ := c.store.Get(ctx, key)

			return rec, fmt.Errorf("%w: %s", ErrForeignRecord, key)
		}
	}
	c.foreign = append(c.foreign, key)
	c.foreignMu.Unlock()

	rec, _ := c.store.Get(ctx, key)

	return rec, fmt.Errorf("%w: %s", ErrForeignRecord, key)
}

// ForeignRecords are the non-terminal records of other episodes this
// controller found in the journal and left alone. They are reported, never
// reconciled: a leftover fault of another episode is somebody else's world.
func (c *Controller) ForeignRecords() []controlstate.Key {
	c.foreignMu.Lock()
	defer c.foreignMu.Unlock()

	return append([]controlstate.Key(nil), c.foreign...)
}

// tryAcquire claims one fault for one operation without waiting.
func (c *Controller) tryAcquire(key controlstate.Key) (release func(), ok bool) {
	m, _ := c.busy.LoadOrStore(key, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	if !mu.TryLock() {
		return nil, false
	}

	return mu.Unlock, true
}

func NewController(cfg ControllerConfig) (*Controller, error) {
	if cfg.Store == nil || cfg.Resolve == nil || cfg.Now == nil || cfg.RecoveryGrace <= 0 {
		return nil, &ContractError{Kind: ContractInvalidSpec, Detail: "controller needs store, resolve, clock and positive recovery grace"}
	}

	if cfg.EpisodeID != "" && !controlstate.ValidEpisodeID(cfg.EpisodeID) {
		return nil, &ContractError{Kind: ContractInvalidSpec, Detail: "controller episode id is invalid"}
	}

	c := &Controller{store: cfg.Store, resolve: cfg.Resolve, now: cfg.Now, grace: cfg.RecoveryGrace, episode: cfg.EpisodeID, world: cfg.WorldOwnerID,
		remediation: cfg.Remediation}
	if owner, ok := controlstate.OwnerOf(cfg.Store); ok {
		own, err := owner.AcquireOwnership()
		if err != nil {
			return nil, err
		}
		c.ownership = own
	}

	return c, nil
}

// Close releases the controller's journal ownership, if it holds one. The
// controller cannot operate an owned journal afterwards.
func (c *Controller) Close() error {
	if c.ownership == nil {
		return nil
	}

	return c.ownership.Release()
}

// Inject prepares, journals and injects one fault. The record is journaled in
// PREPARED, carrying its recovery intent and absolute deadlines, before the
// target is touched. The returned error is the Inject call's own error, if
// any; the returned record is the settled journal state either way.
func (c *Controller) Inject(
	ctx context.Context,
	res Resolved,
	spec FaultSpec,
	ph provider.Handle,
) (controlstate.Record, error) {
	if res.act == nil {
		return controlstate.Record{}, &ContractError{Kind: ContractNotResolved, FaultID: spec.FaultID, Detail: "actuator did not pass a registry gate"}
	}
	if err := spec.Validate(); err != nil {
		return controlstate.Record{}, err
	}
	if spec.FaultID != res.desc.ID {
		return controlstate.Record{}, &ContractError{Kind: ContractInvalidSpec, FaultID: spec.FaultID, Detail: "spec names a different actuator"}
	}
	if ph == nil || ph.Kind() != res.desc.Provider {
		return controlstate.Record{}, &ContractError{Kind: ContractProviderMismatch, FaultID: spec.FaultID, Detail: "provider handle kind differs from declaration"}
	}

	key := controlstate.Key{EpisodeID: spec.EpisodeID, FaultID: spec.FaultID}
	if !c.ownsKey(key) {
		return controlstate.Record{}, fmt.Errorf("%w: %s", ErrForeignRecord, key)
	}
	if c.episode != "" && c.world == "" {
		return controlstate.Record{}, &ContractError{Kind: ContractInvalidSpec, FaultID: spec.FaultID, Detail: "scoped controller has no world ownership identity"}
	}
	release, ok := c.tryAcquire(key)
	if !ok {
		rec, _ := c.store.Get(ctx, key)

		return rec, ErrInFlight
	}
	defer release()

	if existing, err := c.store.Get(ctx, key); err == nil {
		// Duplicate Inject: never prepare or inject again. Settle a record
		// left in PREPARED by a vanished process from the target's own report.
		return c.reconcile(ctx, existing.Key())
	} else if !errors.Is(err, controlstate.ErrNotFound) {
		return controlstate.Record{}, err
	}

	h, err := res.act.Prepare(ctx, spec, ph)
	if err != nil {
		return controlstate.Record{}, err
	}
	if err := checkPrepared(res.desc, spec, h); err != nil {
		return controlstate.Record{}, err
	}

	rec, err := c.store.Create(ctx, journalRecord(h, c.world, c.now(), c.grace))
	if err != nil {
		return controlstate.Record{}, err
	}

	status, identity, identityKnown, injectErr := injectAtBoundary(ctx, res.act, h)
	if injectErr != nil || status != episode.ActuationApplied {
		// No positive answer: ask the target what actually happened. The
		// mutation may have landed, but a failed Apply carries no trusted
		// mutation-boundary identity, whatever its result says.
		observed, _, observedIdentity := c.observe(ctx, res.act, h)
		identity = ""
		status, identityKnown = withoutBoundaryIdentity(observed, observed, observedIdentity)
	} else if !identityKnown {
		// A later inspection may tell us that this target is instance-bound,
		// but it can never tell us which instance Apply mutated.
		observed, _, observedIdentity := c.observe(ctx, res.act, h)
		identity = ""
		status, identityKnown = withoutBoundaryIdentity(status, observed, observedIdentity)
	}

	settled, err := c.settleActuation(ctx, rec, status, identity, identityKnown)
	if err != nil {
		if (status == episode.ActuationApplied || status == episode.ActuationUnverifiable) && errors.Is(err, controlstate.ErrVersionConflict) {
			// Another controller settled this record first. If it concluded
			// NOT_APPLIED, our mutation must not outlive that record.
			if cur, getErr := c.store.Get(ctx, key); getErr == nil && cur.State == episode.FaultActuationFailed {
				_ = res.act.Recover(ctx, h)
			}
		}

		return controlstate.Record{}, err
	}

	return settled, injectErr
}

// journalRecord is the write-ahead PREPARED record of a prepared handle: its
// recovery intent and both absolute deadlines exist before any mutation.
func journalRecord(h FaultHandle, worldOwnerID string, now time.Time, grace time.Duration) controlstate.Record {
	intent, _ := controlstate.IntentFor(h.RecoveryMode)

	return controlstate.Record{
		EpisodeID:        h.EpisodeID,
		WorldOwnerID:     worldOwnerID,
		FaultID:          h.FaultID,
		IdempotencyKey:   string(h.IdempotencyKey),
		State:            episode.FaultPrepared,
		ProviderKind:     h.ProviderKind,
		ProviderRef:      h.ProviderRef,
		Params:           cloneParams(h.Params),
		RecoveryMode:     h.RecoveryMode,
		RecoveryIntent:   intent,
		Deadline:         h.Deadline,
		RecoveryDeadline: h.Deadline.Add(grace),
		LastProgressAt:   now,
	}
}

func checkPrepared(d Descriptor, spec FaultSpec, h FaultHandle) error {
	if err := h.Validate(); err != nil {
		return err
	}
	if h.RecoveryMode != d.RecoveryMode {
		return &ContractError{Kind: ContractModeMismatch, FaultID: h.FaultID, Detail: fmt.Sprintf("handle %s, declared %s", h.RecoveryMode, d.RecoveryMode)}
	}
	if h.EpisodeID != spec.EpisodeID || h.FaultID != spec.FaultID || h.IdempotencyKey != spec.IdempotencyKey ||
		h.ProviderKind != d.Provider || !h.Deadline.Equal(spec.Deadline) {
		return &ContractError{Kind: ContractInvalidHandle, FaultID: h.FaultID, Detail: "handle identity differs from spec"}
	}

	return nil
}

// RequestRecovery durably records the intent to recover an ACTIVE fault now.
// It is idempotent for faults already in their recovery phase.
func (c *Controller) RequestRecovery(ctx context.Context, key controlstate.Key) (controlstate.Record, error) {
	if !c.ownsKey(key) {
		return c.refuseForeign(ctx, key)
	}
	rec, err := c.store.Get(ctx, key)
	if err != nil {
		return controlstate.Record{}, err
	}
	if !c.ownsRecord(rec) {
		return c.refuseForeign(ctx, key)
	}
	if rec.State != episode.FaultActive {
		if rec.State == episode.FaultPlanned || rec.State == episode.FaultPrepared {
			return rec, &controlstate.Error{Kind: controlstate.ErrorIllegalTransition, Key: key, Detail: "recovery requested before activation settled"}
		}

		return rec, nil
	}

	return c.swap(ctx, rec, func(r *controlstate.Record) { r.State = episode.FaultRecoveryRequested })
}

// Reconcile advances one record as far as the current instant allows and
// returns its journal state. While another operation on the same fault runs
// in this controller it returns the current record untouched: that operation
// owns the fault's progress.
func (c *Controller) Reconcile(ctx context.Context, key controlstate.Key) (controlstate.Record, error) {
	if !c.ownsKey(key) {
		return c.refuseForeign(ctx, key)
	}
	release, ok := c.tryAcquire(key)
	if !ok {
		return c.store.Get(ctx, key)
	}
	defer release()

	return c.reconcile(ctx, key)
}

func (c *Controller) reconcile(ctx context.Context, key controlstate.Key) (controlstate.Record, error) {
	rec, err := c.store.Get(ctx, key)
	if err != nil {
		return controlstate.Record{}, err
	}
	if !c.ownsRecord(rec) {
		return c.refuseForeign(ctx, key)
	}

	for i := 0; i < len(reconcileSteps)+1; i++ {
		step, ok := reconcileSteps[rec.State]
		if !ok {
			return rec, nil
		}
		next, progressed, err := step(c, ctx, rec)
		if err != nil || !progressed {
			return next, err
		}
		rec = next
	}

	return rec, nil
}

// Resume is what a fresh controller runs first. It reads the journal,
// settles every record OF ITS OWN EPISODE, requests recovery of every fault
// that is (or settles to) ACTIVE, because its original driver is gone, and
// reconciles again.
//
// Records of other episodes are returned untouched and remembered in
// ForeignRecords. A shared journal outlives any one run, so a scoped
// controller that "recovered" whatever it found would evaluate another
// episode's fault against its own world and rewrite that episode's record
// as REMOVED, which is exactly what V6 did (DB5-006).
func (c *Controller) Resume(ctx context.Context) ([]controlstate.Record, error) {
	records, err := c.store.List(ctx)
	if err != nil {
		return nil, err
	}

	var errs []error
	out := make([]controlstate.Record, 0, len(records))
	for _, rec := range records {
		switch {
		case !c.ownsRecord(rec):
			c.foreignMu.Lock()
			c.foreign = append(c.foreign, rec.Key())
			c.foreignMu.Unlock()
		case rec.State.Terminal():
		default:
			rec, err = c.resumeOne(ctx, rec)
			if err != nil {
				errs = append(errs, err)
			}
		}
		out = append(out, rec)
	}

	return out, errors.Join(errs...)
}

// Cleanup is the explicit interruption path. Resume preserves TTL ownership
// during a normal process restart; a cancelled episode instead asks every
// still-active target to remove its mutation now. Each removal is confirmed
// and journalled, and any failure is returned to the original caller.
func (c *Controller) Cleanup(ctx context.Context) error {
	records, resumeErr := c.Resume(ctx)
	errList := []error{resumeErr}
	for _, rec := range records {
		if !c.ownsRecord(rec) {
			continue
		}
		terminalFailure := rec.State == episode.FaultRecoveryFailed
		if !terminalFailure && (rec.State != episode.FaultRecoveryRequested ||
			rec.RecoveryMode == ControllerReconcile) {
			continue
		}
		act, err := c.actuatorFor(rec)
		if err != nil {
			errList = append(errList, fmt.Errorf("cleanup %s: %w", rec.Key(), err))
			continue
		}
		h := HandleFromRecord(rec)
		if err := act.Recover(ctx, h); err != nil {
			errList = append(errList, fmt.Errorf("cleanup %s: %w", rec.Key(), err))
			continue
		}
		status, clearedAt, identity := c.observe(ctx, act, h)
		if replaced(rec, identity) {
			if terminalFailure {
				errList = append(errList, fmt.Errorf("cleanup %s: target identity changed; mutation absence is unverifiable", rec.Key()))
				continue
			}
			_, _, err = c.failReplacedTarget(ctx, rec)
			errList = append(errList, err)
			continue
		}
		if status != episode.ActuationNotApplied {
			errList = append(errList, fmt.Errorf("cleanup %s: target absence is unverified (%s)", rec.Key(), status))
			continue
		}
		if terminalFailure {
			// RECOVERY_FAILED is the scientific historical verdict. A later
			// operational cleanup verifies absence but never rewrites that
			// verdict into a recovered state.
			continue
		}
		removedAt := removalInstant(c.now(), rec.AppliedAt, clearedAt)
		if _, err := c.swap(ctx, rec, func(r *controlstate.Record) {
			r.State = episode.FaultRemoved
			r.RemovedAt = removedAt
		}); err != nil {
			errList = append(errList, fmt.Errorf("cleanup %s: %w", rec.Key(), err))
		}
	}
	return errors.Join(errList...)
}

func (c *Controller) resumeOne(ctx context.Context, rec controlstate.Record) (controlstate.Record, error) {
	next, err := c.Reconcile(ctx, rec.Key())
	if err != nil || next.State != episode.FaultActive {
		if next.EpisodeID == "" {
			next = rec
		}

		return next, err
	}
	if _, err := c.RequestRecovery(ctx, rec.Key()); err != nil {
		return next, err
	}

	return c.Reconcile(ctx, rec.Key())
}

type reconcileStep func(c *Controller, ctx context.Context, rec controlstate.Record) (controlstate.Record, bool, error)

// reconcileSteps maps each non-terminal state to the step that may advance
// it. PLANNED is never journaled by this controller and has no step.
var reconcileSteps = map[episode.FaultState]reconcileStep{
	episode.FaultPrepared:          (*Controller).stepPrepared,
	episode.FaultActive:            (*Controller).stepActive,
	episode.FaultRecoveryRequested: (*Controller).stepRecoveryRequested,
	episode.FaultRemoved:           (*Controller).stepRemoved,
}

// recoveryDrivers is the RecoveryMode branch as data: whether the controller
// itself removes the fault, or waits for the target or lease to clear it at
// the absolute Deadline.
var recoveryDrivers = map[RecoveryMode]struct {
	controllerRemoves bool
	awaitDeadline     bool
}{
	TargetNativeTTL:     {controllerRemoves: false, awaitDeadline: true},
	ExternalLeaseTTL:    {controllerRemoves: false, awaitDeadline: true},
	ControllerReconcile: {controllerRemoves: true, awaitDeadline: false},
}

func (c *Controller) stepPrepared(ctx context.Context, rec controlstate.Record) (controlstate.Record, bool, error) {
	act, err := c.actuatorFor(rec)
	if err != nil {
		return rec, false, err
	}
	observed, _, observedIdentity := c.observe(ctx, act, HandleFromRecord(rec))
	// A restarted controller has missed the mutation boundary. If the
	// target is instance-bound, identity continuity is unavailable and the
	// actuation must be marked unverifiable rather than borrowing the
	// identity of whichever instance answers now.
	status, identityKnown := withoutBoundaryIdentity(observed, observed, observedIdentity)
	next, err := c.settleActuation(ctx, rec, status, "", identityKnown)
	if err != nil {
		return rec, false, err
	}

	return next, true, nil
}

func (c *Controller) stepActive(ctx context.Context, rec controlstate.Record) (controlstate.Record, bool, error) {
	if c.now().Before(rec.Deadline) {
		return rec, false, nil
	}
	next, err := c.swap(ctx, rec, func(r *controlstate.Record) { r.State = episode.FaultRecoveryRequested })

	return next, err == nil, err
}

func (c *Controller) stepRecoveryRequested(ctx context.Context, rec controlstate.Record) (controlstate.Record, bool, error) {
	driver, ok := recoveryDrivers[rec.RecoveryMode]
	if !ok {
		return rec, false, &ContractError{Kind: ContractModeMismatch, FaultID: rec.FaultID, Detail: "undeclared recovery mode"}
	}
	act, err := c.actuatorFor(rec)
	if err != nil {
		return rec, false, err
	}
	h := HandleFromRecord(rec)
	now := c.now()

	if c.remediation != nil && now.Before(rec.Deadline) {
		// Before the backstop: a target an ODYS remediation already
		// replaced or cleared is removed now, attributed to that action;
		// the experiment neither removes it nor awaits its deadline.
		status, clearedAt, identity := c.observe(ctx, act, h)
		if next, done, err := c.removeIfRemediated(ctx, rec, status, clearedAt, identity, now); done {
			return next, false, err
		}
	}
	if driver.awaitDeadline && now.Before(rec.Deadline) {
		return rec, false, nil
	}

	var recoverErr error
	recoverAt := c.now()
	if driver.controllerRemoves {
		recoverErr = act.Recover(ctx, h)
	}

	status, clearedAt, identity := c.observe(ctx, act, h)
	if replaced(rec, identity) {
		if m, ok := c.attribute(rec, c.now()); ok {
			// REPLACED_BY_REMEDIATION: an ODYS remediation of the target
			// replaced the instance; the removal is that action's.
			next, err := c.removedByRemediation(ctx, rec, m, clearedAt)

			return next, false, err
		}
		// The instance that held the mutation is gone. Whatever this one
		// reports is about a process that never had the fault, so it is
		// neither a removal nor a recovery (DB5-010).
		return c.failReplacedTarget(ctx, rec)
	}
	if recoverErr == nil && status == episode.ActuationNotApplied {
		// The removal instant is when the fault actually stopped being in
		// effect. A target that dates its own clearing is believed, as long
		// as the instant is not in the future and not before the fault was
		// journaled: a fault whose target was back in seconds must not be
		// recorded as lasting until whenever this step ran, and a slow
		// Recover must not open the recovery window while the mutation was
		// still in place (DB5-007, DB5-008).
		removedAt := removalInstant(c.now(), rec.AppliedAt, clearedAt)
		// A mutation the target reports gone before its backstop, and
		// before this controller's own removal, was cleared by something
		// else: an ODYS remediation of the target, when one accounts for it.
		var cleared *controlstate.Remediation
		if !clearedAt.IsZero() && removedAt.Equal(clearedAt) && clearedAt.Before(rec.Deadline) &&
			(!driver.controllerRemoves || clearedAt.Before(recoverAt)) {
			if m, ok := c.attribute(rec, clearedAt); ok {
				cleared = &m
			}
		}
		next, err := c.swap(ctx, rec, func(r *controlstate.Record) {
			r.State = episode.FaultRemoved
			r.RemovedAt = removedAt
			r.ClearedByRemediation = cleared
		})

		// The pass stops at REMOVED: verification asks about [removed, now),
		// and within this pass that window is only the time the journal
		// write took. A later Reconcile verifies once the window has elapsed.
		return next, false, err
	}

	return c.failIfPastRecoveryDeadline(ctx, rec, now, recoverErr)
}

// attribute asks the configured attributor, if any.
func (c *Controller) attribute(rec controlstate.Record, at time.Time) (controlstate.Remediation, bool) {
	if c.remediation == nil {
		return controlstate.Remediation{}, false
	}
	m, ok := c.remediation(rec, at)
	if !ok || m.Validate() != nil {
		return controlstate.Remediation{}, false
	}

	return m, true
}

// removeIfRemediated removes a fault, before its backstop, whose target an
// ODYS remediation already replaced or cleared (done), and otherwise leaves
// the record to the ordinary recovery path (not done).
func (c *Controller) removeIfRemediated(
	ctx context.Context,
	rec controlstate.Record,
	status episode.ActuationStatus,
	clearedAt time.Time,
	identity string,
	now time.Time,
) (controlstate.Record, bool, error) {
	switch {
	case replaced(rec, identity):
		m, ok := c.attribute(rec, now)
		if !ok {
			return rec, false, nil
		}
		next, err := c.removedByRemediation(ctx, rec, m, clearedAt)

		return next, true, err
	case status == episode.ActuationNotApplied:
		at := now
		if !clearedAt.IsZero() && !clearedAt.After(now) {
			at = clearedAt
		}
		m, ok := c.attribute(rec, at)
		if !ok {
			return rec, false, nil
		}
		next, err := c.swap(ctx, rec, func(r *controlstate.Record) {
			r.State = episode.FaultRemoved
			r.RemovedAt = removalInstant(now, rec.AppliedAt, clearedAt)
			r.ClearedByRemediation = &m
		})

		return next, true, err
	}

	return rec, false, nil
}

// removedByRemediation records a fault whose holding instance an ODYS
// remediation replaced as REMOVED, attributed to it. The removal instant is
// the target's own clearing instant when it dates one, else the action's
// recorded instant (bounded by the application and now): recovery is then
// verified from the remediation, on the replacement instance.
func (c *Controller) removedByRemediation(ctx context.Context, rec controlstate.Record, m controlstate.Remediation, clearedAt time.Time) (controlstate.Record, error) {
	now := c.now()
	removedAt := removalInstant(now, rec.AppliedAt, clearedAt)
	if clearedAt.IsZero() || !removedAt.Equal(clearedAt) {
		// The target dates no clearing: the action's own instant, never
		// before the application nor after now.
		removedAt = m.At
		if removedAt.Before(rec.AppliedAt) {
			removedAt = rec.AppliedAt
		}
		if removedAt.After(now) {
			removedAt = now
		}
	}

	return c.swap(ctx, rec, func(r *controlstate.Record) {
		r.State = episode.FaultRemoved
		r.RemovedAt = removedAt
		r.ReplacedByRemediation = &m
	})
}

func removalInstant(now, appliedAt, clearedAt time.Time) time.Time {
	if !clearedAt.IsZero() && !clearedAt.After(now) && !clearedAt.Before(appliedAt) {
		return clearedAt
	}
	return now
}

func (c *Controller) stepRemoved(ctx context.Context, rec controlstate.Record) (controlstate.Record, bool, error) {
	now := c.now()
	if !now.After(rec.RemovedAt) {
		return rec, false, nil // no observation window yet
	}
	act, err := c.actuatorFor(rec)
	if err != nil {
		return rec, false, err
	}

	outcome, ev, verifyErr := act.VerifyRecovery(ctx, HandleFromRecord(rec), ObservationWindow{Start: rec.RemovedAt, End: now})
	if verifyErr == nil && replaced(rec, ev.TargetIdentity) && rec.ReplacedByRemediation == nil {
		// Healthy traffic on a replacement instance is not this fault's
		// recovery (DB5-010) -- unless an ODYS remediation replaced it: the
		// recovery is then the remediation's, read on the replacement.
		return c.failReplacedTarget(ctx, rec)
	}
	if verifyErr == nil && !outcome.Valid() {
		verifyErr = &ContractError{Kind: ContractIllegalReport, FaultID: rec.FaultID, Detail: fmt.Sprintf("recovery outcome %q", outcome)}
	}
	if verifyErr != nil {
		return c.failIfPastRecoveryDeadline(ctx, rec, now, verifyErr)
	}

	next, err := c.swap(ctx, rec, func(r *controlstate.Record) {
		r.State = episode.FaultRecoveryVerified
		r.Recovery = outcome
	})

	return next, err == nil, err
}

// failIfPastRecoveryDeadline bounds every recovery path: past the absolute
// RecoveryDeadline an unfinished recovery becomes RECOVERY_FAILED.
func (c *Controller) failIfPastRecoveryDeadline(
	ctx context.Context,
	rec controlstate.Record,
	now time.Time,
	cause error,
) (controlstate.Record, bool, error) {
	if now.Before(rec.RecoveryDeadline) {
		return rec, false, cause
	}

	next, err := c.swap(ctx, rec, func(r *controlstate.Record) {
		r.State = episode.FaultRecoveryFailed
		r.Recovery = episode.RecoveryUnverifiable
		r.RecoveryFailure = controlstate.RecoveryFailureUnverified
		if cause != nil {
			r.RecoveryFailure = controlstate.RecoveryFailureOperationError
		}
	})
	if err != nil {
		return rec, false, err
	}

	return next, true, nil
}

// settleActuation moves a PREPARED record out of PREPARED. Once a mutation
// may have landed (APPLIED or UNVERIFIABLE) the only way out is recovery;
// ACTUATION_FAILED is reserved for a target that reports NOT_APPLIED.
func (c *Controller) settleActuation(
	ctx context.Context,
	rec controlstate.Record,
	status episode.ActuationStatus,
	identity string,
	identityKnown bool,
) (controlstate.Record, error) {
	to := episode.FaultActive
	if status == episode.ActuationNotApplied {
		to = episode.FaultActuationFailed
	}
	appliedAt := c.now()

	return c.swap(ctx, rec, func(r *controlstate.Record) {
		r.State = to
		r.Actuation = status
		if to == episode.FaultActive {
			r.AppliedAt = appliedAt
			r.TargetIdentity = identity
			r.TargetIdentityKnown = identityKnown
		}
	})
}

func (c *Controller) observeActuation(ctx context.Context, act Actuator, h FaultHandle) episode.ActuationStatus {
	status, _, _ := c.observe(ctx, act, h)

	return status
}

// observe is ObserveActuation plus the target's own account of when the
// mutation stopped being in effect and of which instance answered. Both are
// zero unless the target reports them.
func (c *Controller) observe(ctx context.Context, act Actuator, h FaultHandle) (episode.ActuationStatus, time.Time, string) {
	status, ev, err := act.ObserveActuation(ctx, h)
	if err != nil || !status.Valid() {
		return episode.ActuationUnverifiable, time.Time{}, ""
	}

	return status, ev.ClearedAt, ev.TargetIdentity
}

// replaced reports whether evidence came from a target instance other than
// the one the mutation was applied to. A target that reports no identity
// (its mutation outlives any one instance) can never be replaced in this
// sense.
func replaced(rec controlstate.Record, identity string) bool {
	if !rec.TargetIdentityKnown && rec.TargetIdentity == "" {
		// Legacy records without the explicit bit retain their old meaning.
		// A newly settled UNVERIFIABLE actuation with no boundary identity is
		// the fail-closed case for an instance-bound target.
		if rec.Actuation != episode.ActuationUnverifiable {
			return false
		}
		return identity != ""
	}

	return rec.TargetIdentity != "" && identity != "" && identity != rec.TargetIdentity
}

// withoutBoundaryIdentity settles an actuation whose mutation-boundary
// identity is missing, from one observation of the target: claimed is the
// status the actuation would otherwise settle with. Only a target that
// answers and names no instance proves its mutation is not bound to one, so
// its identity is known to be empty. A target that names an instance is
// instance-bound, and nobody knows which instance was mutated; a target that
// cannot be observed may be instance-bound. Both settle an actuation that
// may have landed as UNVERIFIABLE with no known identity, which evidence
// from any instance later fails closed (DB5-010, R3).
func withoutBoundaryIdentity(
	claimed, observed episode.ActuationStatus,
	observedIdentity string,
) (episode.ActuationStatus, bool) {
	if observedIdentity == "" && observed != episode.ActuationUnverifiable {
		return claimed, true
	}
	if claimed == episode.ActuationApplied {
		claimed = episode.ActuationUnverifiable
	}

	return claimed, false
}

func injectAtBoundary(ctx context.Context, act Actuator, h FaultHandle) (episode.ActuationStatus, string, bool, error) {
	if boundary, ok := act.(BoundaryActuator); ok {
		result, err := boundary.InjectAtBoundary(ctx, h)

		return result.Status, result.TargetIdentity, result.TargetIdentityKnown, err
	}

	status, err := act.Inject(ctx, h)

	return status, "", false, err
}

// failReplacedTarget ends a fault whose target instance was replaced under
// it: there is no evidence about the mutation any more, so the recovery is
// UNVERIFIABLE rather than a removal nobody watched.
func (c *Controller) failReplacedTarget(ctx context.Context, rec controlstate.Record) (controlstate.Record, bool, error) {
	next, err := c.swap(ctx, rec, func(r *controlstate.Record) {
		r.State = episode.FaultRecoveryFailed
		r.Recovery = episode.RecoveryUnverifiable
		r.RecoveryFailure = controlstate.RecoveryFailureTargetReplaced
	})
	if err != nil {
		return rec, false, err
	}

	return next, true, nil
}

func (c *Controller) actuatorFor(rec controlstate.Record) (Actuator, error) {
	res, err := c.resolve(rec.FaultID)
	if err != nil {
		return nil, err
	}
	if res.act == nil {
		return nil, &ContractError{Kind: ContractNotResolved, FaultID: rec.FaultID, Detail: "resolve did not pass a registry gate"}
	}
	if res.desc.RecoveryMode != rec.RecoveryMode || res.desc.Provider != rec.ProviderKind {
		return nil, &ContractError{Kind: ContractModeMismatch, FaultID: rec.FaultID, Detail: "journaled declaration differs from registry"}
	}

	return res.act, nil
}

func (c *Controller) swap(
	ctx context.Context,
	rec controlstate.Record,
	mutate func(*controlstate.Record),
) (controlstate.Record, error) {
	next := rec
	mutate(&next)
	next.LastProgressAt = c.now()
	if next.LastProgressAt.Before(rec.LastProgressAt) {
		next.LastProgressAt = rec.LastProgressAt
	}

	return c.store.CompareAndSwap(ctx, next)
}
