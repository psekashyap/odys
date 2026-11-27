package productionrun

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// V2: the experiment truth must carry exactly the configured
// factory_auto_remediation mode and the roles it implies; with no mode
// configured, today's NO / EXPERIMENT_RESTORATION and no mode stay the only
// accepted record (an ambient mode on the episode fires F02).
func TestEvaluateTruthWithRemediationMode(t *testing.T) {
	sl := production.Slot{EpisodeID: "ep-0123456789abcdef0123"}
	sl.EpisodeMode = factory.EpisodeModeHealthy
	rec := func(mode string) experimenttruth.Record {
		brain, role, err := experimenttruth.RestorationRoles(mode)
		if err != nil {
			t.Fatal(err)
		}

		return experimenttruth.Record{Sequence: 4, EpisodeID: sl.EpisodeID, EpisodeMode: sl.EpisodeMode, CampaignID: "C",
			BrainRemediationUnderTest: brain, HarnessRecoveryRole: role, FactoryAutoRemediation: mode}
	}
	for _, tc := range []struct {
		configured, recorded string
		stops                bool
	}{
		{"", "", false}, {"true", "true", false}, {"false", "false", false},
		{"", "true", true}, {"", "false", true}, {"true", "", true}, {"true", "false", true}, {"false", "true", true},
	} {
		got := EvaluateTruthWithRemediation(4, sl, "", "C", tc.configured, rec(tc.recorded))
		if (len(got) > 0) != tc.stops {
			t.Errorf("configured %q recorded %q: stops %v", tc.configured, tc.recorded, got)
		}
	}
	if got := EvaluateTruth(4, sl, "", "C", rec("")); len(got) != 0 {
		t.Fatalf("EvaluateTruth changed for a record without a mode: %v", got)
	}
}
