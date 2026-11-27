package factory

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// The achieved-rate tolerances are justified, not tuned (D7-FV4-004):
//
//   - the acceptance bands [LoadRealizationMinFraction,
//     LoadRealizationMaxFraction] x mean of LOW, NORMAL and HIGH never
//     overlap at any derivation peak, so an episode qualifies as at most one
//     tier;
//   - the worst-case counter quantization of an eligible profile's
//     observation window (2 requests over its guaranteed minimum) is within
//     a quarter of the upper tolerance;
//   - a burst at the evidence floor still realizes MinBurstExcessFraction
//     of its excess under worst-case quantization.
func TestLoadRealizationTolerancesAreJustified(t *testing.T) {
	if LoadRealizationMinFraction >= 1 || LoadRealizationMaxFraction <= 1 {
		t.Fatalf("tolerance band [%v, %v] does not contain the requested rate", LoadRealizationMinFraction, LoadRealizationMaxFraction)
	}
	quarter := (LoadRealizationMaxFraction - 1) / 4
	if 2.0/float64(worldgen.MinObservationWindowRequests) > quarter+1e-12 {
		t.Fatalf("MinObservationWindowRequests %d leaves quantization 2/N above a quarter of the %v upper tolerance",
			worldgen.MinObservationWindowRequests, LoadRealizationMaxFraction)
	}

	checked := 0
	for peak := int64(1000); peak <= 100_000; peak += 7 {
		var bands [][2]float64
		for _, p := range []worldgen.HealthyLoadProfile{worldgen.LoadProfileHealthyLow, worldgen.LoadProfileHealthyNormal, worldgen.LoadProfileHealthyHigh} {
			r, err := worldgen.DeriveLoadProfile(p, peak)
			if err != nil {
				continue
			}
			mean := ExpectedMeanRPS(r)
			bands = append(bands, [2]float64{LoadRealizationMinFraction * mean, LoadRealizationMaxFraction * mean})
			if q := 2 / float64(r.MinObservationRequests); q > quarter+1e-12 {
				t.Fatalf("%s at %d: quantization %v exceeds a quarter of the tolerance", p, peak, q)
			}
			checked++
		}
		for i := 1; i < len(bands); i++ {
			if bands[i-1][1] >= bands[i][0] {
				t.Fatalf("at %d milli-rps: tier bands %v and %v overlap", peak, bands[i-1], bands[i])
			}
		}
	}
	if checked == 0 {
		t.Fatal("no eligible tier")
	}

	// Burst: at the evidence floor (5 extra requests per burst window, >= 4
	// base requests per 15 s step) the busiest step can lose 2 extra
	// requests and the median step gain 1: the estimate keeps
	// (1 - 2/5) * 4/5 of the requested excess.
	worst := (1 - 2.0/float64(worldgen.MinBurstExtraRequests)) * 4.0 / 5.0
	if worst < MinBurstExcessFraction {
		t.Fatalf("a burst at the evidence floor realizes only %v of its excess under quantization, below %v", worst, MinBurstExcessFraction)
	}
}
