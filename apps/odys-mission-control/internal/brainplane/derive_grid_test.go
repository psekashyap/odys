package brainplane_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// Sample-to-step attribution (derive.go): arena's sample instants are the
// window start plus k x 15 s truncated to the millisecond, so a window
// start with sub-millisecond digits puts every sample the same phase
// (under 1 ms) before its step and the step-0 sample before the window.
// Every phase used here is synthetic; no genuine value appears.

func TestStepAttributionBounds(t *testing.T) {
	w := brainplane.Window{DurationS: 60, StepS: 15}
	for _, c := range []struct {
		t    float64
		want int
		ok   bool
	}{
		{15, 1, true},
		{15 - 1e-9, 1, true},        // 1 ns before the step
		{15 - 0.000999999, 1, true}, // 999 999 ns before
		{15 - 0.0010001, 0, false},  // more than 1 ms before: beyond the truncation error
		{15 + 5e-7, 1, true},        // float rounding after the step
		{15 + 2e-6, 0, false},       // after the step: never attributed forward
		{14.5, 0, false},
		{-1e-4, 0, true}, // step 0 by the same rule (Validate refuses negative times before any derivation)
		{60, 4, true},
		{75 - 1e-4, 0, false}, // beyond the last step
	} {
		i, ok := brainplane.StepOf(c.t, w, 5)
		if ok != c.ok || (ok && i != c.want) {
			t.Errorf("t=%v: step %d %v, want %d %v", c.t, i, ok, c.want, c.ok)
		}
	}
}

// shiftArenaView returns v as arena would have captured it with a window
// start phase later: every instant shifted by phase, sample instants then
// truncated to the millisecond, and samples before the new window start
// dropped (brainview keeps samples inside the window only).
func shiftArenaView(v brainplane.ArenaView, phase time.Duration) brainplane.ArenaView {
	sh := func(t time.Time) time.Time { return t.Add(phase) }
	out := v
	out.Window = brainplane.ArenaWindow{Start: sh(v.Window.Start), End: sh(v.Window.End)}
	cov := func(pc brainplane.ArenaPlaneCompleteness) brainplane.ArenaPlaneCompleteness {
		if pc.Covered != nil {
			c := brainplane.ArenaWindow{Start: sh(pc.Covered.Start), End: sh(pc.Covered.End)}
			pc.Covered = &c
		}
		return pc
	}
	out.Completeness = brainplane.ArenaCompleteness{Logs: cov(v.Completeness.Logs), Metrics: cov(v.Completeness.Metrics),
		Traces: cov(v.Completeness.Traces), Kubernetes: cov(v.Completeness.Kubernetes)}
	out.Metrics = nil
	for _, m := range v.Metrics {
		m2 := m
		m2.Samples = nil
		for _, s := range m.Samples {
			at := sh(s.At).Truncate(time.Millisecond)
			if at.Before(out.Window.Start) {
				continue
			}
			m2.Samples = append(m2.Samples, brainplane.ArenaSample{At: at, Value: s.Value})
		}
		out.Metrics = append(out.Metrics, m2)
	}
	out.Logs = append([]brainplane.ArenaLogRecord(nil), v.Logs...)
	for i := range out.Logs {
		out.Logs[i].At = sh(out.Logs[i].At)
	}
	out.Traces = append([]brainplane.ArenaSpan(nil), v.Traces...)
	for i := range out.Traces {
		out.Traces[i].Start, out.Traces[i].End = sh(out.Traces[i].Start), sh(out.Traces[i].End)
	}
	k := v.Kubernetes
	k.Pods = append([]brainplane.ArenaPodStatus(nil), v.Kubernetes.Pods...)
	for i := range k.Pods {
		k.Pods[i].ObservedAt = sh(k.Pods[i].ObservedAt)
	}
	k.Deployments = append([]brainplane.ArenaDeploymentStatus(nil), v.Kubernetes.Deployments...)
	for i := range k.Deployments {
		k.Deployments[i].ObservedAt = sh(k.Deployments[i].ObservedAt)
	}
	k.Events = append([]brainplane.ArenaKubernetesEvent(nil), v.Kubernetes.Events...)
	for i := range k.Events {
		k.Events[i].At = sh(k.Events[i].At)
	}
	out.Kubernetes = k

	return out
}

// shiftEpisode is shiftArenaView at the window-relative level: every
// metric sample phase seconds earlier, the step-0 sample dropped.
func shiftEpisode(ep brainplane.Episode, phase float64) brainplane.Episode {
	out := ep
	out.Metrics = nil
	for _, m := range ep.Metrics {
		m2 := m
		m2.Samples = nil
		for _, s := range m.Samples {
			if s.TS-phase >= 0 {
				m2.Samples = append(m2.Samples, brainplane.Sample{TS: s.TS - phase, V: s.V})
			}
		}
		out.Metrics = append(out.Metrics, m2)
	}

	return out
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// requireShapeEquivalent: the phase-shaped episode derives what the
// on-grid one does, except where the step-0 sample is structurally absent
// (step 1 has no prior sample; one step fewer is expected).
func requireShapeEquivalent(t *testing.T, name string, grid, shaped brainplane.Episode, legacyBlind bool) {
	t.Helper()
	hg, hs := brainplane.DeriveHealth(grid), brainplane.DeriveHealth(shaped)
	if len(hg.Services) != len(hs.Services) {
		t.Fatalf("%s: services %d vs %d", name, len(hg.Services), len(hs.Services))
	}
	defined := 0
	for si := range hg.Services {
		g, s := hg.Services[si], hs.Services[si]
		for i := range g.RPS {
			for _, pair := range [][2][]*float64{{g.RPS, s.RPS}, {g.ErrorRatio, s.ErrorRatio}, {g.P95MS, s.P95MS}} {
				a, b := pair[0][i], pair[1][i]
				switch {
				case i <= 1 && b != nil:
					t.Fatalf("%s: %s step %d defined without a prior in-window sample", name, s.Service, i)
				case i <= 1:
				case (a == nil) != (b == nil) || (a != nil && *a != *b):
					t.Fatalf("%s: %s step %d differs: %v vs %v", name, s.Service, i, a, b)
				case b != nil:
					defined++
				}
			}
		}
	}
	if defined == 0 {
		t.Fatalf("%s: no defined health value", name)
	}
	qg, qs := brainplane.DeriveQuality(grid), brainplane.DeriveQuality(shaped)
	if qs.ExpectedSamples != qg.ExpectedSamples-1 || qs.SeriesComplete != qg.SeriesComplete || qs.StepConformant != qg.StepConformant ||
		qs.SeriesWithGaps != qg.SeriesWithGaps {
		t.Fatalf("%s: quality grid %+v, shaped %+v", name, qg, qs)
	}
	// the previous rule shows nothing once the phase exceeds its 1e-6 s
	// window: the defect
	if !legacyBlind {
		return
	}
	lh, lq := brainplane.LegacyHealth(shaped), brainplane.LegacyQuality(shaped)
	for _, s := range lh.Services {
		for i := range s.RPS {
			if s.RPS[i] != nil || s.ErrorRatio[i] != nil || s.P95MS[i] != nil {
				t.Fatalf("%s: legacy rule derived a value on a phase-shifted capture", name)
			}
		}
	}
	if lq.SeriesComplete != 0 && qg.SeriesComplete != 0 {
		t.Fatalf("%s: legacy quality counted %d complete series on a phase-shifted capture", name, lq.SeriesComplete)
	}
}

func TestPhaseShiftedCaptureDerivation(t *testing.T) {
	base := archivetest.View()
	grid, err := brainplane.ProjectArenaView(base, strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []time.Duration{time.Nanosecond, 250 * time.Microsecond, 999999 * time.Nanosecond} {
		shaped, err := brainplane.ProjectArenaView(shiftArenaView(base, phase), strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
		if err != nil {
			t.Fatalf("phase %v: %v", phase, err)
		}
		if p, ok := brainplane.SamplePhase(shaped); !ok || math.Abs(p-phase.Seconds()) > 1e-10 {
			t.Fatalf("phase %v: sample phase %v %v", phase, p, ok)
		}
		requireShapeEquivalent(t, "archivetest view, phase "+phase.String(), grid, shaped, phase > time.Microsecond)
	}
	// a whole-millisecond phase keeps samples on the grid: nothing changes
	same, err := brainplane.ProjectArenaView(shiftArenaView(base, time.Millisecond), strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	if asJSON(t, brainplane.DeriveHealth(same)) != asJSON(t, brainplane.DeriveHealth(grid)) ||
		asJSON(t, brainplane.DeriveQuality(same)) != asJSON(t, brainplane.DeriveQuality(grid)) {
		t.Fatal("a whole-millisecond window start changed the derivation")
	}
	// larger synthetic worlds, at the window-relative level
	for _, o := range []synth.Options{synth.Default, synth.CanaryOptions} {
		eps, _ := synth.Generate(o)
		for _, e := range eps {
			for _, phase := range []float64{1e-9, 0.00025, 0.000999999} {
				requireShapeEquivalent(t, o.Name, e.Brain, shiftEpisode(e.Brain, phase), phase > 1e-6)
			}
		}
	}
}

// TestPhaseInconsistentExpectsEveryStep: the expected count is lowered
// only for one consistent phase; mixed phases or an off-lattice sample keep
// every step expected and make the series non-conformant.
func TestPhaseInconsistentExpectsEveryStep(t *testing.T) {
	eps, _ := synth.Generate(synth.Default)
	ep := shiftEpisode(eps[0].Brain, 0.00025)
	n := brainplane.DeriveQuality(eps[0].Brain).ExpectedSamples
	mixed := ep
	mixed.Metrics = append([]brainplane.MetricSeries(nil), ep.Metrics...)
	s0 := append([]brainplane.Sample(nil), mixed.Metrics[0].Samples...)
	s0[0].TS += 0.0001 // a second phase in one sample
	mixed.Metrics[0].Samples = s0
	if _, ok := brainplane.SamplePhase(mixed); ok {
		t.Fatal("two phases reported as one")
	}
	q := brainplane.DeriveQuality(mixed)
	if q.ExpectedSamples != n || q.SeriesComplete != 0 {
		t.Fatalf("mixed phases: expected %d (want %d), complete %d", q.ExpectedSamples, n, q.SeriesComplete)
	}
	off := ep
	off.Metrics = append([]brainplane.MetricSeries(nil), ep.Metrics...)
	s1 := append([]brainplane.Sample(nil), off.Metrics[1].Samples...)
	s1[3].TS -= 0.002 // 2 ms before its step: off the lattice
	off.Metrics[1].Samples = s1
	if q := brainplane.DeriveQuality(off); q.ExpectedSamples != n || q.StepConformant == brainplane.DeriveQuality(ep).StepConformant {
		t.Fatalf("off-lattice sample: %+v", q)
	}
}

// TestDerivationDifferential: on every on-grid synthetic and Day 9
// synthetic episode (generator variants, the archive test view, the Factory
// fixture's view through the projector) the new attribution derives exactly
// the previous output. The only episodes it changes are phase-shifted
// captures, where the previous rule was wrong (the tests above).
func TestDerivationDifferential(t *testing.T) {
	type named struct {
		name string
		ep   brainplane.Episode
	}
	var all []named
	for _, o := range []synth.Options{synth.Default, synth.CanaryOptions, synth.LargeOptions} {
		eps, _ := synth.Generate(o)
		for _, e := range eps {
			all = append(all, named{o.Name + " " + e.Brain.EpisodeID, e.Brain})
		}
	}
	av, err := brainplane.ProjectArenaView(archivetest.View(), strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	all = append(all, named{"archivetest view", av})
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{})
	raw, err := os.ReadFile(filepath.Join(src.Pack, "brain", src.EpisodeID+".brainview.json"))
	if err != nil {
		t.Fatal(err)
	}
	fv, err := brainplane.DecodeArenaView(raw)
	if err != nil {
		t.Fatal(err)
	}
	fe, err := brainplane.ProjectArenaView(fv, src.ViewSHA256, "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	all = append(all, named{"factory fixture view", fe})
	for _, n := range all {
		if p, ok := brainplane.SamplePhase(n.ep); ok && p != 0 {
			t.Fatalf("%s: synthetic episode is not on the grid (phase %v)", n.name, p)
		}
		if a, b := asJSON(t, brainplane.DeriveHealth(n.ep)), asJSON(t, brainplane.LegacyHealth(n.ep)); a != b {
			t.Errorf("%s: health changed", n.name)
		}
		if a, b := asJSON(t, brainplane.DeriveQuality(n.ep)), asJSON(t, brainplane.LegacyQuality(n.ep)); a != b {
			t.Errorf("%s: quality changed\nnew %s\nold %s", n.name, a, b)
		}
	}
	t.Logf("%d on-grid episodes: health and quality identical under both rules", len(all))
}
