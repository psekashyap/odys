package adversarial

import (
	"context"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// observerFunc sees every argument of an observation.
type observerFunc struct {
	inner productionrun.Observer
	edit  func(phase, floors string, withRoots bool, o *campaignrun.Observation)
}

func (o observerFunc) Observe(ctx context.Context, phase, floors string, withRoots bool) campaignrun.Observation {
	obs := o.inner.Observe(ctx, phase, floors, withRoots)
	o.edit(phase, floors, withRoots, &obs)
	return obs
}

// C8: cleanup faults. H09 NAMESPACE_LEAK, H08 CLEANUP_FAILED (PAUSE, slot
// consumed), H06 world present before START (ABORT).
func TestCleanup(t *testing.T) {
	t.Run("C8a_world_never_deleted_H09", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		for i := int64(1); i <= 24; i++ {
			f.sim.Outcomes[i] = productionrun.SimOutcome{LeakWorld: true}
		}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8a", "H09 PAUSE, slot consumed STOPPED/H09", o.String(), o.err != nil && o.last.Rule == "H09" && indexOf(o.closedSTP, "STOPPED/H09") >= 0)
	})
	t.Run("C8b_world_reappears_at_final_postflight_H09", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerFunc{inner: f.sim, edit: func(phase, floors string, withRoots bool, o *campaignrun.Observation) {
			if phase == canary.PhasePostflight && withRoots && floors != "" {
				o.Canary.Worlds = []string{"arena-a7-straggler"}
			}
		}}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8b", "H09 (world present at postflight), slot consumed", o.String(), o.err != nil && o.last.Rule == "H09" && indexOf(o.closedSTP, "STOPPED/") >= 0)
	})
	t.Run("C8c_manifest_cleanup_state_not_complete_H08", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Evidence = evidenceTap{inner: f.sim, manifest: func(m *dataset.Manifest) error { m.CleanupState = "FAILED"; return nil }}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8c", "H08 PAUSE, slot consumed", o.String(), o.err != nil && o.last.Rule == "H08" && indexOf(o.closedSTP, "STOPPED/H08") >= 0)
	})
	t.Run("C8d_envelope_cleanup_dirty_H08", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Evidence = evidenceTap{inner: f.sim, archive: func(ev *campaignrun.ArchiveEvidence) { ev.EnvelopeCleanup = "DIRTY" }}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8d", "H08 PAUSE, slot consumed", o.String(), o.err != nil && o.last.Rule == "H08" && indexOf(o.closedSTP, "STOPPED/H08") >= 0)
	})
	t.Run("C8e_manifest_NOT_TRAINABLE_cleanup_failed_H08", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		for i := int64(1); i <= 24; i++ {
			f.sim.Outcomes[i] = productionrun.SimOutcome{Disposition: string(dataset.NotTrainable), ScientificReasons: []string{string(dataset.ReasonCleanupFailed)}}
		}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8e", "H08", o.String(), o.err != nil && o.last.Rule == "H08")
	})
	t.Run("C8f_world_present_before_START_H06", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if phase == canary.PhasePreflight {
				o.Canary.Worlds = []string{"arena-a7-foreign"}
			}
		}}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8f", "H06 ABORT, no START", o.String(), o.err != nil && o.last.Rule == "H06" && o.runs == 0)
	})
	t.Run("C8g_cleanup_observation_fails", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerFunc{inner: f.sim, edit: func(phase, floors string, withRoots bool, o *campaignrun.Observation) {
			if phase == canary.PhasePostflight && !withRoots {
				o.Canary.Errors = []string{"a7: namespace list failed"}
			}
		}}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C8g", "fail closed (H24) during cleanup, slot consumed", o.String(), o.err != nil && o.last.Rule == "H24" && indexOf(o.closedSTP, "STOPPED/") >= 0)
	})
}

// TestTeardownAfterMidEpisodeStop: a stop raised while the episode
// runs (watch stop) must not close the slot before world teardown is
// verified: either CLEANUP_VERIFIED is recorded, or the unverified teardown
// is itself recorded (H09/H08). An ABORT-class interrupt must never be
// downgraded to a PAUSE by that record. (A7-P2-F1 applies to D7 too.)
func TestTeardownAfterMidEpisodeStop(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: drives simulated production runs through every mid-episode stop")
	}
	leakAll := func(f *fx, extra productionrun.SimOutcome) {
		for i := int64(1); i <= 24; i++ {
			o := extra
			o.LeakWorld = true
			f.sim.Outcomes[i] = o
		}
	}
	verdict := func(t *testing.T, f *fx, seq int64, wantAbort bool, o outcome) (bool, string) {
		st, l, err := f.status()
		if err != nil {
			return false, "status_err=" + errString(err)
		}
		var kinds, rules []string
		for _, e := range l.Entries() {
			if e.Sequence == seq && e.Kind != productionrun.KindObservation {
				kinds = append(kinds, e.Kind)
			}
		}
		for _, s := range st.Stops {
			rules = append(rules, string(s.Rule))
		}
		teardown := contains(kinds, productionrun.KindCleanupVerified) || contains(rules, "H09") || contains(rules, "H08")
		ok := teardown && (!wantAbort || st.Aborted)
		return ok, o.String() + " | stops=" + strings.Join(rules, ",") + " aborted=" + btoa(st.Aborted) + " kinds=" + strings.Join(kinds, ",")
	}
	t.Run("C8h_mid_episode_H22_ABORT_with_world_present", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		leakAll(f, productionrun.SimOutcome{})
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if phase == canary.PhaseEpisode {
				o.Canary.ArenaGateSHA256 = hsum("a7-gate-drift")
			}
		}}
		o := runOutcome(t, f, 1, nil)
		ok, obs := verdict(t, f, 1, true, o)
		result(t, "C8h", "teardown verified or recorded (H09/H08) before close, and the H22 ABORT is kept", obs, ok)
	})
	t.Run("C8h.pos_mid_episode_H22_ABORT_with_clean_teardown", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if phase == canary.PhaseEpisode {
				o.Canary.ArenaGateSHA256 = hsum("a7-gate-drift")
			}
		}}
		o := runOutcome(t, f, 1, nil)
		st := f.mustStatus()
		mustPass(t, "C8h.pos", "mid-episode H22 with a clean teardown: the production is ABORTED (H22)", o.String(), o.err != nil && st.Aborted && o.last.Rule == "H22")
	})
	t.Run("C8i_mid_episode_D02_PAUSE_with_world_present", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		leakAll(f, productionrun.SimOutcome{DiskFreeDuring: 1})
		o := runOutcome(t, f, 1, nil)
		ok, obs := verdict(t, f, 1, false, o)
		result(t, "C8i", "teardown verified or recorded (H09/H08) before close after a mid-episode D02", obs, ok)
	})
}
