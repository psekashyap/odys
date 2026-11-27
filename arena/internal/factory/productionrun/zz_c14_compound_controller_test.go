package productionrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// C14-COMPOUND: the controller's compound slot (SYNTHETIC seams only).

const podCrashBinding = `{"actuator_id": "F-POD-CRASH", "effect_receipt": {"affected_signal": "crashed_path_ops", "min_affected_fraction": 0.01, "min_affected_ops": 2}, "expected_experimental_condition": "POD_CRASH_RESTART", "family": "POD_CRASH_RESTART", "ladder": [{"pod_count": 1}], "operation": "kubernetes.pod_crash", "provider_kind": "kubernetes", "target_rule": "SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA", "wave": 1}`

// compoundPilot is the embedded pilot made a revision-4 compound authority
// with a SYNTHETIC pre-registered budget.
func compoundPilot(t *testing.T) production.PilotSealed {
	t.Helper()
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["slot_budget"] = map[string]any{"status": production.SlotBudgetPreregistered, "gate_a_max_seconds": 3000, "slot_max_seconds": 6000,
		"inter_slot_max_seconds": 300, "epoch_max_seconds": 28800, "human_preregistration_sha256": hx("SYNTHETIC test pre-registration")}
	m["authority_revision"] = production.PilotAuthorityRevisionCompound
	m["selector_version"] = production.PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": "c14-dc1", "case_index": 3, "case_count": 64}
	var pod map[string]any
	_ = json.Unmarshal([]byte(podCrashBinding), &pod)
	for _, x := range m["actuator_families"].([]any) {
		af := x.(map[string]any)
		switch af["actuator_id"] {
		case production.CompoundActuatorA:
		case production.CompoundActuatorB:
			af["pilot_admitted"], af["schedule_binding"] = true, pod
			delete(af, "not_admitted_reason")
		default:
			if af["pilot_admitted"] == true {
				af["pilot_admitted"] = false
				delete(af, "schedule_binding")
				af["not_admitted_reason"] = "not a DC-1 member"
			}
		}
	}
	ep := m["epoch"].(map[string]any)
	ep["size"], ep["healthy_slots"], ep["controlled_fault_slots"] = 2, 1, 1
	ep["slots"] = []any{
		map[string]any{"slot_index": 0, "episode_mode": "HEALTHY", "regime": "small_sparse", "load_profile": "HEALTHY_LOW"},
		map[string]any{"slot_index": 1, "episode_mode": "CONTROLLED_FAULT", "regime": "small_sparse", "load_profile": "HEALTHY_LOW",
			"fault_family": production.CompoundFamilyA, "compound_family": production.CompoundFamilyB},
	}
	m["compound"] = production.CompoundContract{Schema: production.CompoundContractSchema, Release: production.CompoundRelease, ScenarioID: production.CompoundScenarioID,
		HarnessScenario: production.CompoundHarnessScenario, ScenarioVersion: dc1.ScenarioVersion, Relationship: production.CompoundRelationship,
		Members: production.DC1Members(), TopologyRule: dc1.TopologyRule, MinTargetRPS: production.CompoundMinTargetRPS, Schedule: production.DC1Schedule(),
		DrainRule: dc1.DrainRule, F01MemberRule: dc1.MemberRule, QuiescenceContract: production.CompoundQuiescenceSchema, QuiescenceRecordSHA256: hx("q01c record")}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatalf("synthetic compound pilot: %v", err)
	}

	return p
}

// compoundJudge is fakeJudge plus the DC-1 facts and graph (svc-000 ->
// svc-001 -> svc-002, every sync call required).
type compoundJudge struct{}

func (compoundJudge) Judge(regime string, seed int64, profile, episodeID string) (production.Judgment, error) {
	j, err := fakeJudge{}.Judge(regime, seed, profile, episodeID)
	j.Targets = []production.TargetFact{
		{Family: production.CompoundFamilyA, Service: "svc-001", ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50},
		{Family: production.CompoundFamilyB, Service: "svc-002", ExpectedRPS: 2, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50},
	}
	j.Slots = map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-001"}},
		"svc-001": {Calls: map[string]string{"c0": "svc-002"}},
		"svc-002": {},
	}
	j.EntryServices = []string{"svc-000"}
	j.RequiredCalls = map[string]map[string]bool{"svc-000": {"c0": true}, "svc-001": {"c0": true}, "svc-002": {}}

	return j, err
}

func newCompoundHarness(t *testing.T, pairs []string) *d9Harness {
	t.Helper()
	d := newD9Harness(t, []string{production.CompoundFamilyA, production.CompoundFamilyB})
	pilot := compoundPilot(t)
	view := PilotView(pilot)
	d.pilot, d.s = pilot, view
	d.sim = NewSim(view, testRuntime, testCanary)
	d.sim.Pilot = &pilot.Authority
	d.d9.Pilot = pilot
	d.d9.CompoundQuiescence = &CompoundQuiescence{PreRegistrationSHA256: hx("q01c record"), Raw: []byte(`{"contract":"arena.d9.q01c.v1"}`),
		CampaignID: view.Authority.CampaignID, ClusterUID: view.Authority.Cohort.KubeSystemUID, MinGateAGapSeconds: 60}
	d.auth.ProductionAuthoritySHA256, d.auth.CampaignID, d.auth.CompoundPairs = pilot.SHA256, view.Authority.CampaignID, pairs
	d.raw, _ = json.Marshal(d.auth)
	d.sha = hx2(d.raw)
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	d.d9.q01Queues = func(production.Slot) (bool, error) { return false, nil }

	return d
}

func (d *d9Harness) runCompound(mutate func(*Config)) (Result, error) {
	return d.runD9(0, func(c *Config) {
		c.Judge = compoundJudge{}
		if mutate != nil {
			mutate(c)
		}
	})
}

func kindsOf(entries []Entry, seq int64) []string {
	var out []string
	for _, e := range entries {
		if e.Sequence == seq && strings.HasPrefix(e.Kind, "GATE_A") {
			out = append(out, e.Kind)
		}
	}

	return out
}

// P: the compound slot runs member A's Gate-A, then member B's on the same
// slot world, binds both receipts, hands the gate both credentials and
// both envelopes, runs the E4 episode once, and is judged by q01c only. The
// harness pins a garbled q01c record, so the linked call site does not
// evaluate it: INCONCLUSIVE, REVIEW (Q01), never INCLUDE. The slot draws
// exactly one seed.
func TestC14CompoundSlotRunsBothGateAStagesThenTheEpisode(t *testing.T) {
	d := newCompoundHarness(t, []string{production.CompoundPair})
	_, err := d.runCompound(nil)
	s := d.assertStop(err, "Q01", 2)
	c := d.closing(2)
	if c.Outcome != OutcomeAccepted || c.OutcomeClass != ClassReviewContinue || d.sim.Runs[2] != 1 || s.Class != ClassReview {
		t.Fatalf("compound closing %+v runs=%d stop %+v", c, d.sim.Runs[2], s)
	}
	_, l, err := Status(d.root, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{KindGateAStarted, KindGateAVerdict, KindQuiescence, KindGateAAdmitted, KindGateABStarted, KindGateABVerdict, KindGateABAdmitted, KindQuiescence}
	if got := kindsOf(l.Entries(), 2); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("P000002 Gate-A records %v, want %v", got, want)
	}
	g := d.state().Gen(2)
	if !g.IsCompound() || !g.GateAStarted || !g.GateABStarted || g.GateA == nil || g.GateAB == nil || g.GateA.ReceiptSHA256 == g.GateAB.ReceiptSHA256 {
		t.Fatalf("gen %+v", g)
	}
	if g.Quiescence == nil || g.Quiescence.Contract != CompoundQuiescenceContract || g.Quiescence.Established || g.Quiescence.Outcome != q01.OutcomeInconclusive {
		t.Fatalf("quiescence %+v", g.Quiescence)
	}
	var sa, sb GateAStartedRecord
	for _, e := range l.Entries() {
		if e.Sequence == 2 && e.Kind == KindGateAStarted {
			_ = e.Decode(&sa)
		}
		if e.Sequence == 2 && e.Kind == KindGateABStarted {
			_ = e.Decode(&sb)
		}
	}
	if sa.Binding.ActuatorID != production.CompoundActuatorA || sb.Binding.ActuatorID != production.CompoundActuatorB ||
		sa.Binding.Target.Service != "svc-001" || sb.Binding.Target.Service != "svc-002" ||
		sa.Binding.WorldBundleSHA256 != sb.Binding.WorldBundleSHA256 || filepath.Base(sb.EvidenceDir) != "gate-a-b" {
		t.Fatalf("Gate-A bindings %+v / %+v", sa, sb)
	}
	// Seed accounting: one SLOT_SELECTED (one seed) per slot, two in all;
	// both Gate-A stages ran on the compound slot's own world bundle.
	seeds := map[int64]bool{}
	for _, e := range l.Entries() {
		if e.Kind == KindSlotSelected {
			var r SelectedRecord
			_ = e.Decode(&r)
			seeds[r.Seed] = true
			if e.Sequence == 2 && (r.CompoundFamily != production.CompoundFamilyB || r.WorldBundleSHA256 != sa.Binding.WorldBundleSHA256) {
				t.Fatalf("compound SLOT_SELECTED %+v", r)
			}
		}
	}
	if len(seeds) != 2 {
		t.Fatalf("seeds drawn %v", seeds)
	}
	run := g.Planned.RunDir
	if g.Planned.ScenarioID != "E4" || strings.Join(g.Planned.FaultIDs, ",") != "F-SERVICE-LATENCY,F-POD-CRASH" {
		t.Fatalf("plan %+v", g.Planned)
	}
	for _, f := range []string{GateAEnvelopePath(run), GateABEnvelopePath(run), filepath.Join(CredentialDir(run), "F-SERVICE-LATENCY.json"),
		filepath.Join(CredentialDir(run), "F-POD-CRASH.json"), filepath.Join(filepath.Dir(run), "gate-a-b-"+GateAVerdictFile)} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
	raw, err := os.ReadFile(Q01VerdictPath(d.layout().PrivateDir(2)))
	if err != nil || !strings.Contains(string(raw), "arena.d9.q01c-verdict.v1") || !strings.Contains(string(raw), "q01c not evaluated") {
		t.Fatalf("q01c verdict file %s %v", raw, err)
	}
}

// P: a q01c PASS (test hook standing in for the linked contract) closes the
// compound slot INCLUDE; the ledger replays.
func TestC14CompoundSlotQ01CPassIsInclude(t *testing.T) {
	d := newCompoundHarness(t, []string{production.CompoundPair})
	var seen compoundQ01Input
	d.d9.compoundEvaluate = func(in compoundQ01Input) compoundQ01Verdict {
		seen = in
		return compoundQ01Verdict{Raw: []byte("{\"outcome\":\"PASS\"}\n"), Outcome: q01.OutcomePass, Established: true}
	}
	_, err := d.runCompound(nil)
	if err != nil && !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	c := d.closing(2)
	if c.Outcome != OutcomeAccepted || c.OutcomeClass != ClassInclude {
		t.Fatalf("compound closing %+v (%v)", c, err)
	}
	if seen.A.ActuatorID != production.CompoundActuatorA || seen.B.ActuatorID != production.CompoundActuatorB || seen.GateA.State == "" ||
		seen.GateAB.At.Before(seen.GateA.At) || seen.Proof.CallerX != "svc-001" || seen.Proof.CalleeY != "svc-002" || seen.ScheduleSHA256 == "" ||
		seen.Scenario != production.CompoundScenarioID || seen.TolerancesSHA256 != hx("q01c record") || seen.B.Params["pod_count"] != 1 {
		t.Fatalf("q01c inputs %+v", seen)
	}
}

// N: member B's Gate-A NOT_QUALIFIED closes the compound slot G01 from
// GATE_A_B_STARTED: consumed, the episode never runs, A's receipt unused.
func TestC14CompoundMemberBNotQualifiedClosesG01(t *testing.T) {
	d := newCompoundHarness(t, []string{production.CompoundPair})
	d.d9.GateA = &failMember{inner: &stageQualifier{clock: d.sim.Clock}, actuator: production.CompoundActuatorB}
	_, err := d.runCompound(nil)
	d.assertStop(err, "G01", 2)
	c := d.closing(2)
	g := d.state().Gen(2)
	if c.Outcome != OutcomeGateANotQualified || d.sim.Runs[2] != 0 || !g.GateABStarted || g.GateA == nil || g.GateAB == nil || g.Planned != nil {
		t.Fatalf("closing %+v runs=%d gen %+v", c, d.sim.Runs[2], g)
	}
	if _, err := os.Stat(CredentialDir(filepath.Join(d.layout().EpisodeDir(2), "run"))); err == nil {
		t.Fatal("member A's receipt was handed out after B failed")
	}
}

// N: member A's NOT_QUALIFIED closes the slot before member B starts.
func TestC14CompoundMemberANotQualifiedNeverStartsB(t *testing.T) {
	d := newCompoundHarness(t, []string{production.CompoundPair})
	d.d9.GateA = &failMember{inner: &stageQualifier{clock: d.sim.Clock}, actuator: production.CompoundActuatorA}
	_, err := d.runCompound(nil)
	d.assertStop(err, "G01", 2)
	g := d.state().Gen(2)
	if g.GateABStarted || len(d.entries(KindGateABStarted)) != 0 {
		t.Fatal("member B started after member A failed")
	}
}

// N: without the compound pair the compound slot is not admitted
// (SKIPPED_NOT_AUTHORIZED under SKIP_RECORDED); compound_pairs is refused
// on a non-compound authority; a Gate-A-only run of a compound authority is
// refused.
func TestC14CompoundAuthorizationRefusals(t *testing.T) {
	d := newCompoundHarness(t, nil)
	if _, err := d.runCompound(nil); err != nil && !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	if c := d.closing(2); c.Outcome != OutcomeSkippedNotAuth || len(d.entries(KindGateAStarted)) != 0 {
		t.Fatalf("unauthorized compound slot %+v", c)
	}
	bad := newCompoundHarness(t, []string{"LATENCY_DEGRADATION+SERVICE_ERROR"})
	if _, err := bad.runCompound(nil); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("wrong pair: %v", err)
	}
	single := newD9Harness(t, []string{famLatency})
	single.auth.CompoundPairs = []string{production.CompoundPair}
	single.raw, _ = json.Marshal(single.auth)
	single.sha = hx2(single.raw)
	if _, err := single.runD9(0, nil); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("compound_pairs on a single authority: %v", err)
	}
	g := newCompoundHarness(t, []string{production.CompoundPair})
	g.d9.StopAfterGateA = true
	if _, err := g.runCompound(nil); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("Gate-A-only compound: %v", err)
	}
}

// Adversarial replay: member B's phases exist only for a compound slot, a
// compound slot never plans straight after A, and each contract judges
// only its own kind of slot.
func TestC14CompoundReplayRules(t *testing.T) {
	single := &GenState{Phase: PhaseGateAAdmitted, Selected: &SelectedRecord{}}
	comp := &GenState{Phase: PhaseGateAAdmitted, Selected: &SelectedRecord{CompoundFamily: production.CompoundFamilyB}}
	if legalCompoundNext(single, PhaseGateABStarted) || !legalCompoundNext(single, PhasePlanned) {
		t.Fatal("single slot")
	}
	if !legalCompoundNext(comp, PhaseGateABStarted) || legalCompoundNext(comp, PhasePlanned) {
		t.Fatal("compound slot")
	}
	if !legalNext(PhaseGateAAdmitted, PhaseGateABStarted) || !legalNext(PhaseGateABAdmitted, PhasePlanned) || legalNext(PhaseGateABStarted, PhasePlanned) ||
		legalNext(PhaseSelected, PhaseGateABStarted) {
		t.Fatal("legalNext")
	}
	comp.GateABStarted, comp.GateAB = true, &GateAVerdictRecord{}
	if quiescenceContractOf(single, CompoundQuiescenceContract) || !quiescenceContractOf(single, q01.ContractV3) ||
		quiescenceContractOf(comp, q01.ContractV3) || !quiescenceContractOf(comp, CompoundQuiescenceContract) {
		t.Fatal("contract binding")
	}
	// A GATE_A_B_* record in a single-slot ledger is refused at replay.
	d := newD9Harness(t, []string{famLatency})
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	if _, err := d.runD9(0, nil); !errors.Is(err, ErrStopped) {
		t.Fatalf("setup: %v", err)
	}
	_, l, err := Status(d.root, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	var cut []Entry
	for _, e := range l.Entries() {
		cut = append(cut, e)
		if e.Kind == KindGateAAdmitted && e.Sequence == 2 {
			break
		}
	}
	forged := cut[len(cut)-1]
	forged.Kind = KindGateABStarted
	if _, err := DeriveState(append(cut, forged)); !errors.Is(err, ErrLedger) {
		t.Fatalf("forged GATE_A_B_STARTED replayed: %v", err)
	}
}

// failMember fails one member's Gate-A stage (writes nothing).
type failMember struct {
	inner    slotgatea.Qualifier
	actuator string
}

func (f *failMember) Qualify(ctx context.Context, req slotgatea.Request) error {
	if req.Want.ActuatorID == f.actuator {
		return errors.New("synthetic NOT_QUALIFIED")
	}

	return f.inner.Qualify(ctx, req)
}

var _ = time.Second
var _ = factory.EpisodeModeHealthy

// Seed accounting of the C14 live scope (operator message C14-DELEGATED-LIVE:
// <= 4 fresh seeds in all): the R1-F12 first stage needs only a Gate-A
// stage, so a revision-3 authority of ONE slot (the CONTROLLED_FAULT slot,
// no HEALTHY slot) is a single-seed first stage: its Gate-A-only run seals
// one seed and closes S01. With the compound case (HEALTHY + compound slot,
// one seed each, both Gate-A stages on the compound slot's world) the
// whole scope is 1 + 2 = 3 seeds.
func TestC14SingleSeedFirstStage(t *testing.T) {
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["slot_budget"] = map[string]any{"status": production.SlotBudgetPreregistered, "gate_a_max_seconds": 3000, "slot_max_seconds": 3600,
		"inter_slot_max_seconds": 300, "epoch_max_seconds": 28800, "human_preregistration_sha256": hx("SYNTHETIC test pre-registration")}
	m["authority_revision"] = production.PilotAuthorityRevisionCasePartitioned
	m["selector_version"] = production.PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": "c14-first-stage", "case_index": 2, "case_count": 64}
	ep := m["epoch"].(map[string]any)
	ep["size"], ep["healthy_slots"], ep["controlled_fault_slots"] = 1, 0, 1
	ep["slots"] = []any{map[string]any{"slot_index": 0, "episode_mode": "CONTROLLED_FAULT", "regime": "small_sparse", "load_profile": "HEALTHY_LOW",
		"fault_family": famLatency}}
	raw, _ := json.MarshalIndent(m, "", "  ")
	pilot, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatalf("one-slot first-stage authority: %v", err)
	}
	d := newD9Harness(t, []string{famLatency})
	view := PilotView(pilot)
	d.pilot, d.s = pilot, view
	d.sim = NewSim(view, testRuntime, testCanary)
	d.sim.Pilot = &pilot.Authority
	d.d9.Pilot, d.d9.StopAfterGateA = pilot, true
	d.d9.GateA = &stageQualifier{clock: d.sim.Clock}
	d.auth.ProductionAuthoritySHA256 = pilot.SHA256
	d.raw, _ = json.Marshal(d.auth)
	d.sha = hx2(d.raw)
	_, err = d.runD9(0, nil)
	d.assertStop(err, "S01", 1)
	if n := len(d.entries(KindSlotSelected)); n != 1 || len(d.entries(KindGateAAdmitted)) != 1 || d.sim.Runs[1] != 0 {
		t.Fatalf("first stage: %d slots selected, runs %d", n, d.sim.Runs[1])
	}
	_, l, _ := Status(d.root, ModeDryRun)
	var es EpochSealedRecord
	for _, e := range l.Entries() {
		if e.Kind == KindEpochSealed {
			_ = e.Decode(&es)
		}
	}
	schedRaw, _ := os.ReadFile(filepath.Join(d.root, es.SchedulePath[len(d.root):]))
	var sched production.Schedule
	if err := json.Unmarshal(schedRaw, &sched); err != nil || len(sched.Slots) != 1 {
		t.Fatalf("first-stage schedule seals %d slots (%v)", len(sched.Slots), err)
	}
}
