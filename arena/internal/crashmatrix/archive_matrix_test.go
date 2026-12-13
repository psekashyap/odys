package crashmatrix

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

const archiveEpisode = "ep-cp7-archive"

// archiveInput builds one ARCHIVED episode's material through the landed
// episode, plan and evaluator APIs. variant changes only raw observation bytes, giving a
// second, conflicting archive for the same episode.
func archiveInput(t *testing.T, variant string) episodestore.Input {
	t.Helper()
	plan := episode.EpisodePlan{
		ID:                "plan-" + archiveEpisode,
		Arm:               episode.ArmFaulted,
		Traffic:           trafficprofile.Profile{Kind: trafficprofile.Burst, BaseRPS: 5, PeakRPS: 20, BurstDuration: 10 * time.Second, BurstPeriod: time.Minute},
		ObservationWindow: 10 * time.Minute,
		Faults: []episode.FaultSchedule{
			{FaultID: "F-REDIS-LATENCY", Offset: 2 * time.Minute, TTL: 2 * time.Minute, Expected: episode.ExpectedRequired},
		},
	}
	truth, err := evaluator.NewTruth(evaluator.TruthInput{
		EpisodeID: archiveEpisode,
		Plan:      plan,
		Bindings: map[string]evaluator.FaultBinding{
			"F-REDIS-LATENCY": {
				Target:       evaluator.FaultTarget{Service: "svc-cart", Slot: "d1", ProviderKind: provider.KindRedis, ProviderRef: "redis/cache-a"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"latency_ms": 200},
			},
		},
		Seeds: evaluator.Seeds{World: 7, Episode: 11},
		World: evaluator.WorldIdentity{
			WorldBundleSHA256: strings.Repeat("a", 64), WorldTruthSHA256: strings.Repeat("b", 64), GeneratorSHA: "gen-cp7",
		},
		Slots: map[string]config.SlotGroundTruth{"svc-cart": {Datastores: map[string]string{"d1": "cache-a"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := evaluator.Seal(truth)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := evaluator.DeriveOutcome(sealed, []evaluator.FaultResult{{
		FaultID: "F-REDIS-LATENCY", Actuation: episode.ActuationApplied, Effect: episode.EffectObserved,
		Recovery: episode.RecoveryRecovered, AppliedAt: epoch.Add(2 * time.Minute), RemovedAt: epoch.Add(4 * time.Minute),
	}})
	if err != nil {
		t.Fatal(err)
	}
	view, err := brainview.Build(brainview.Input{Window: brainview.Window{Start: epoch, End: epoch.Add(10 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}

	return episodestore.Input{
		Sealed:       archivedEpisode(t),
		BrainView:    view,
		Truth:        sealed,
		Outcome:      outcome,
		Observations: episodestore.Observations{Logs: []byte(`{"raw":"logs","variant":"` + variant + `"}`)},
	}
}

func archivedEpisode(t *testing.T) episode.SealedEpisode {
	t.Helper()
	sched, err := episode.NewInterventionScheduler()
	if err != nil {
		t.Fatal(err)
	}
	ep, err := episode.NewEpisode(archiveEpisode, sched)
	if err != nil {
		t.Fatal(err)
	}
	adv := func(states ...episode.EpisodeState) {
		for _, s := range states {
			if err := ep.Advance(s); err != nil {
				t.Fatalf("advance %s: %v", s, err)
			}
		}
	}
	adv(episode.EpisodeMaterialized, episode.EpisodeDeploying, episode.EpisodeReady, episode.EpisodeWarming,
		episode.EpisodeBaselineCaptured, episode.EpisodeTruthSealed, episode.EpisodeObserving)
	if err := ep.StartInterventions(ctxT(t), func(context.Context, *episode.FaultLifecycle) error { return nil }); err != nil {
		t.Fatal(err)
	}
	<-ep.Scheduler().RecoveryPhaseReached()
	adv(episode.EpisodeRecoveryObserving)
	<-ep.Scheduler().Done()
	adv(episode.EpisodeValidating)
	if _, err := ep.Validate(); err != nil {
		t.Fatal(err)
	}
	adv(episode.EpisodeArchiving, episode.EpisodeArchived)
	sealed, err := ep.Seal()
	if err != nil {
		t.Fatal(err)
	}

	return sealed
}

// archiveState is what a brand-new store reports for the episode.
type archiveState struct {
	finalized bool
	sha       string
}

// observeArchive opens the episode through a brand-new store and both
// readers. Anything but "not finalized" or "fully verified" is a violation:
// a partial archive must never be readable, a complete one never corrupt.
func observeArchive(ctx context.Context, d *disk, sealed episode.SealedEpisode, want string) (archiveState, error) {
	s, err := episodestore.NewLocalStore(d.path("store"), d.view(newPlan(0)))
	if err != nil {
		return archiveState{}, err
	}
	ev, evErr := s.OpenEvaluator(archiveEpisode)
	_, brErr := s.OpenBrain(archiveEpisode)
	if (evErr == nil) != (brErr == nil) {
		return archiveState{}, fmt.Errorf("readers disagree: evaluator %v, brain %v", evErr, brErr)
	}
	if evErr != nil {
		if !errors.Is(evErr, episodestore.ErrNotFinalized) {
			return archiveState{}, fmt.Errorf("fresh reader: %w", evErr)
		}
		env, err := episode.NewRunEnvelope(sealed)
		if err != nil {
			return archiveState{}, err
		}
		if _, err := s.BeginEnvelope(ctx, env); !errors.Is(err, episodestore.ErrNotFinalized) {
			return archiveState{}, fmt.Errorf("envelope began on an unfinalized episode: %v", err)
		}

		return archiveState{}, nil
	}
	if want != "" && ev.ArchiveSHA256() != want {
		return archiveState{}, fmt.Errorf("finalized archive %s, want %s", ev.ArchiveSHA256(), want)
	}

	return archiveState{finalized: true, sha: ev.ArchiveSHA256()}, nil
}

// finalizeOnce runs Finalize in a process with the given plan.
func finalizeOnce(ctx context.Context, d *disk, plan *crashPlan, in episodestore.Input) (episodestore.Result, error) {
	s, err := episodestore.NewLocalStore(d.path("store"), d.view(plan))
	if err != nil {
		return episodestore.Result{}, err
	}

	return s.Finalize(ctx, in)
}

// Archive finalization interrupted at every effect (store open included), by
// a process crash or a power loss, then a second interruption of the retry at
// every one of its effects. Invariants after each restart:
//   - a brand-new store sees either "not finalized" or the one fully verified
//     archive, never anything partial or corrupt, and both readers agree;
//   - a Finalize that returned success is still finalized after power loss;
//   - an envelope cannot begin on an unfinalized episode;
//   - a retry with the same input always converges to the same archive SHA;
//   - once committed, different content is ErrConflictingArchive.
func TestArchiveFinalizationCrashMatrix(t *testing.T) {
	in := archiveInput(t, "a")
	conflicting := archiveInput(t, "b")

	var want string
	var n int
	{
		d := newDisk(t)
		plan := newPlan(0)
		res, err := finalizeOnce(ctxT(t), d, plan, in)
		if err != nil {
			t.Fatal(err)
		}
		want, n = res.ArchiveSHA256, plan.effects()
	}
	t.Logf("store open + Finalize: %d effects", n)

	for _, powerLoss := range []bool{false, true} {
		powerLoss := powerLoss
		t.Run(fmt.Sprintf("power-loss=%v", powerLoss), func(t *testing.T) {
			t.Parallel()
			restart := func(d *disk) {
				if powerLoss {
					d.PowerLoss(t)
				}
			}
			cells := 0
			defer func() { t.Logf("%d finalization cells", cells) }()
			for k1 := 1; k1 <= n+1; k1++ {
				// Count the retry's effects after this first interruption.
				m := 0
				{
					ctx := ctxT(t)
					d := newDisk(t)
					_, _ = finalizeOnce(ctx, d, newPlan(k1), in)
					restart(d)
					plan := newPlan(0)
					if _, err := finalizeOnce(ctx, d, plan, in); err != nil {
						t.Fatalf("k1=%d retry: %v", k1, err)
					}
					m = plan.effects()
				}
				for k2 := 0; k2 <= m; k2++ {
					cells++
					if err := archiveCell(ctxT(t), t, powerLoss, k1, k2, in, conflicting, want); err != nil {
						t.Fatalf("crash-before-effects=[%d,%d]: %v", k1, k2, err)
					}
				}
			}
		})
	}
}

// archiveCell: first process dies before effect k1, the retry (if k2 > 0)
// dies before its effect k2, a final process finishes.
func archiveCell(ctx context.Context, t *testing.T, powerLoss bool, k1, k2 int, in, conflicting episodestore.Input, want string) error {
	d := newDisk(t)
	restart := func() {
		if powerLoss {
			d.PowerLoss(t)
		}
	}
	plan := newPlan(k1)
	res, err := finalizeOnce(ctx, d, plan, in)
	if err != nil && !plan.isDead() {
		return fmt.Errorf("finalize failed without crashing: %w", err)
	}
	acked := err == nil
	restart()
	st, err := observeArchive(ctx, d, in.Sealed, want)
	if err != nil {
		return fmt.Errorf("after first interruption: %w\n  %s", err, plan)
	}
	if acked && (!st.finalized || res.ArchiveSHA256 != want) {
		return fmt.Errorf("Finalize returned success but a fresh store reads finalized=%v\n  %s", st.finalized, plan)
	}

	if k2 > 0 {
		retry := newPlan(k2)
		if _, err := finalizeOnce(ctx, d, retry, in); err != nil && !retry.isDead() {
			return fmt.Errorf("retry failed without crashing: %w", err)
		}
		restart()
		if _, err := observeArchive(ctx, d, in.Sealed, want); err != nil {
			return fmt.Errorf("after second interruption: %w\n  %s\n  --\n  %s", err, plan, retry)
		}
	}

	final, err := finalizeOnce(ctx, d, newPlan(0), in)
	if err != nil || final.ArchiveSHA256 != want {
		return fmt.Errorf("final retry: %+v %v", final, err)
	}
	if st, err := observeArchive(ctx, d, in.Sealed, want); err != nil || !st.finalized {
		return fmt.Errorf("after final retry: %+v %v", st, err)
	}
	if _, err := finalizeOnce(ctx, d, newPlan(0), conflicting); !errors.Is(err, episodestore.ErrConflictingArchive) {
		return fmt.Errorf("conflicting content after commit: %v", err)
	}
	d.checkMirror(t)

	return nil
}

// Four stores finalize the same episode concurrently, two with content A and
// two with content B: exactly one archive commits, its twin reports it
// already finalized, both writers of the other content get
// ErrConflictingArchive, and a fresh reader sees exactly the winner.
func TestConcurrentFinalizeOneArchiveCommits(t *testing.T) {
	ctx := ctxT(t)
	d := newDisk(t)
	ins := []episodestore.Input{archiveInput(t, "a"), archiveInput(t, "b"), archiveInput(t, "a"), archiveInput(t, "b")}
	start := make(chan struct{})
	type out struct {
		res episodestore.Result
		err error
	}
	outs := make(chan out, len(ins))
	for _, in := range ins {
		in := in
		s, err := episodestore.NewLocalStore(d.path("store"), d.view(newPlan(0)))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			res, err := s.Finalize(ctx, in)
			outs <- out{res, err}
		}()
	}
	close(start)
	shas := map[string]int{}
	conflicts := 0
	for range ins {
		o := <-outs
		switch {
		case o.err == nil:
			shas[o.res.ArchiveSHA256]++
		case errors.Is(o.err, episodestore.ErrConflictingArchive):
			conflicts++
		default:
			t.Fatalf("finalize: %v", o.err)
		}
	}
	if len(shas) != 1 || conflicts != 2 {
		t.Fatalf("committed %v, conflicts %d", shas, conflicts)
	}
	for sha := range shas {
		if st, err := observeArchive(ctx, d, ins[0].Sealed, sha); err != nil || !st.finalized {
			t.Fatalf("reader: %+v %v", st, err)
		}
	}
}

var envelopePaths = map[string][]episode.EnvelopeState{
	"clean":  {episode.EnvelopeDestroying, episode.EnvelopeDestroyed, episode.EnvelopeComplete},
	"failed": {episode.EnvelopeDestroying, episode.EnvelopeFailedCleanup},
	"early":  {episode.EnvelopeFailedCleanup},
}

// runCleanup is one cleanup process: it reads the envelope (beginning it if
// no durable record exists) and advances it along path to its end.
func runCleanup(ctx context.Context, d *disk, plan *crashPlan, sealed episode.SealedEpisode, path []episode.EnvelopeState) (episodestore.EnvelopeRecord, error) {
	s, err := episodestore.NewLocalStore(d.path("store"), d.view(plan))
	if err != nil {
		return episodestore.EnvelopeRecord{}, err
	}
	rec, err := s.Envelope(archiveEpisode)
	if errors.Is(err, episodestore.ErrEnvelopeNotFound) {
		env, err := episode.NewRunEnvelope(sealed)
		if err != nil {
			return episodestore.EnvelopeRecord{}, err
		}
		if rec, err = s.BeginEnvelope(ctx, env); err != nil {
			return rec, err
		}
	} else if err != nil {
		return rec, err
	}
	for _, to := range path {
		if onPath(rec.History, to) {
			continue
		}
		if rec, err = s.AdvanceEnvelope(ctx, archiveEpisode, rec.Version, to); err != nil {
			return rec, err
		}
	}

	return rec, nil
}

func onPath(history []episode.EnvelopeState, s episode.EnvelopeState) bool {
	for _, h := range history {
		if h == s {
			return true
		}
	}

	return false
}

// RunEnvelope cleanup interrupted at every effect of the cleanup process, by
// a process crash or a power loss, twice. Invariants:
//   - the sealed episode directory is byte-identical throughout and its
//     archive still verifies to the same SHA (post-archive operations never
//     mutate the sealed episode);
//   - a fresh store reads either no envelope or a valid one whose history is
//     a prefix of the cleanup path, never a corrupt record;
//   - an acknowledged advance is never lost to a power loss;
//   - a restarted cleanup converges to the path's terminal state with the
//     matching CleanupOutcome, and a terminal envelope never changes again.
func TestRunEnvelopeCleanupCrashMatrix(t *testing.T) {
	in := archiveInput(t, "a")
	for name, path := range envelopePaths {
		for _, powerLoss := range []bool{false, true} {
			name, path, powerLoss := name, path, powerLoss
			t.Run(fmt.Sprintf("%s/power-loss=%v", name, powerLoss), func(t *testing.T) {
				t.Parallel()
				ctx := ctxT(t)
				base := newDisk(t)
				res, err := finalizeOnce(ctx, base, newPlan(0), in)
				if err != nil {
					t.Fatal(err)
				}
				probe := base.clone(t)
				plan := newPlan(0)
				if _, err := runCleanup(ctx, probe, plan, in.Sealed, path); err != nil {
					t.Fatal(err)
				}
				n := plan.effects()
				t.Logf("cleanup process: %d effects, %d cells", n, (n+1)*(n+2))
				for k1 := 1; k1 <= n+1; k1++ {
					for k2 := 0; k2 <= n+1; k2++ {
						if err := envelopeCell(ctxT(t), t, base.clone(t), res, in, path, powerLoss, k1, k2); err != nil {
							t.Fatalf("crash-before-effects=[%d,%d]: %v", k1, k2, err)
						}
					}
				}
			})
		}
	}
}

// envelopeCell runs one cell on d, a disk holding the durably finalized
// archive res.
func envelopeCell(ctx context.Context, t *testing.T, d *disk, res episodestore.Result, in episodestore.Input,
	path []episode.EnvelopeState, powerLoss bool, k1, k2 int,
) error {
	sealedDir := d.path("store", "episodes", archiveEpisode)
	before := snapshot(t, sealedDir)
	full := append([]episode.EnvelopeState{episode.EnvelopeArchived}, path...)

	check := func(stage string, ackedAt int) (int, error) {
		if !sameSnapshot(before, snapshot(t, sealedDir)) {
			return 0, fmt.Errorf("%s: sealed episode directory changed", stage)
		}
		if st, err := observeArchive(ctx, d, in.Sealed, res.ArchiveSHA256); err != nil || !st.finalized {
			return 0, fmt.Errorf("%s: archive %+v %v", stage, st, err)
		}
		s, err := episodestore.NewLocalStore(d.path("store"), d.view(newPlan(0)))
		if err != nil {
			return 0, err
		}
		rec, err := s.Envelope(archiveEpisode)
		if errors.Is(err, episodestore.ErrEnvelopeNotFound) {
			if ackedAt > 0 {
				return 0, fmt.Errorf("%s: acknowledged envelope lost", stage)
			}

			return 0, nil
		}
		if err != nil {
			return 0, fmt.Errorf("%s: envelope unreadable: %w", stage, err)
		}
		if rec.ArchiveSHA256 != res.ArchiveSHA256 || len(rec.History) > len(full) {
			return 0, fmt.Errorf("%s: envelope %+v", stage, rec)
		}
		for i, s := range rec.History {
			if full[i] != s {
				return 0, fmt.Errorf("%s: history %v is not a prefix of %v", stage, rec.History, full)
			}
		}
		if len(rec.History) < ackedAt {
			return 0, fmt.Errorf("%s: acknowledged state %s lost, record at %s", stage, full[ackedAt-1], rec.State)
		}

		return len(rec.History), nil
	}

	// acked is the history length the crashed process was told is durable.
	acked := 0
	for i, k := range []int{k1, k2} {
		if k == 0 {
			continue
		}
		plan := newPlan(k)
		rec, err := runCleanup(ctx, d, plan, in.Sealed, path)
		if err != nil && !plan.isDead() {
			return fmt.Errorf("cleanup %d failed without crashing: %w", i+1, err)
		}
		if err == nil {
			acked = len(rec.History)
		}
		if powerLoss {
			d.PowerLoss(t)
		}
		got, err := check(fmt.Sprintf("after interruption %d", i+1), acked)
		if err != nil {
			return fmt.Errorf("%w\n  %s", err, plan)
		}
		// What a fresh store now reads is what the next interruption must
		// not lose: after a power loss it is the durable image; without one
		// no later power loss happens in this cell.
		acked = got
	}

	rec, err := runCleanup(ctx, d, newPlan(0), in.Sealed, path)
	if err != nil {
		return fmt.Errorf("final cleanup: %w", err)
	}
	terminal := full[len(full)-1]
	wantCleanup := episode.CleanupClean
	if terminal == episode.EnvelopeFailedCleanup {
		wantCleanup = episode.CleanupFailed
	}
	if rec.State != terminal || rec.Cleanup != wantCleanup {
		return fmt.Errorf("final envelope %s/%s", rec.State, rec.Cleanup)
	}
	if _, err := check("final", len(full)); err != nil {
		return err
	}
	// Terminal is immutable: no edge out, record unchanged.
	s, err := episodestore.NewLocalStore(d.path("store"), d.view(newPlan(0)))
	if err != nil {
		return err
	}
	for _, to := range []episode.EnvelopeState{episode.EnvelopeDestroying, episode.EnvelopeFailedCleanup, episode.EnvelopeComplete} {
		if _, err := s.AdvanceEnvelope(ctx, archiveEpisode, rec.Version, to); err == nil {
			return fmt.Errorf("terminal envelope advanced to %s", to)
		}
	}
	if again, err := s.Envelope(archiveEpisode); err != nil || again.Version != rec.Version {
		return fmt.Errorf("terminal envelope changed: %+v %v", again, err)
	}
	d.checkMirror(t)

	return nil
}
