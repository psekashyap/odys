package qualsup

import (
	"strings"
	"testing"
)

// C14-COMPOUND (Q9): a compound slot is never LOCAL_RESEARCH_TRAINABLE,
// whatever else holds; a single slot that meets every rule still is.
func TestC14CompoundSlotIsNeverLocalResearchTrainable(t *testing.T) {
	good := SlotState{Sequence: 2, Mode: "CONTROLLED_FAULT", Consumed: true, Closed: true, Outcome: "ACCEPTED", OutcomeClass: "REVIEW_CONTINUE",
		LocalResearchWithheld: true, Reasons: []string{"LOCAL_RESEARCH_WITHHELD"}, Disposition: "TRAINABLE", Eligible: true, GateAStarted: true,
		Q01Established: true, Uploaded: true}
	single := LocalResearchEligibility(CaseState{Slots: []SlotState{good}}, nil)
	comp := good
	comp.CompoundFamily, comp.GateABStarted, comp.Q01CEstablished = "POD_CRASH_RESTART", true, true
	compound := LocalResearchEligibility(CaseState{Slots: []SlotState{comp}}, nil)
	if len(compound.Slots) != 1 || compound.Slots[0].Verdict != LocalResearchNotTrainable ||
		!strings.Contains(strings.Join(compound.Slots[0].Unmet, ";"), "never LOCAL_RESEARCH_TRAINABLE") {
		t.Fatalf("compound %+v", compound.Slots)
	}
	for _, u := range single.Slots[0].Unmet {
		if strings.Contains(u, "C14-COMPOUND") {
			t.Fatalf("single slot refused by the compound rule: %v", single.Slots[0].Unmet)
		}
	}
}
