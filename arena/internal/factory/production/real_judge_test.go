package production

import (
	"bytes"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// The real cluster-free judge derives a full epoch from the generator: every
// selected world is the deployed world, every fault slot carries an eligible
// wave-1 target, and the epoch replays byte for byte.
func TestRealWorldJudgeDerivesAndReplaysAnEpoch(t *testing.T) {
	if testing.Short() {
		t.Skip("real world generation")
	}
	s := mustLoad(t)
	p := sealedParams(t, s, testRuntime, 2)
	j := WorldJudge{Authority: s.Authority, Runtime: testRuntime}
	sc, raw, _ := derive(t, s, p, 1, nil, j)
	empty, faults := 0, 0
	byFamily := map[string]int{}
	for _, sl := range sc.Slots {
		if sl.Empty {
			empty++
			t.Logf("%s %s %s %s empty after %d candidates", sl.ProductionID, sl.EpisodeMode, sl.Regime, sl.LoadProfile, sl.EvaluatedCount)

			continue
		}
		if sl.Novelty == nil || sl.Novelty.Verdict != NoveltyNovel || sl.WorldBundleSHA256 == "" {
			t.Fatalf("%s selection %+v", sl.ProductionID, sl.Novelty)
		}
		if sl.EpisodeMode == factory.EpisodeModeControlledFault {
			faults++
			byFamily[sl.Fault.Family]++
			if sl.Fault.TargetExpectedRPS < 1 || !sl.Fault.ParametersSealed {
				t.Fatalf("%s fault %+v", sl.ProductionID, sl.Fault)
			}
		}
		t.Logf("%s %-16s %-12s %-14s seed=%d rank=%d novelty=%.3f %v", sl.ProductionID, sl.EpisodeMode, sl.Regime, sl.LoadProfile, sl.Seed, sl.DrawRank, sl.Novelty.NoveltyScore, faultSummary(sl))
	}
	t.Logf("E0001: %d empty, %d fault slots selected %v", empty, faults, byFamily)
	if empty > 4 {
		t.Fatalf("%d empty slots", empty)
	}
	_, raw2, _ := derive(t, s, p, 1, nil, j)
	if !bytes.Equal(raw, raw2) {
		t.Fatal("real epoch does not replay")
	}
}

func faultSummary(sl Slot) string {
	if sl.Fault == nil {
		return ""
	}

	return sl.Fault.Family + " " + sl.Fault.TargetService + "/" + sl.Fault.TargetSlot
}
