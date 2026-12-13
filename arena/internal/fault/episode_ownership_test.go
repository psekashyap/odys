package fault

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// One journal outlives every run against an environment. An earlier
// version's failure path resumed EVERY record it found, so a later episode's cleanup
// drove another episode's orphan fault against its own world and rewrote
// that episode's record ACTIVE -> REMOVED, silently. A controller may only
// move state that belongs to its own episode.

// seedForeignActive leaves an ACTIVE record of another episode in the
// journal, the way a run that died with a fault in place does.
func seedForeignActive(t *testing.T, w *contractWorld, episodeID string) controlstate.Record {
	t.Helper()
	ctx := testCtx(t)
	rec, err := w.store.Create(ctx, foreignRecord(episodeID))
	if err != nil {
		t.Fatalf("seed foreign record: %v", err)
	}
	rec.State = episode.FaultActive
	rec.Actuation = episode.ActuationApplied
	rec, err = w.store.CompareAndSwap(ctx, rec)
	if err != nil {
		t.Fatalf("seed foreign record ACTIVE: %v", err)
	}

	return rec
}

func foreignRecord(episodeID string) controlstate.Record {
	return controlstate.Record{
		EpisodeID:      episodeID,
		FaultID:        "F-OTHER-EPISODE",
		IdempotencyKey: string(IdempotencyKeyFor(episodeID, "F-OTHER-EPISODE")),
		State:          episode.FaultPrepared,
		ProviderKind:   provider.KindRedis,
		ProviderRef:    contractTargetRef,
		RecoveryMode:   controlstate.ControllerReconcile,
		RecoveryIntent: controlstate.IntentControllerRecover,
		Deadline:       contractEpoch.Add(time.Minute),
		RecoveryDeadline: contractEpoch.Add(
			2 * time.Minute,
		),
		LastProgressAt: contractEpoch,
	}
}

// scopedProcess is a controller over the same world, scoped to the world's
// own episode: the shape every episode runner now builds.
func scopedProcess(t *testing.T, w *contractWorld) *Controller {
	return scopedProcessForOwner(t, w, "world-contract-a")
}

func scopedProcessForOwner(t *testing.T, w *contractWorld, owner string) *Controller {
	t.Helper()
	act := w.s.NewActuator(ContractEnv{Resolver: w.target, Now: w.clock.Now})
	desc := w.s.Descriptor
	desc.Qualification = ContractVerified
	reg := NewRegistry()
	if err := reg.Register(desc, act); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctl, err := NewController(ControllerConfig{
		Store:         w.journal,
		Resolve:       reg.ResolveForQualification,
		Now:           w.clock.Now,
		RecoveryGrace: contractRecoveryGrace,
		EpisodeID:     w.spec.EpisodeID,
		WorldOwnerID:  owner,
	})
	if err != nil {
		t.Fatalf("controller: %v", err)
	}
	t.Cleanup(func() { _ = ctl.Close() })

	return ctl
}

func scopedControllerWithResolve(t *testing.T, store controlstate.Store, resolve ResolveFunc, now func() time.Time, episodeID, owner string) *Controller {
	t.Helper()
	ctl, err := NewController(ControllerConfig{
		Store: store, Resolve: resolve, Now: now, RecoveryGrace: contractRecoveryGrace,
		EpisodeID: episodeID, WorldOwnerID: owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctl.Close() })

	return ctl
}

func TestResumeNeverMovesAnotherEpisodesRecord(t *testing.T) {
	w := testWorld(t, ControllerReconcile, flaw(""))
	ctx := testCtx(t)

	// Episode A left an ACTIVE record behind.
	const other = "ep-a-left-behind"
	before := seedForeignActive(t, w, other)

	// Episode B's controller resumes on its failure path.
	ctl := scopedProcess(t, w)
	w.clock.Set(contractEpoch.Add(time.Hour))
	if _, err := ctl.Resume(ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}

	after, err := w.store.Get(ctx, before.Key())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if after.State != episode.FaultActive || after.Recovery != "" || !after.RemovedAt.IsZero() {
		t.Fatalf("episode B rewrote episode A's record: %+v", after)
	}
	if after.Version != before.Version {
		t.Fatalf("episode A's record was written by episode B (version %d, was %d)", after.Version, before.Version)
	}

	// It is reported rather than silently ignored.
	foreign := ctl.ForeignRecords()
	if len(foreign) != 1 || foreign[0].EpisodeID != other {
		t.Fatalf("foreign records=%v, want the one leftover of %s", foreign, other)
	}
}

func TestScopedControllerRefusesForeignKeysOutright(t *testing.T) {
	w := testWorld(t, ControllerReconcile, flaw(""))
	ctx := testCtx(t)
	ctl := scopedProcess(t, w)

	key := controlstate.Key{EpisodeID: "ep-somebody-else", FaultID: w.spec.FaultID}
	if _, err := ctl.Reconcile(ctx, key); err == nil {
		t.Fatal("a foreign record was reconciled")
	}
	if _, err := ctl.RequestRecovery(ctx, key); err == nil {
		t.Fatal("recovery was requested for a foreign record")
	}

	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	spec := w.spec
	spec.EpisodeID = "ep-somebody-else"
	spec.IdempotencyKey = IdempotencyKeyFor(spec.EpisodeID, spec.FaultID)
	p := testProcess(t, w)
	if _, err := ctl.Inject(ctx, p.res, spec, ph); err == nil {
		t.Fatal("a fault was injected under a foreign episode id")
	}
	if c := w.counters(); c.Created != 0 {
		t.Fatalf("a foreign injection reached the target: %+v", c)
	}
}

// TestScopedControllerStillDrivesItsOwnRecords is the control: scoping must
// not stop a controller finishing its own episode's work.
func TestScopedControllerStillDrivesItsOwnRecords(t *testing.T) {
	w := testWorld(t, ControllerReconcile, flaw(""))
	ctx := testCtx(t)

	seedForeignActive(t, w, "ep-a-left-behind")
	ctl := scopedProcess(t, w)
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	p := testProcess(t, w)
	if _, err := ctl.Inject(ctx, p.res, w.spec, ph); err != nil {
		t.Fatalf("inject: %v", err)
	}
	w.target.Exercise(contractTargetRef, 5)
	w.clock.Set(w.spec.Deadline.Add(time.Second))

	rec, err := ctl.Reconcile(ctx, w.key())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec.State != episode.FaultRemoved && rec.State != episode.FaultRecoveryVerified {
		t.Fatalf("own record state %s: scoping blocked the controller's own work", rec.State)
	}
}

func TestSameEpisodeAndFaultInDifferentWorldCannotRewriteJournal(t *testing.T) {
	a, pa := replacementWorld(t)
	ctx := testCtx(t)
	ownerA := "world-a-namespace-a"
	ctlA := scopedControllerWithResolve(t, a.journal, pa.ctrl.resolve, a.clock.Now, a.spec.EpisodeID, ownerA)
	ph, err := a.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, err := ctlA.Inject(ctx, pa.res, a.spec, ph)
	if err != nil {
		t.Fatal(err)
	}

	b, pb := replacementWorld(t)
	ctlB := scopedControllerWithResolve(t, a.journal, pb.ctrl.resolve, b.clock.Now, a.spec.EpisodeID, "world-b-namespace-b")
	if err := ctlB.Cleanup(ctx); err != nil {
		t.Fatalf("foreign cleanup report: %v", err)
	}
	after, err := a.store.Get(ctx, before.Key())
	if err != nil {
		t.Fatal(err)
	}
	if after.Version != before.Version || after.State != before.State {
		t.Fatalf("world B rewrote world A: before=%+v after=%+v", before, after)
	}
	if got := a.counters().Present; got != 1 {
		t.Fatalf("world B changed world A mutation count to %d", got)
	}
	foreign := ctlB.ForeignRecords()
	if len(foreign) != 1 || foreign[0] != before.Key() {
		t.Fatalf("foreign records=%v", foreign)
	}
}

func TestSameWorldRestartCanCleanItsOwnRecord(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	const owner = "world-a-namespace-a"
	first := scopedControllerWithResolve(t, w.journal, p.ctrl.resolve, w.clock.Now, w.spec.EpisodeID, owner)
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Inject(ctx, p.res, w.spec, ph); err != nil {
		t.Fatal(err)
	}
	w.clock.Set(w.spec.Deadline.Add(time.Second))
	restarted := scopedControllerWithResolve(t, w.journal, p.ctrl.resolve, w.clock.Now, w.spec.EpisodeID, owner)
	if err := restarted.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.counters().Present; got != 0 {
		t.Fatalf("same-world restart left %d mutation(s)", got)
	}
}

func TestScopedControllerRejectsStaleUnownedRecord(t *testing.T) {
	w, p := replacementWorld(t)
	ctx := testCtx(t)
	before := injectForReplacement(t, w, p) // legacy unscoped record: no world owner
	ctl := scopedControllerWithResolve(t, w.journal, p.ctrl.resolve, w.clock.Now, w.spec.EpisodeID, "current-world")
	if err := ctl.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := w.store.Get(ctx, before.Key())
	if err != nil {
		t.Fatal(err)
	}
	if after.Version != before.Version || w.counters().Present != 1 {
		t.Fatalf("stale unowned record was operated on: before=%+v after=%+v", before, after)
	}
}
