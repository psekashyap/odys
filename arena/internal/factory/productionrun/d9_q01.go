package productionrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// Q01VerdictPath is where the Q01 verdict of a slot is written: the
// evaluator-private tree (sealed at the close and uploaded to the private
// custody root), never the judged episode stage.
func Q01VerdictPath(privateDir string) string {
	return filepath.Join(privateDir, "q01", "Q01-VERDICT.json")
}

// evaluateQ01 runs the pre-registered Q01 contract (the pinned record's:
// q01.ContractV1, q01.ContractV2 from C12, or q01.ContractV3 from C13) over
// the slot's sealed episode stage at SLOT_ACCEPT and records the verdict
// (GATE_A_QUIESCENCE with the contract, outcome and hashes). The stage is
// re-verified against its judged seal first, so Q01 judges exactly the
// bytes the external DQ judged. Only a PASS establishes quiescence; any
// other outcome, or a failure to evaluate, leaves it not established (the
// slot then closes REVIEW, never INCLUDE).
func (c *Controller) evaluateQ01(seq int64, slot production.Slot, plan production.SlotPlan) error {
	d := c.Cfg.D9
	a := c.Cfg.Sealed.Authority
	l := c.layout()
	g := c.st.Gen(seq)
	contract := q01.ContractV1
	if q := d.QuiescenceTolerances; q != nil && (q.Record.Contract == q01.ContractV2 || q.Record.Contract == q01.ContractV3) {
		contract = q.Record.Contract
	}
	// record writes the verdict file (the private tree, sealed at the
	// close) and its ledger record.
	record := func(v q01.Verdict) error {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			// A verdict that cannot be written as it is (a non-finite value)
			// is recorded INCONCLUSIVE without its values, never a stuck slot.
			v = q01.Verdict{Schema: v.Schema, Contract: v.Contract, Outcome: q01.OutcomeInconclusive, EpisodeID: v.EpisodeID, ActuatorID: v.ActuatorID,
				TolerancesSHA256: v.TolerancesSHA256, Checks: []q01.Check{}, Reasons: []string{fmt.Sprintf("Q01 verdict not serialisable: %v", err)}}
			if raw, err = json.MarshalIndent(v, "", "  "); err != nil {
				return err
			}
		}
		raw = append(raw, '\n')
		path := Q01VerdictPath(l.PrivateDir(seq))
		if err := writeOnce(path, raw); err != nil {
			v.Outcome, v.Reasons = q01.OutcomeInconclusive, append(v.Reasons, fmt.Sprintf("verdict file: %v", err))
		}
		// The ledger names the bytes on disk (the ones sealed and uploaded).
		onDisk, err := os.ReadFile(path)
		verdictSHA := ""
		switch {
		case err != nil:
			v.Outcome, v.Reasons = q01.OutcomeInconclusive, append(v.Reasons, fmt.Sprintf("verdict file unreadable: %v", err))
		case !bytes.Equal(onDisk, raw):
			v.Outcome, v.Reasons = q01.OutcomeInconclusive, append(v.Reasons, "the verdict file on disk is not this evaluation")
		default:
			verdictSHA = sha256Hex(onDisk)
		}
		reasons := v.Reasons
		if v.Established() {
			reasons = []string{fmt.Sprintf("%s PASS: every check proven from the sealed episode stage", contract)}
		}

		return c.record(KindQuiescence, seq, QuiescenceRecord{Established: v.Established(), Contract: contract, Outcome: v.Outcome,
			TolerancesSHA256: d.QuiescenceTolerances.PreRegistrationSHA256, VerdictSHA256: verdictSHA, Reasons: reasons})
	}
	notEstablished := func(why string) error {
		return record(q01.Verdict{Schema: q01.VerdictSchemaOf(contract), Contract: contract, Outcome: q01.OutcomeInconclusive, EpisodeID: plan.EpisodeID,
			TolerancesSHA256: d.QuiescenceTolerances.PreRegistrationSHA256, Checks: []q01.Check{}, Reasons: []string{"Q01 not evaluated: " + why}})
	}
	if g == nil || g.StageSeal == "" || slot.Fault == nil {
		return notEstablished("no sealed fault episode stage")
	}
	if v := custody.Reverify(l.EpisodeDir(seq), g.StageSeal); !v.OK() {
		return notEstablished(fmt.Sprintf("the episode stage no longer verifies against its judged seal: %v", v.Reasons))
	}
	declares := func(s production.Slot) (bool, error) { return production.WorldDeclaresQueues(a, c.Cfg.Runtime, s) }
	if d.q01Queues != nil {
		declares = d.q01Queues
	}
	queues, err := declares(slot)
	if err != nil {
		return notEstablished(err.Error())
	}
	eval := q01.Evaluate
	if d.q01Evaluate != nil {
		eval = d.q01Evaluate
	}
	var gateAEnd time.Time
	for _, e := range c.ledger.Entries() {
		if e.Kind == KindGateAVerdict && e.Sequence == seq {
			gateAEnd = e.At
		}
	}
	if gateAEnd.IsZero() {
		return notEstablished("no ledgered Gate-A verdict for the slot")
	}
	v := eval(q01.Input{StageDir: l.EpisodeDir(seq), GateAEnd: gateAEnd, EpisodeID: plan.EpisodeID, Seed: slot.Seed, ActuatorID: slot.Fault.ActuatorID,
		TargetService: slot.Fault.TargetService, TargetSlot: slot.Fault.TargetSlot, QueuesDeclared: queues, CampaignID: a.CampaignID,
		ClusterUID: a.Cohort.KubeSystemUID, Tolerances: d.QuiescenceTolerances.Record, TolerancesSHA256: d.QuiescenceTolerances.PreRegistrationSHA256})
	return record(v)
}
