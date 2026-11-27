package productionrun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"github.com/psekashyap/odys/arena/internal/factory/q01c"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// C14-COMPOUND (pilot authority revision 4, S-DEPENDENT-COMPOUND/DC-1)
// controller support. Everything here is reached only for a compound slot
// (a SLOT_SELECTED record with compound_family, which only a revision-4
// schedule can carry); every single-fault slot keeps the C13 path byte for
// byte.

// CompoundQuiescenceContract is the compound Q01 contract (the contract
// lane's q01c.Contract, arena/internal/factory/q01c). A compound slot is
// judged by it and only by it; a single slot never is.
const CompoundQuiescenceContract = "arena.d9.q01c.v1"

// quiescenceContractOf reports whether contract may judge slot g: the
// q01 contracts (v1/v2/v3) a single slot, q01c a compound slot with both
// Gate-A stages verdicted.
func quiescenceContractOf(g *GenState, contract string) bool {
	if g.IsCompound() {
		return contract == CompoundQuiescenceContract && g.GateABStarted && g.GateAB != nil
	}

	return q01.KnownContract(contract)
}

// GateABEvidenceDir is member B's Gate-A stage directory of a compound slot.
func GateABEvidenceDir(runDir string) string { return filepath.Join(filepath.Dir(runDir), "gate-a-b") }

// GateABEnvelopePath is where member B's admitted receipt envelope is
// written for arena-gate (ARENA_D9_SLOT_GATE_A_RECEIPT_B).
func GateABEnvelopePath(runDir string) string {
	return filepath.Join(filepath.Dir(runDir), "gate-a-b-receipt-envelope.json")
}

// gateARoot is one Gate-A root of a slot: member A (every fault slot) or
// member B of a compound slot.
type gateARoot struct {
	memberB, compound          bool
	fault                      *production.PilotFaultPending
	started, verdict, admitted string
	guardStep, dir, envelope   string
}

// verdictPath is where the controller's verdict copy of the root's stage is
// written (GateAVerdictPath for member A, unchanged; member B's copy is
// gate-a-b-CONTROLLER-GATE-A-VERDICT.json beside its sealed stage).
func (r gateARoot) verdictPath(dir string) string {
	if !r.memberB {
		return GateAVerdictPath(dir)
	}
	if _, err := os.Lstat(filepath.Join(dir, custody.ManifestName)); err == nil {
		return filepath.Join(filepath.Dir(dir), "gate-a-b-"+GateAVerdictFile)
	}

	return filepath.Join(dir, GateAVerdictFile)
}

func (c *Controller) rootA(seq int64, pp production.PilotSlotPlan) gateARoot {
	run := filepath.Join(c.layout().EpisodeDir(seq), "run")

	return gateARoot{compound: pp.IsCompound(), fault: pp.Fault, started: KindGateAStarted, verdict: KindGateAVerdict, admitted: KindGateAAdmitted,
		guardStep: GuardStepGateA, dir: GateAEvidenceDir(run), envelope: GateAEnvelopePath(run)}
}

func (c *Controller) rootB(seq int64, pp production.PilotSlotPlan) gateARoot {
	run := filepath.Join(c.layout().EpisodeDir(seq), "run")

	return gateARoot{memberB: true, compound: true, fault: pp.FaultB, started: KindGateABStarted, verdict: KindGateABVerdict, admitted: KindGateABAdmitted,
		guardStep: GuardStepGateAB, dir: GateABEvidenceDir(run), envelope: GateABEnvelopePath(run)}
}

// compoundGateA runs a compound slot's two sequential Gate-A stages, A then
// B (B starts only after A's admission; a NOT_QUALIFIED A closes the slot
// before B), and binds both receipts into the compound plan.
func (c *Controller) compoundGateA(ctx context.Context, seq int64, pp production.PilotSlotPlan, slot production.Slot, base ClosedRecord) (production.SlotPlan, production.Slot, *GateAVerdictRecord, *GateAVerdictRecord, error) {
	fail := func(err error) (production.SlotPlan, production.Slot, *GateAVerdictRecord, *GateAVerdictRecord, error) {
		return production.SlotPlan{}, production.Slot{}, nil, nil, err
	}
	if !c.Cfg.D9.Pilot.Authority.IsDependentCompound() || !slot.IsCompound() || pp.FaultB == nil || c.Cfg.D9.StopAfterGateA {
		return fail(NewStop("H36", seq, "PLAN", "%s compound slot outside a revision-4 compound run (Gate-A-only %t)", slot.ProductionID, c.Cfg.D9.StopAfterGateA))
	}
	if err := pp.CheckEpisodeTarget(nil); err != nil {
		return fail(NewStop("H04", seq, "PLAN", "%v", err))
	}
	va, rungA, err := c.gateASubPhaseRoot(ctx, seq, pp, base, c.rootA(seq, pp))
	if err != nil {
		return fail(err)
	}
	vb, rungB, err := c.gateASubPhaseRoot(ctx, seq, pp, base, c.rootB(seq, pp))
	if err != nil {
		return fail(err)
	}
	plan, err := pp.BindGateACompound(production.GateAParameters{ReceiptSHA256: va.ReceiptSHA256, Params: rungA},
		production.GateAParameters{ReceiptSHA256: vb.ReceiptSHA256, Params: rungB})
	if err != nil {
		return fail(c.closeConsumed(seq, base, NewStop("G02", seq, "PLAN", "admitted Gate-A stages do not bind the compound plan: %v", err)))
	}
	slot = boundSlot(slot, rungA)
	fb := *slot.FaultB
	fb.Params, fb.ParametersSealed = cloneInt64(rungB), true
	slot.FaultB = &fb

	return plan, slot, va, vb, nil
}

// compoundCredentials copies both members' admitted qualification receipts
// into the gate's credential directory (each from its own Gate-A stage) and
// returns their digests.
func (c *Controller) compoundCredentials(seq int64, slot production.Slot, plan production.SlotPlan, va, vb *GateAVerdictRecord, base ClosedRecord) (string, string, error) {
	credDir := CredentialDir(plan.RunDir)
	var sums [2]string
	for i, m := range []struct {
		dir   string
		actor string
		want  string
	}{{GateAEvidenceDir(plan.RunDir), slot.Fault.ActuatorID, va.QualificationReceiptSHA256}, {GateABEvidenceDir(plan.RunDir), slot.FaultB.ActuatorID, vb.QualificationReceiptSHA256}} {
		raw, err := os.ReadFile(filepath.Join(m.dir, filepath.FromSlash(slotgatea.ReceiptDoc(m.actor))))
		if err != nil || sha256Hex(raw) != m.want {
			return "", "", c.closeConsumed(seq, base, NewStop("G03", seq, "PREFLIGHT", "admitted Gate-A receipt of %s changed or vanished after admission: %v", m.actor, err))
		}
		if err := writeOnce(filepath.Join(credDir, m.actor+".json"), raw); err != nil {
			return "", "", c.closeConsumed(seq, base, NewStop("G03", seq, "PREFLIGHT", "per-slot credential copy of %s: %v", m.actor, err))
		}
		sums[i] = sha256Hex(raw)
	}

	return sums[0], sums[1], nil
}

// checkCompoundCredentials is the post-episode credential check of member
// B (A's is the unchanged single-fault check).
func checkCompoundCredentials(seq int64, slot production.Slot, plan production.SlotPlan, credB string) error {
	if slot.FaultB == nil {
		return nil
	}
	id := slot.FaultB.ActuatorID
	for _, p := range []string{filepath.Join(CredentialDir(plan.RunDir), id+".json"), filepath.Join(GateABEvidenceDir(plan.RunDir), filepath.FromSlash(slotgatea.ReceiptDoc(id)))} {
		if raw, err := os.ReadFile(p); err != nil || sha256Hex(raw) != credB {
			return NewStop("F01", seq, "POSTFLIGHT", "admitted credential %s changed or vanished during the episode (admitted %s): %v", p, credB, err)
		}
	}

	return nil
}

// evaluateCompoundTruth checks member B's experiment truth against the
// slot's sealed member B and its own Gate-A receipt (A's is the unchanged
// EvaluateTruth).
func evaluateCompoundTruth(seq int64, sl production.Slot, receiptB string, r experimenttruth.Record) []Stop {
	f := sl.FaultB
	if f == nil {
		if r.CompoundMemberB != nil {
			return []Stop{NewStop("F02", seq, "TRUTH", "member-B truth on a single-fault slot")}
		}

		return nil
	}
	b := r.CompoundMemberB
	if b == nil || b.FaultFamily != f.Family || b.FaultTarget.Service != f.TargetService || b.FaultTarget.Slot != f.TargetSlot ||
		b.FaultTarget.ProviderRef != f.ProviderRef || b.FaultConfig.ActuatorID != f.ActuatorID || !sameParams(b.FaultConfig.Params, f.Params) ||
		b.FaultConfig.SealedParametersSHA256 != receiptB || b.ExpectedExperimentalCondition != f.ExpectedCondition {
		return []Stop{NewStop("F02", seq, "TRUTH", "member-B truth is not the slot's sealed member B")}
	}

	return nil
}

// CompoundQuiescence is the pinned q01c record of a revision-4 compound
// authority: its exact bytes (q01c parses and validates them itself) and the
// fields the controller reads before q01c runs.
type CompoundQuiescence struct {
	PreRegistrationSHA256 string
	Raw                   []byte
	CampaignID            string
	ClusterUID            string
	MinGateAGapSeconds    float64
}

// ParseCompoundQuiescence reads the identity and the Gate-A gap of a q01c
// record (contract arena.d9.q01c.v1, status PREREGISTERED). Everything else
// is judged by q01c itself at SLOT_ACCEPT (a bad record is a q01c REJECT).
func ParseCompoundQuiescence(raw []byte, pin string) (CompoundQuiescence, error) {
	var r struct {
		Contract   string `json:"contract"`
		Status     string `json:"status"`
		CampaignID string `json:"campaign_id"`
		ClusterUID string `json:"cluster_uid"`
		Scenario   string `json:"scenario"`
		Timing     struct {
			MinGateAGapSeconds float64 `json:"min_gate_a_gap_seconds"`
		} `json:"timing"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return CompoundQuiescence{}, fmt.Errorf("q01c record: %v", err)
	}
	if sha256Hex(raw) != pin {
		return CompoundQuiescence{}, fmt.Errorf("q01c record sha256 %s is not the pin %s", sha256Hex(raw), pin)
	}
	if r.Contract != CompoundQuiescenceContract || r.Status != q01.StatusPreregistered || r.Scenario != production.CompoundScenarioID ||
		r.CampaignID == "" || r.ClusterUID == "" || !(r.Timing.MinGateAGapSeconds > 0) {
		return CompoundQuiescence{}, fmt.Errorf("q01c record contract %q status %q scenario %q campaign %q cluster %q gap %v",
			r.Contract, r.Status, r.Scenario, r.CampaignID, r.ClusterUID, r.Timing.MinGateAGapSeconds)
	}

	return CompoundQuiescence{PreRegistrationSHA256: pin, Raw: append([]byte(nil), raw...), CampaignID: r.CampaignID, ClusterUID: r.ClusterUID,
		MinGateAGapSeconds: r.Timing.MinGateAGapSeconds}, nil
}

// compoundQ01Input is everything the compound Q01 call site reads from
// sealed records for q01c.Evaluate (compound-lane-contract
// docs/day9/compound/q01c/INTERFACE.md section 2). It is converted to
// q01c.Inputs field for field by the link file (d9_q01c_link.go).
type compoundQ01Input struct {
	StageDir, EpisodeID    string
	Seed                   int64
	CampaignID, ClusterUID string
	Scenario               string
	A, B                   compoundRoot
	Proof                  production.CompoundProof
	ScheduleSHA256         string
	GateA, GateAB          compoundGateA
	QueuesDeclared         bool
	TolerancesRecord       []byte
	TolerancesSHA256       string
	// Schedule is the compound spec's q01c schedule (production.CompoundSpec.Q01CSchedule).
	Schedule *q01c.Schedule
}

type compoundRoot struct {
	ActuatorID, TargetService, TargetSlot string
	Params                                map[string]int64
}

type compoundGateA struct {
	State                     string
	At                        time.Time
	ReceiptSHA256, SealSHA256 string
	ActuatorID, TargetService string
}

// compoundQ01Verdict is the q01c verdict as the controller records it: its
// exact encoding (json.MarshalIndent(v, "", "  ") + "\n"), outcome and
// reasons.
type compoundQ01Verdict struct {
	Raw         []byte
	Outcome     string
	Established bool
	Reasons     []string
}

// compoundQ01Inputs builds the q01c inputs of a compound slot from its
// ledger (the two Gate-A stages' bindings and verdicts), the sealed
// schedule's compound proof and the pinned q01c record.
func (c *Controller) compoundQ01Inputs(seq int64, slot production.Slot, plan production.SlotPlan) (compoundQ01Input, error) {
	d := c.Cfg.D9
	a := c.Cfg.Sealed.Authority
	q := d.CompoundQuiescence
	if q == nil || slot.CompoundProof == nil || slot.Fault == nil || slot.FaultB == nil || !d.Pilot.Authority.IsDependentCompound() {
		return compoundQ01Input{}, fmt.Errorf("not a compound slot with a pinned q01c record")
	}
	in := compoundQ01Input{StageDir: c.layout().EpisodeDir(seq), EpisodeID: plan.EpisodeID, Seed: slot.Seed, CampaignID: a.CampaignID,
		ClusterUID: a.Cohort.KubeSystemUID, Scenario: d.Pilot.Authority.Compound.ScenarioID, Proof: *slot.CompoundProof,
		TolerancesRecord: append([]byte(nil), q.Raw...), TolerancesSHA256: q.PreRegistrationSHA256}
	// V2 D2: q01c judges the compound spec's schedule (for DC-1 exactly q01c.DC1Schedule).
	if cs, ok := d.Pilot.Authority.CompoundSpec(); ok {
		if s, ok := cs.Q01CSchedule(); ok {
			in.Schedule = &s
		}
	}
	epoch, _ := production.EpochOf(seq)
	in.ScheduleSHA256 = c.st.Epochs[epoch].ScheduleSHA256
	var startedA, startedB *GateAStartedRecord
	for _, e := range c.ledger.Entries() {
		if e.Sequence != seq {
			continue
		}
		switch e.Kind {
		case KindGateAStarted, KindGateABStarted:
			var r GateAStartedRecord
			if err := e.Decode(&r); err != nil {
				return compoundQ01Input{}, err
			}
			if e.Kind == KindGateAStarted {
				startedA = &r
			} else {
				startedB = &r
			}
		case KindGateAVerdict, KindGateABVerdict:
			var r GateAVerdictRecord
			if err := e.Decode(&r); err != nil {
				return compoundQ01Input{}, err
			}
			v := compoundGateA{State: r.State, At: e.At, ReceiptSHA256: r.ReceiptSHA256, SealSHA256: r.SealSHA256}
			if e.Kind == KindGateAVerdict {
				in.GateA = v
			} else {
				in.GateAB = v
			}
		}
	}
	if startedA == nil || startedB == nil || in.GateA.At.IsZero() || in.GateAB.At.IsZero() {
		return compoundQ01Input{}, fmt.Errorf("the slot's ledger lacks a Gate-A stage of a member")
	}
	in.A = compoundRoot{ActuatorID: startedA.Binding.ActuatorID, TargetService: startedA.Binding.Target.Service, TargetSlot: startedA.Binding.Target.Slot,
		Params: cloneInt64(slot.Fault.Params)}
	in.B = compoundRoot{ActuatorID: startedB.Binding.ActuatorID, TargetService: startedB.Binding.Target.Service, TargetSlot: startedB.Binding.Target.Slot,
		Params: cloneInt64(slot.FaultB.Params)}
	in.GateA.ActuatorID, in.GateA.TargetService = startedA.Binding.ActuatorID, startedA.Binding.Target.Service
	in.GateAB.ActuatorID, in.GateAB.TargetService = startedB.Binding.ActuatorID, startedB.Binding.Target.Service
	declares := func(s production.Slot) (bool, error) { return production.WorldDeclaresQueues(a, c.Cfg.Runtime, s) }
	if d.q01Queues != nil {
		declares = d.q01Queues
	}
	queues, err := declares(slot)
	if err != nil {
		return compoundQ01Input{}, err
	}
	in.QueuesDeclared = queues

	return in, nil
}

// evaluateCompoundQ01 runs the pre-registered compound contract
// (arena.d9.q01c.v1) over the compound slot's sealed episode stage at
// SLOT_ACCEPT, after re-verifying the stage against its judged seal, and
// records the verdict file and its GATE_A_QUIESCENCE record exactly as Q01's
// (only a PASS establishes quiescence; anything else is REVIEW).
func (c *Controller) evaluateCompoundQ01(seq int64, slot production.Slot, plan production.SlotPlan) error {
	d := c.Cfg.D9
	l := c.layout()
	g := c.st.Gen(seq)
	record := func(v compoundQ01Verdict) error {
		path := Q01VerdictPath(l.PrivateDir(seq))
		if err := writeOnce(path, v.Raw); err != nil {
			v.Established, v.Outcome, v.Reasons = false, q01.OutcomeInconclusive, append(v.Reasons, fmt.Sprintf("verdict file: %v", err))
		}
		onDisk, err := os.ReadFile(path)
		verdictSHA := ""
		switch {
		case err != nil:
			v.Established, v.Outcome, v.Reasons = false, q01.OutcomeInconclusive, append(v.Reasons, fmt.Sprintf("verdict file unreadable: %v", err))
		case !bytes.Equal(onDisk, v.Raw):
			v.Established, v.Outcome, v.Reasons = false, q01.OutcomeInconclusive, append(v.Reasons, "the verdict file on disk is not this evaluation")
		default:
			verdictSHA = sha256Hex(onDisk)
		}
		reasons := v.Reasons
		if v.Established {
			reasons = []string{CompoundQuiescenceContract + " PASS: every check proven from the sealed compound episode stage"}
		}
		if reasons == nil {
			reasons = []string{}
		}

		return c.record(KindQuiescence, seq, QuiescenceRecord{Established: v.Established, Contract: CompoundQuiescenceContract, Outcome: v.Outcome,
			TolerancesSHA256: d.CompoundQuiescence.PreRegistrationSHA256, VerdictSHA256: verdictSHA, Reasons: reasons})
	}
	notEstablished := func(why string) error {
		return record(unlinkedCompoundVerdict(plan.EpisodeID, d.CompoundQuiescence.PreRegistrationSHA256, "q01c not evaluated: "+why))
	}
	if g == nil || g.StageSeal == "" {
		return notEstablished("no sealed compound episode stage")
	}
	if v := custody.Reverify(l.EpisodeDir(seq), g.StageSeal); !v.OK() {
		return notEstablished(fmt.Sprintf("the episode stage no longer verifies against its judged seal: %v", v.Reasons))
	}
	in, err := c.compoundQ01Inputs(seq, slot, plan)
	if err != nil {
		return notEstablished(err.Error())
	}
	eval := compoundEvaluate
	if d.compoundEvaluate != nil {
		eval = d.compoundEvaluate
	}

	return record(eval(in))
}

// unlinkedCompoundVerdict is the fail-closed INCONCLUSIVE verdict of a
// compound slot q01c did not evaluate.
func unlinkedCompoundVerdict(episodeID, tolSHA, why string) compoundQ01Verdict {
	v := map[string]any{"schema": "arena.d9.q01c-verdict.v1", "contract": CompoundQuiescenceContract, "outcome": q01.OutcomeInconclusive,
		"scenario": production.CompoundScenarioID, "episode_id": episodeID, "tolerances_sha256": tolSHA, "checks": []any{}, "reasons": []string{why}}
	raw, _ := json.MarshalIndent(v, "", "  ")

	return compoundQ01Verdict{Raw: append(raw, '\n'), Outcome: q01.OutcomeInconclusive, Reasons: []string{why}}
}

// compoundCaller is one (caller, call slot) of the sealed proof.
type compoundCaller = dc1.CallerSlot
