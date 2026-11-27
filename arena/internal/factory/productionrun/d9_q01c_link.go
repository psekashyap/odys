package productionrun

import (
	"encoding/json"

	"github.com/psekashyap/odys/arena/internal/factory/q01c"
)

// C14-COMPOUND: the compound Q01 call site linked to the contract lane's
// q01c.Evaluate (docs/day9/compound/q01c/INTERFACE.md section 2). Linked in
// the default build since the C14 integration (the unlinked fallback and the
// c14q01c build tag are gone).

// CompoundContractLinked reports whether q01c.Evaluate judges compound slots.
const CompoundContractLinked = true

// compoundRecordProblem is the call site's own fail-closed precondition on
// the pinned q01c record: absent, not the pinned bytes, or not a valid
// PREREGISTERED arena.d9.q01c.v1 record. Any of these means the contract
// cannot be applied, so the slot is INCONCLUSIVE (REVIEW, "not evaluated"),
// never PASS. The run configuration's loader refuses such a record before
// any slot; this re-check guards the in-memory bytes at the call site.
func compoundRecordProblem(raw []byte, pin string) string {
	switch {
	case len(raw) == 0:
		return "no q01c record is pinned"
	case sha256Hex(raw) != pin:
		return "the q01c record bytes are not the pinned sha256 " + pin
	}
	if _, err := q01c.ParseTolerances(raw); err != nil {
		return "the pinned q01c record is not a valid PREREGISTERED record: " + err.Error()
	}

	return ""
}

func compoundEvaluate(in compoundQ01Input) compoundQ01Verdict {
	if why := compoundRecordProblem(in.TolerancesRecord, in.TolerancesSHA256); why != "" {
		return unlinkedCompoundVerdict(in.EpisodeID, in.TolerancesSHA256, "q01c not evaluated: "+why)
	}
	params := func(m map[string]int64) map[string]float64 {
		out := make(map[string]float64, len(m))
		for k, v := range m {
			out[k] = float64(v)
		}

		return out
	}
	edges := func(cs []compoundCaller) []q01c.Edge {
		out := make([]q01c.Edge, 0, len(cs))
		for _, c := range cs {
			out = append(out, q01c.Edge{Service: c.Service, Slot: c.Slot})
		}

		return out
	}
	p := in.Proof
	gate := func(g compoundGateA) q01c.GateAVerdict {
		return q01c.GateAVerdict{State: g.State, At: g.At, ReceiptSHA256: g.ReceiptSHA256, SealSHA256: g.SealSHA256, ActuatorID: g.ActuatorID, TargetService: g.TargetService}
	}
	v := q01c.Evaluate(q01c.Inputs{StageDir: in.StageDir, EpisodeID: in.EpisodeID, Seed: in.Seed, CampaignID: in.CampaignID, ClusterUID: in.ClusterUID,
		Scenario: in.Scenario,
		A:        q01c.Root{ActuatorID: in.A.ActuatorID, TargetService: in.A.TargetService, TargetSlot: in.A.TargetSlot, Params: params(in.A.Params)},
		B:        q01c.Root{ActuatorID: in.B.ActuatorID, TargetService: in.B.TargetService, TargetSlot: in.B.TargetSlot, Params: params(in.B.Params)},
		Dependency: q01c.Dependency{Rule: p.Rule, CallerX: p.CallerX, CalleeY: p.CalleeY, EdgeSlots: append([]string{}, p.EdgeSlots...),
			XCallers: edges(p.XCallers), YCallers: edges(p.YCallers), EntryServices: append([]string{}, p.EntryServices...),
			PairsEvaluated: p.PairsEvaluated, RecordSHA256: in.ScheduleSHA256},
		GateA: gate(in.GateA), GateAB: gate(in.GateAB), QueuesDeclared: in.QueuesDeclared,
		TolerancesRecord: in.TolerancesRecord, TolerancesSHA256: in.TolerancesSHA256, Schedule: in.Schedule})
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return unlinkedCompoundVerdict(in.EpisodeID, in.TolerancesSHA256, "q01c verdict not serialisable: "+err.Error())
	}

	return compoundQ01Verdict{Raw: append(raw, '\n'), Outcome: v.Outcome, Established: v.Established(), Reasons: v.Reasons}
}
