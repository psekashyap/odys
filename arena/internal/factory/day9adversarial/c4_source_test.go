package day9adversarial

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// outcome summarises one controller invocation for a control.
type outcome struct {
	err       error
	last      productionrun.Stop
	aborted   bool
	runs      int
	closedSTP string // "<seq>:<outcome>/<stop_rule>" of the newest closed slot
	statusErr error
}

func (o outcome) String() string {
	return "run_err=" + errString(o.err) + " stop=" + string(o.last.Rule) + "/" + string(o.last.Class) + "@" + o.last.Phase +
		" aborted=" + btoa(o.aborted) + " runner_calls=" + itoa(o.runs) + " newest_closed=" + o.closedSTP + " status_err=" + errString(o.statusErr)
}

func runOutcome(t *testing.T, f *fx, stopAfter int, mutate func(*productionrun.Config)) outcome {
	t.Helper()
	before := f.totalRuns()
	_, err := f.run(stopAfter, mutate)
	o := outcome{err: err, runs: f.totalRuns() - before}
	st, _, serr := f.status()
	o.statusErr = serr
	if serr == nil {
		o.last, o.aborted = lastStop(st), st.Aborted
		if g := st.Gen(st.LastClosed()); g != nil && g.Closing != nil {
			o.closedSTP = itoa(int(st.LastClosed())) + ":" + g.Closing.Outcome + "/" + string(g.Closing.StopRule)
		}
	}
	return o
}

// C4: source contamination. H22 SOURCE_AUTHORITY_DRIFT (observed source,
// binaries, image vs the sealed canary authority), H03 PRODUCTION_PROVENANCE
// _MISMATCH (sidecar provenance vs the sealed slot). Also: which configured
// identities are actually cross-checked.
func TestA7_C4_SourceContamination(t *testing.T) {
	drift := []struct {
		id, what, phase string
		edit            func(o *canary.Observation)
	}{
		{"C4a", "source manifest drift at preflight", canary.PhasePreflight, func(o *canary.Observation) { o.SourceManifestSHA256 = hsum("a7-src") }},
		{"C4b", "arena-gate binary drift mid-episode", canary.PhaseEpisode, func(o *canary.Observation) { o.ArenaGateSHA256 = hsum("a7-gate") }},
		{"C4c", "runtime image drift at preflight", canary.PhasePreflight, func(o *canary.Observation) { o.RuntimeImageID = "sha256:" + hsum("a7-img") }},
		{"C4d", "arena-ctl drift at postflight", canary.PhasePostflight, func(o *canary.Observation) { o.ArenaCtlSHA256 = hsum("a7-ctl") }},
	}
	for _, c := range drift {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			f := newFx(t, healthyOnly())
			f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
				if phase == c.phase {
					c.edit(&o.Canary)
				}
			}}
			o := runOutcome(t, f, 0, nil)
			ok := o.err != nil && o.last.Rule == "H22" && o.aborted
			if c.phase == canary.PhasePreflight {
				ok = ok && o.runs == 0
			}
			mustPass(t, c.id, "H22 ABORT ("+c.what+")", o.String(), ok)
		})
	}
	t.Run("C4e_frozen_dataset_mutated", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			o.Canary.FrozenDatasets = map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a7-mutated"}}
		}}
		o := runOutcome(t, f, 0, nil)
		mustPass(t, "C4e", "H14 ABORT", o.String(), o.err != nil && o.last.Rule == "H14" && o.runs == 0)
	})
	prov := []struct {
		id, what, want string
		edit           func(s *factory.DQSidecar)
	}{
		{"C4f", "sidecar generator sha differs", "H03", func(s *factory.DQSidecar) { s.Provenance.GeneratorSHA = "0123456789abcdef0123456789abcdef01234567" }},
		{"C4g", "sidecar authority sha differs", "H03", func(s *factory.DQSidecar) { s.Provenance.CampaignAuthoritySHA256 = hsum("a7-auth") }},
		{"C4h", "sidecar names another generation", "H03", func(s *factory.DQSidecar) { g := int64(999); s.Provenance.CampaignGeneration = &g }},
		{"C4i", "sidecar names another cohort", "H21", func(s *factory.DQSidecar) { s.Provenance.RuntimeCohortID = "a7-other-cohort" }},
		{"C4j", "sidecar has no generation", "H03", func(s *factory.DQSidecar) { s.Provenance.CampaignGeneration = nil }},
	}
	for _, c := range prov {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			f := newFx(t, healthyOnly())
			f.Evidence = evidenceTap{inner: f.sim, sidecar: func(s *factory.DQSidecar) error {
				if s.Provenance != nil {
					p := *s.Provenance
					s.Provenance = &p
				}
				c.edit(s)
				return nil
			}}
			o := runOutcome(t, f, 0, nil)
			mustPass(t, c.id, c.want+" and the slot consumed (closed STOPPED)", o.String(),
				o.err != nil && string(o.last.Rule) == c.want && o.runs == 1 && o.closedSTP != "" && indexOf(o.closedSTP, "STOPPED/"+c.want) >= 0)
		})
	}
	// Configuration consistency: identities the controller is given but may
	// never cross-check (HEALTHY-only authorization: checkReceipt never runs).
	t.Run("C4k_canary_gate_sha_differs_from_authorized_binaries", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		rogue := hsum("a7-rogue-gate")
		f.Observer = observerTap{inner: f.sim, edit: func(_ string, o *campaignrun.Observation) { o.Canary.ArenaGateSHA256 = rogue }}
		o := runOutcome(t, f, 2, func(cfg *productionrun.Config) { cfg.Canary.ArenaGateSHA256 = rogue })
		result(t, "C4k", "refuse: observed/canary gate sha != authorization binaries.arena_gate_sha256 (H22/H03)", o.String(), o.err != nil && o.runs == 0)
	})
	t.Run("C4l_measured_gate_build_differs_from_authorized_binaries_healthy", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		gb := a7GateBuild
		gb.ExecutableSHA256 = hsum("a7-measured-other")
		o := runOutcome(t, f, 2, func(cfg *productionrun.Config) { cfg.GateBuild = gb })
		result(t, "C4l", "refuse: measured arena-gate executable != authorized binary (HEALTHY slots too)", o.String(), o.err != nil && o.runs == 0)
	})
	t.Run("C4m_measured_gate_build_dirty_healthy", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		gb := a7GateBuild
		gb.VCSModified = true
		o := runOutcome(t, f, 2, func(cfg *productionrun.Config) { cfg.GateBuild = gb })
		result(t, "C4m", "refuse: measured arena-gate is vcs_modified=true (HEALTHY slots too)", o.String(), o.err != nil && o.runs == 0)
	})
	t.Run("C4n_measured_gate_revision_differs_from_runtime_healthy", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		gb := a7GateBuild
		gb.VCSRevision = "0123456789abcdef0123456789abcdef01234567"
		o := runOutcome(t, f, 2, func(cfg *productionrun.Config) { cfg.GateBuild = gb })
		result(t, "C4n", "refuse: measured arena-gate revision != runtime generator sha (HEALTHY slots too)", o.String(), o.err != nil && o.runs == 0)
	})
	t.Run("C4o_observation_error_fails_closed", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Observer = observerTap{inner: f.sim, edit: func(phase string, o *campaignrun.Observation) {
			if phase == canary.PhasePreflight {
				o.Canary.Errors = append(o.Canary.Errors, "a7: probe could not read the source manifest")
			}
		}}
		o := runOutcome(t, f, 0, nil)
		mustPass(t, "C4o", "H24 (observation failure fails closed), no START", o.String(), o.err != nil && o.last.Rule == "H24" && o.runs == 0)
	})
}
