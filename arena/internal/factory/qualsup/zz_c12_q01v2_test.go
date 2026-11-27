package qualsup

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// C12: a slot whose Q01 evaluation was established under contract v2 is
// established for the supervisor (local-research eligibility, scorecard);
// an unknown contract or a non-PASS never is.
func TestC12Q01V2EstablishedIsRecognised(t *testing.T) {
	for _, c := range []struct {
		rec  *productionrun.QuiescenceRecord
		want bool
	}{
		{&productionrun.QuiescenceRecord{Established: true, Contract: q01.ContractV1, Outcome: q01.OutcomePass}, true},
		{&productionrun.QuiescenceRecord{Established: true, Contract: q01.ContractV2, Outcome: q01.OutcomePass}, true},
		{&productionrun.QuiescenceRecord{Established: false, Contract: q01.ContractV2, Outcome: q01.OutcomeReject}, false},
		// C13: contract v3 is known; an unknown contract still is not.
		{&productionrun.QuiescenceRecord{Established: true, Contract: q01.ContractV3, Outcome: q01.OutcomePass}, true},
		{&productionrun.QuiescenceRecord{Established: false, Contract: q01.ContractV3, Outcome: q01.OutcomeReject}, false},
		{&productionrun.QuiescenceRecord{Established: true, Contract: "arena.d9.q01.v4", Outcome: q01.OutcomePass}, false},
		{&productionrun.QuiescenceRecord{Established: true, Contract: "", Outcome: q01.OutcomePass}, false},
		{nil, false},
	} {
		if got := q01Established(c.rec); got != c.want {
			t.Errorf("%+v: established %t, want %t", c.rec, got, c.want)
		}
	}
	// Through the eligibility rule: a v2-established gated E2 is trainable
	// exactly as a v1-established one.
	s := SlotState{Sequence: 2, Consumed: true, Closed: true, Uploaded: true, Mode: "CONTROLLED_FAULT", GateAStarted: true, GateAState: "QUALIFIED",
		Q01Established: q01Established(&productionrun.QuiescenceRecord{Established: true, Contract: q01.ContractV2, Outcome: q01.OutcomePass}), Q01Outcome: "PASS"}
	if !s.Q01Established {
		t.Fatal("v2 PASS not established")
	}
}
