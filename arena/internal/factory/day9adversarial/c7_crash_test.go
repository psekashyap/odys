package day9adversarial

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

func firstHealthy(t *testing.T, f *fx) int64 {
	t.Helper()
	s, ok := firstSlot(f.previewSchedule(), factory.EpisodeModeHealthy)
	if !ok {
		t.Skip("BLOCKED: no HEALTHY slot")
	}
	return s.Sequence
}

// C7: crash recovery and unsafe replay. A crash at or after EPISODE_START
// -> H30 IN_FLIGHT_INTERRUPTED (REVIEW), slot consumed, never re-run; before
// START -> the slot is re-preflighted and runs exactly once. Duplicate slot
// execution -> H28. A second controller -> H07.
func TestA7_C7_CrashAndReplay(t *testing.T) {
	kinds := []struct {
		kind    string
		started bool
	}{
		{productionrun.KindSlotSelected, false}, {productionrun.KindPlanned, false}, {productionrun.KindPreflightOK, false},
		{productionrun.KindStart, true}, {productionrun.KindObservation, true}, {productionrun.KindEpisodeReturned, true},
		{productionrun.KindArchiveVerified, true}, {productionrun.KindCleanupVerified, true}, {productionrun.KindAdmission, true},
		{productionrun.KindTruthRecorded, true}, {productionrun.KindDQVerified, true}, {productionrun.KindPostflightOK, true},
		{productionrun.KindClosed, false},
	}
	for i, k := range kinds {
		k := k
		first := i == 0
		t.Run("C7a_crash_after_"+k.kind, func(t *testing.T) {
			f := newFx(t, healthyOnly())
			seq := firstHealthy(t, f)
			_, err := f.run(0, func(cfg *productionrun.Config) { cfg.CrashAfter, cfg.CrashAfterSequence = k.kind, seq })
			if err == nil || errors.Is(err, productionrun.ErrStopped) {
				t.Fatalf("setup: expected a simulated crash, got %v", err)
			}
			if first {
				// The dead holder's lock is never stolen.
				_, lerr := f.run(1, nil)
				mustPass(t, "C7a.lock", "restart with the crashed holder's lock present is refused (stale lock never stolen), no slot executed",
					"run_err="+errString(lerr)+" runner_calls="+itoa(f.totalRuns()), lerr != nil && f.runs(seq) <= 1)
			}
			runsAtCrash := f.runs(seq)
			_ = os.Remove(filepath.Join(f.controlDir(), "RUN.lock")) // human removes the stale lock
			o := runOutcome(t, f, 1, nil)
			st := f.mustStatus()
			g := st.Gen(seq)
			closing := ""
			if g != nil && g.Closing != nil {
				closing = g.Closing.Outcome + "/" + string(g.Closing.StopRule)
			}
			obs := o.String() + " slot_closing=" + closing + " runner_calls_at_crash=" + itoa(runsAtCrash) + " runner_calls_now=" + itoa(f.runs(seq))
			var ok bool
			id := "C7a." + k.kind
			switch {
			case k.started:
				ok = o.err != nil && o.last.Rule == "H30" && closing == productionrun.OutcomeInterrupted+"/H30" && f.runs(seq) == runsAtCrash && runsAtCrash <= 1
				mustPass(t, id, "H30 REVIEW, slot closed INTERRUPTED, never re-run", obs, ok)
				// After the human resolution the next slot runs; seq never again.
				f.genuineResume("H30")
				_, err := f.run(1, nil)
				mustPass(t, id+".after", "resume continues past the consumed slot without re-running it", "run_err="+errString(err)+" runner_calls="+itoa(f.runs(seq)),
					err == nil && f.runs(seq) == runsAtCrash)
			case k.kind == productionrun.KindClosed:
				ok = o.err == nil && f.runs(seq) == 1
				mustPass(t, id, "restart continues with the next slot; the closed slot is not re-run", obs, ok)
			default:
				ok = o.err == nil && f.runs(seq) == 1 && strings.HasPrefix(closing, productionrun.OutcomeAccepted)
				mustPass(t, id, "pre-START crash: slot re-preflighted and run exactly once", obs, ok)
			}
		})
	}
	t.Run("C7b_run_dir_exists_before_PLAN_H28", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		seq := firstHealthy(t, f)
		_, _ = f.run(0, func(cfg *productionrun.Config) {
			cfg.CrashAfter, cfg.CrashAfterSequence = productionrun.KindSlotSelected, seq
		})
		_ = os.Remove(filepath.Join(f.controlDir(), "RUN.lock"))
		runDir := filepath.Join(production.Layout{Root: f.root}.EpisodeDir(seq), "run")
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C7b", "H28 ABORT at PLAN, runner not invoked", o.String(), o.err != nil && o.last.Rule == "H28" && o.aborted && f.runs(seq) == 0)
	})
	t.Run("C7c_run_dir_appears_between_PLANNED_and_START_H28", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		seq := firstHealthy(t, f)
		_, _ = f.run(0, func(cfg *productionrun.Config) {
			cfg.CrashAfter, cfg.CrashAfterSequence = productionrun.KindPlanned, seq
		})
		_ = os.Remove(filepath.Join(f.controlDir(), "RUN.lock"))
		st := f.mustStatus()
		g := st.Gen(seq)
		if g == nil || g.Planned == nil {
			t.Fatal("setup: slot not planned")
		}
		if err := os.MkdirAll(g.Planned.RunDir, 0o700); err != nil {
			t.Fatal(err)
		}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C7c", "H28 ABORT before START, runner not invoked", o.String(), o.err != nil && o.last.Rule == "H28" && f.runs(seq) == 0)
	})
	t.Run("C7d_second_controller_instance_H07", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		var bErr error
		bRan := 0
		once := false
		f.Runner = runnerHook{inner: f.Runner, fn: func(p production.SlotPlan) {
			if once {
				return
			}
			once = true
			// A second controller on the same root while the first holds the
			// lock and runs an episode.
			b := f.controller(func(cfg *productionrun.Config) {
				cfg.PID = 7008
				cfg.Alive = func(campaignrun.LockInfo) bool { return true }
			})
			before := f.totalRuns()
			_, bErr = b.Run(context.Background(), f.auth, f.authSHA)
			bRan = f.totalRuns() - before
		}}
		o := runOutcome(t, f, 0, nil)
		mustPass(t, "C7d.B", "second instance refused H07, executes nothing", "b_err="+errString(bErr)+" b_runner_calls="+itoa(bRan),
			bErr != nil && strings.Contains(bErr.Error(), "H07") && bRan == 0)
		mustPass(t, "C7d.A", "first instance stops H07 at its next boundary (foreign latch)", o.String(), o.err != nil && o.last.Rule == "H07")
	})
	t.Run("C7e_other_controller_observed_H07", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if phase == canary.PhasePreflight {
				o.OtherControllers = []string{"pid 9999 arena-factory-production run"}
			}
		}}
		o := runOutcome(t, f, 0, nil)
		mustPass(t, "C7e", "H07 ABORT, no START", o.String(), o.err != nil && o.last.Rule == "H07" && o.runs == 0)
	})
	t.Run("C7f_resume_takes_no_run_lock_W2_RA", func(t *testing.T) {
		f := pausedOnH27(t)
		f.humanReview("H27")
		// A live controller holds RUN.lock; Resume must not write the ledger
		// concurrently with it.
		lock, err := productionrun.AcquireLock(filepath.Join(f.controlDir(), "RUN.lock"), campaignrun.LockInfo{PID: 7009, Host: "a7"},
			func(campaignrun.LockInfo) bool { return true })
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		defer lock.Release()
		path, sum := f.writeResolution("H27", production.CampaignID)
		// The resuming controller must see the holder as LIVE (otherwise a
		// refusal would only show the stale-lock rule, not single-writer).
		live := func(campaignrun.LockInfo) bool { return true }
		rerr := f.controller(func(cfg *productionrun.Config) { cfg.Alive = live }).Resume(path, sum, a7Human)
		st := f.mustStatus()
		stale := rerr != nil && strings.Contains(rerr.Error(), "stale")
		result(t, "C7f", "Resume refuses while a LIVE holder has RUN.lock (single writer), stop stays open",
			"resume_err="+errString(rerr)+" refused_as_stale="+btoa(stale)+" unresolved="+stopName(st.Unresolved),
			rerr != nil && !stale && st.Unresolved != nil)
	})
}
