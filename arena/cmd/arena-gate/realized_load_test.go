package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// F1-05: an under-load claim needs the declared tier actually served, as
// the world's own counters measured it, within the versioned tolerance. A
// configured (effective) 20 RPS that the world served at 10 RPS passes the
// generic 50% workload floor but is not an under-load episode.
func TestF105UnderLoadNeedsTheMeasuredTier(t *testing.T) {
	underLoad, _ := episodeharness.LookupCatalogue(episodeharness.SHealthyUnderLoad)
	normal, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	tier := underLoad.RequiredLoadRPS()
	if tier != 20 {
		t.Fatalf("load tier %d", tier)
	}
	for name, tc := range map[string]struct {
		entry     episodeharness.CatalogueEntry
		effective int
		measured  float64
		refused   bool
	}{
		"20 declared, 20 configured, 10 measured":   {underLoad, 20, 10, true},
		"20 declared, 20 configured, 19 measured":   {underLoad, 20, 19, false},
		"20 declared, 20 configured, 16 measured":   {underLoad, 20, 16, false},
		"20 declared, 20 configured, 15.9 measured": {underLoad, 20, 15.9, true},
		"LD-003 clamp: 20 declared, 1 configured":   {underLoad, 1, 1, true},
		"normal tier, 10 configured, 6 measured":    {normal, 10, 6, false},
	} {
		res := episodeharness.Result{Traffic: episodeharness.TrafficRealization{
			PlannedRPS: tc.effective, EffectiveRPS: tc.effective, ObservedBaselineRPS: tc.measured,
		}}
		ev, m := assemble(admission{label: entryLabel(tc.entry), result: res})
		d := dataset.Decide(ev)
		if got := slices.Contains(d.Reasons, dataset.ReasonLoadNotRealized); got != tc.refused {
			t.Fatalf("UNDER_LOAD_WITH_HALF_RATE_TRAINABLE: %s: LOAD_NOT_REALIZED=%v, want %v (%+v)", name, got, tc.refused, d)
		}
		// The generic workload floor stays a separate check.
		if slices.Contains(d.Reasons, dataset.ReasonWorkloadNotObserved) {
			t.Fatalf("%s: workload floor fired: %+v", name, d)
		}
		if tc.entry.RequiredLoadRPS() > 0 && !strings.Contains(strings.Join(m.Diagnostics, "\n"), dataset.LoadRealizationPolicy) {
			t.Fatalf("%s: diagnostics do not name the load policy: %v", name, m.Diagnostics)
		}
	}
}
