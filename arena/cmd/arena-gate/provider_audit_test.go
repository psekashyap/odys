package main

import (
	"slices"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// LOAD_NOT_REALIZED follow-up (audit tests 13, 14, 15, 16): every catalogue
// entry or variant that claims the load tier requires it to be realized;
// nothing else does; and an LD-003-clamped world never becomes TRAINABLE as
// an under-load scenario while a normal-tier scenario is not load-rejected.
func TestUnderLoadClaimsRequireTheRealizedTier(t *testing.T) {
	underLoad := map[string]bool{
		string(episodeharness.SHealthyUnderLoad): true, string(episodeharness.SBadDeployUnderLoad): true,
		string(episodeharness.SDBContentionUnderLoad): true,
		"PDL-KAFKA": true, "PDL-RABBIT": true, "PDL-MINIO": true,
	}
	all := episodeharness.Catalogue()
	if len(all) != episodeharness.FrozenCatalogueSize {
		t.Fatalf("catalogue has %d families", len(all))
	}
	tier := int(episodeharness.LoadTraffic.BaseRPS)
	seen := 0
	for _, e := range all {
		if !e.Family() {
			want := 0
			if underLoad[string(e.ID)] {
				want, seen = tier, seen+1
			}
			if got := entryLabel(e).requiredLoadRPS; got != want {
				t.Errorf("%s requires %d RPS, want %d", e.ID, got, want)
			}

			continue
		}
		for _, v := range e.Variants {
			want := 0
			if underLoad[v.ID] {
				want, seen = tier, seen+1
			}
			if got := variantLabel(e, v).requiredLoadRPS; got != want {
				t.Errorf("%s/%s requires %d RPS, want %d", e.ID, v.ID, got, want)
			}
		}
	}
	if seen != len(underLoad) {
		t.Fatalf("found %d under-load claims, want %d", seen, len(underLoad))
	}

	// A clamped world (effective 1 RPS) through the real manifest assembly.
	h, _ := episodeharness.LookupCatalogue(episodeharness.SHealthyUnderLoad)
	clamped := episodeharness.Result{Traffic: episodeharness.TrafficRealization{EffectiveRPS: 1, ObservedBaselineRPS: 1}}
	ev, _ := assemble(admission{label: entryLabel(h), result: clamped})
	if d := dataset.Decide(ev); !slices.Contains(d.Reasons, dataset.ReasonLoadNotRealized) {
		t.Fatalf("clamped under-load episode not refused: %+v", d)
	}
	n, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	ev, _ = assemble(admission{label: entryLabel(n), result: clamped})
	if d := dataset.Decide(ev); slices.Contains(d.Reasons, dataset.ReasonLoadNotRealized) {
		t.Fatalf("a normal-tier scenario was load-rejected: %+v", d)
	}
}
