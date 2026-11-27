package qualsup

import (
	"encoding/json"
	"testing"
)

// C10: an episode is admitted to the scientific dataset only when it closed
// ACCEPTED/INCLUDE with a TRAINABLE external ELIGIBLE verdict, an
// established Q01 evaluation when gated, and its sealed trees uploaded and
// read back off-VM. A harness TRAINABLE label or a clean close alone never
// admits.
func TestC10ScientificAdmittedNeedsEveryGate(t *testing.T) {
	ok := func(seq int64, gated, q01, uploaded bool) SlotState {
		s := SlotState{Sequence: seq, Consumed: true, Closed: true, Outcome: "ACCEPTED", OutcomeClass: "INCLUDE", Disposition: "TRAINABLE", Eligible: true,
			Uploaded: uploaded, Q01Established: q01}
		if gated {
			s.GateAState, s.GateAStarted = "QUALIFIED", true
		}
		return s
	}
	custody := func(trees ...CustodyTree) []Entry {
		raw, _ := json.Marshal(CustodyRecord{Trees: trees, OK: true})
		return []Entry{{Kind: KindCustody, CaseID: "C", Data: raw}}
	}
	cases := []struct {
		name   string
		slots  []SlotState
		ledger []Entry
		want   int
	}{
		{"healthy uploaded by the controller", []SlotState{ok(1, false, false, true)}, nil, 1},
		{"gated with Q01, uploaded", []SlotState{ok(2, true, true, true)}, nil, 1},
		{"gated without Q01", []SlotState{ok(2, true, false, true)}, nil, 0},
		{"not uploaded, no custody record", []SlotState{ok(2, true, true, false)}, nil, 0},
		{"supervisor custody verified", []SlotState{ok(2, true, true, false)},
			custody(CustodyTree{Slot: "P000002", Tree: "episode"}, CustodyTree{Slot: "P000002", Tree: "private"}), 1},
		{"supervisor custody failed for a tree", []SlotState{ok(2, true, true, false)},
			custody(CustodyTree{Slot: "P000002", Tree: "episode"}, CustodyTree{Slot: "P000002", Tree: "private", RuleID: "C02"}), 0},
		{"review class", []SlotState{func() SlotState { s := ok(2, true, true, true); s.OutcomeClass = "REVIEW_CONTINUE"; return s }()}, nil, 0},
		{"not eligible", []SlotState{func() SlotState { s := ok(1, false, false, true); s.Eligible = false; return s }()}, nil, 0},
		{"not trainable", []SlotState{func() SlotState { s := ok(1, false, false, true); s.Disposition = "NOT_TRAINABLE"; return s }()}, nil, 0},
		{"gate-a started without a verdict, no Q01", []SlotState{func() SlotState { s := ok(2, false, false, true); s.GateAStarted = true; return s }()}, nil, 0},
		{"stopped", []SlotState{func() SlotState { s := ok(1, false, false, true); s.Outcome = "STOPPED"; return s }()}, nil, 0},
	}
	for _, c := range cases {
		sc := BuildScorecard(Manifest{}, Case{CaseID: "C"}, CaseState{Slots: c.slots}, Classification{}, CleanupRecord{}, c.ledger)
		if sc.ScientificAdmitted != c.want {
			t.Fatalf("%s: admitted %d, want %d", c.name, sc.ScientificAdmitted, c.want)
		}
	}
}

// A Q01 REJECT is reported apart from an ordinary REVIEW.
func TestC10Q01RejectIsGradedApart(t *testing.T) {
	s := SlotState{Sequence: 2, Consumed: true, Closed: true, Mode: "CONTROLLED_FAULT", Outcome: "ACCEPTED", OutcomeClass: "REVIEW_CONTINUE",
		Disposition: "TRAINABLE", Eligible: true, ExternalDQ: "ELIGIBLE", GateAStarted: true, GateAState: "QUALIFIED", Q01Outcome: "REJECT"}
	c := Classify(KindPilot, CaseState{Slots: []SlotState{s}}, nil)
	if c.ScientificQ01Rejected != 1 || c.ScientificReview != 1 {
		t.Fatalf("classification %+v", c)
	}
	s.Q01Outcome = "INCONCLUSIVE"
	if c := Classify(KindPilot, CaseState{Slots: []SlotState{s}}, nil); c.ScientificQ01Rejected != 0 {
		t.Fatalf("an INCONCLUSIVE counted as REJECT: %+v", c)
	}
}
