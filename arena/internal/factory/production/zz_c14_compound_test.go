package production

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// C14-COMPOUND: pilot authority revision 4 (docs/day9/compound/AUTHORITY-REV4.md).

const podCrashBinding = `{"actuator_id": "F-POD-CRASH", "effect_receipt": {"affected_signal": "crashed_path_ops", "min_affected_fraction": 0.01, "min_affected_ops": 2}, "expected_experimental_condition": "POD_CRASH_RESTART", "family": "POD_CRASH_RESTART", "ladder": [{"pod_count": 1}], "operation": "kubernetes.pod_crash", "provider_kind": "kubernetes", "target_rule": "SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA", "wave": 1}`

var testQ01CSHA = strings.Repeat("e", 64)

// compoundBlock is the pinned DC-1 block as a JSON object.
func compoundBlock(t *testing.T) map[string]any {
	t.Helper()
	c := CompoundContract{Schema: CompoundContractSchema, Release: CompoundRelease, ScenarioID: CompoundScenarioID,
		HarnessScenario: CompoundHarnessScenario, ScenarioVersion: dc1.ScenarioVersion, Relationship: CompoundRelationship,
		Members: DC1Members(), TopologyRule: dc1.TopologyRule, MinTargetRPS: CompoundMinTargetRPS, Schedule: DC1Schedule(),
		DrainRule: dc1.DrainRule, F01MemberRule: dc1.MemberRule,
		QuiescenceContract: CompoundQuiescenceSchema, QuiescenceRecordSHA256: testQ01CSHA}
	raw, _ := json.Marshal(c)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}

	return m
}

// rev4Raw turns the embedded authority into a revision-4 compound one:
// the revision-3 case partition, exactly F02 and F01 admitted, the
// [HEALTHY, compound] epoch and the pinned block, then optional edits.
func rev4Raw(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()

	return rev3Raw(t, "c14-dc1", 3, 64, func(m map[string]any) {
		m["authority_revision"] = PilotAuthorityRevisionCompound
		var pod map[string]any
		if err := json.Unmarshal([]byte(podCrashBinding), &pod); err != nil {
			t.Fatal(err)
		}
		for _, x := range m["actuator_families"].([]any) {
			af := x.(map[string]any)
			switch af["actuator_id"] {
			case CompoundActuatorA:
			case CompoundActuatorB:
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
				"fault_family": CompoundFamilyA, "compound_family": CompoundFamilyB},
		}
		m["compound"] = compoundBlock(t)
		if edit != nil {
			edit(m)
		}
	})
}

func mustRev4(t *testing.T) PilotSealed {
	t.Helper()
	s, err := DecodePilot(rev4Raw(t, nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// compoundJudge is a deterministic stand-in for the revision-4 WorldJudge:
// fakeJudge's eligibility and fingerprints, plus a private slot graph and
// DC-1 target facts. One seed in three has no DOWN1 pair at all.
//
//	svc-000 (entry) -> svc-001, svc-002
//	svc-001 -> svc-003; svc-002 -> svc-004, svc-005; svc-003 -> svc-006
//	svc-005 consumes queue-001 (never a member B)
type compoundJudge struct {
	fakeJudge
	// slots, when set, replaces the graph (adversarial re-judging).
	slots map[string]config.SlotGroundTruth
	// optional names a service whose calls are not required.
	optional string
}

func (c *compoundJudge) Judge(regime string, seed int64, profile, episodeID string) (Judgment, error) {
	j, err := c.fakeJudge.Judge(regime, seed, profile, episodeID)
	if err != nil || j.Verdict != VerdictEligible {
		return j, err
	}
	s := strconv.FormatInt(seed, 10)
	slots := map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-001", "c1": "svc-002"}},
		"svc-001": {Calls: map[string]string{"c0": "svc-003"}},
		"svc-002": {Calls: map[string]string{"c0": "svc-004", "c1": "svc-005"}},
		"svc-003": {Calls: map[string]string{"c0": "svc-006"}},
		"svc-004": {},
		"svc-005": {Queues: map[string]string{"q0": "queue-001"}},
		"svc-006": {Datastores: map[string]string{"d0": "ds-001"}},
	}
	if h64("nopair", s)%3 == 0 {
		// No sync edge between two member targets.
		slots["svc-001"] = config.SlotGroundTruth{}
		slots["svc-002"] = config.SlotGroundTruth{Calls: map[string]string{"c1": "svc-005"}}
		slots["svc-003"] = config.SlotGroundTruth{}
	}
	if c.slots != nil {
		slots = c.slots
	}
	j.Targets = nil
	for _, svc := range []string{"svc-001", "svc-002", "svc-003"} {
		j.Targets = append(j.Targets, TargetFact{Family: CompoundFamilyA, Service: svc, ExpectedRPS: 2.5, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	}
	for _, svc := range []string{"svc-003", "svc-004", "svc-005", "svc-006"} {
		j.Targets = append(j.Targets, TargetFact{Family: CompoundFamilyB, Service: svc, ExpectedRPS: 1.6, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	}
	// Below the 1.15 rps compound floor (but above the frozen 1.0 rule).
	j.Targets = append(j.Targets, TargetFact{Family: CompoundFamilyB, Service: "svc-001", ExpectedRPS: 1.1, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	judgeSlots(&j, slots, []string{"svc-000"})
	j.RequiredCalls = allRequired(slots)
	if c.optional != "" {
		delete(j.RequiredCalls[c.optional], "c0")
		delete(j.RequiredCalls[c.optional], "c1")
	}

	return j, nil
}

// allRequired marks every sync call slot required.
func allRequired(slots map[string]config.SlotGroundTruth) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for svc, s := range slots {
		out[svc] = map[string]bool{}
		for slot, t := range s.Calls {
			if !strings.HasPrefix(t, "queue:") {
				out[svc][slot] = true
			}
		}
	}

	return out
}

type compoundFixture struct {
	s     PilotSealed
	sched Schedule
	raw   []byte
	sha   string
	judge *compoundJudge
}

func newCompoundFixture(t *testing.T) compoundFixture {
	t.Helper()
	s := mustRev4(t)
	j := &compoundJudge{}
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: j})
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return compoundFixture{s: s, sched: sched, raw: raw, sha: sha, judge: &compoundJudge{}}
}

// P: a revision-4 authority decodes; it keeps the revision-3 selector and
// case partition, admits exactly the two members and carries the block.
func TestC14Revision4AuthorityDecodes(t *testing.T) {
	s := mustRev4(t)
	a := s.Authority
	if !a.IsCompound() || a.Selector() != PilotCaseSelectorVersion || a.CasePartition == nil || a.Compound.Schedule != DC1Schedule() {
		t.Fatalf("rev4 %+v", a.Compound)
	}
	if got := DC1Schedule(); got.AApplyS != 180 || got.BApplyS != 300 || got.TTLS != 240 || got.OnsetShiftS != 60 || got.RecoveryGraceS != 300 {
		t.Fatalf("DC-1 schedule %+v", got)
	}
	// Revision 4 keeps the revision-3 seed stream (design 9a).
	r3 := mustRev3(t, "c14-dc1", 3, 64)
	for slot := 0; slot < 2; slot++ {
		for c := 0; c < 128; c++ {
			if PilotSeedAt(a, pilotTestRuntime, 1, slot, c) != PilotSeedAt(r3.Authority, pilotTestRuntime, 1, slot, c) {
				t.Fatal("revision 4 changed the case seed stream")
			}
		}
	}
	if wj := a.WorldJudge(pilotTestRuntime); !wj.NineFamily || !wj.Compound {
		t.Fatalf("rev4 judge %+v", wj)
	}
	if wj := r3.Authority.WorldJudge(pilotTestRuntime); !wj.NineFamily || wj.Compound {
		t.Fatalf("rev3 judge %+v", wj)
	}
}

// N + adversarial: every deviation from the pinned DC-1 authority is
// refused, and no compound field is accepted below revision 4.
func TestC14Revision4Refusals(t *testing.T) {
	set := func(path string, v any) func(map[string]any) {
		return func(m map[string]any) {
			parts := strings.Split(path, ".")
			cur := m
			for _, p := range parts[:len(parts)-1] {
				cur = cur[p].(map[string]any)
			}
			cur[parts[len(parts)-1]] = v
		}
	}
	slot := func(i int, k string, v any) func(map[string]any) {
		return func(m map[string]any) {
			m["epoch"].(map[string]any)["slots"].([]any)[i].(map[string]any)[k] = v
		}
	}
	admit := func(id string) func(map[string]any) {
		return func(m map[string]any) {
			for _, x := range m["actuator_families"].([]any) {
				af := x.(map[string]any)
				if af["actuator_id"] == id {
					af["pilot_admitted"] = false
					delete(af, "schedule_binding")
					af["not_admitted_reason"] = "test"
				}
			}
		}
	}
	cases := map[string]func(map[string]any){
		"no compound block":        func(m map[string]any) { delete(m, "compound") },
		"revision 3 with compound": set("authority_revision", PilotAuthorityRevisionCasePartitioned),
		"revision 2 selector":      set("selector_version", PilotSelectorVersion),
		"no case partition":        func(m map[string]any) { delete(m, "case_partition") },
		"schema":                   set("compound.schema", "arena.d9.compound-contract.v2"),
		"release":                  set("compound.release", "C13"),
		"scenario":                 set("compound.scenario_id", "S-INDEPENDENT-COMPOUND/IC-6"),
		"harness E3":               set("compound.harness_scenario", "E3"),
		"version 5":                set("compound.scenario_version", 5),
		"independent":              set("compound.relationship", "independent"),
		"topology":                 set("compound.topology_rule", "DOWNSTREAM_DISJOINT_V1"),
		"min rps":                  set("compound.min_target_rps", 1.0),
		"onset":                    set("compound.schedule.onset_shift_s", 0),
		"ttl":                      set("compound.schedule.ttl_s", 180),
		"grace":                    set("compound.schedule.recovery_grace_s", 180),
		"drain O4":                 set("compound.drain_rule", "NO_HARNESS_CHANGE_O4"),
		"member rule":              set("compound.f01_member_rule", "FIXED_WINDOW"),
		"q01 v3":                   set("compound.quiescence_contract", "arena.d9.q01.v3"),
		"q01c sha":                 set("compound.quiescence_record_sha256", "abc"),
		"members swapped": func(m map[string]any) {
			ms := m["compound"].(map[string]any)["members"].([]any)
			ms[0], ms[1] = ms[1], ms[0]
		},
		"provider member": func(m map[string]any) {
			m["compound"].(map[string]any)["members"].([]any)[1].(map[string]any)["actuator_id"] = "F-MINIO-LATENCY"
		},
		"compound on healthy slot": slot(0, "compound_family", CompoundFamilyB),
		"A family F01":             slot(1, "fault_family", CompoundFamilyB),
		"B family F05":             slot(1, "compound_family", "REDIS_SLOW"),
		"small_dense":              slot(1, "regime", "small_dense"),
		"two load profiles":        slot(0, "load_profile", "HEALTHY_NORMAL"),
		"F01 not admitted":         admit(CompoundActuatorB),
		"F02 not admitted":         admit(CompoundActuatorA),
		"extra admitted family": func(m map[string]any) {
			for _, x := range m["actuator_families"].([]any) {
				af := x.(map[string]any)
				if af["actuator_id"] == "F-ERROR-RATE" {
					af["pilot_admitted"] = true
					af["schedule_binding"] = map[string]any{"actuator_id": "F-ERROR-RATE"}
				}
			}
		},
		"three slots": func(m map[string]any) {
			ep := m["epoch"].(map[string]any)
			ep["size"], ep["healthy_slots"] = 3, 2
			ep["slots"] = append(ep["slots"].([]any), map[string]any{"slot_index": 2, "episode_mode": "HEALTHY", "regime": "small_sparse", "load_profile": "HEALTHY_LOW"})
		},
	}
	for name, edit := range cases {
		if _, err := DecodePilot(rev4Raw(t, edit), EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A revision-3 authority never carries compound_family.
	raw := rev3Raw(t, "c14-dc1", 3, 64, func(m map[string]any) {
		m["epoch"].(map[string]any)["slots"].([]any)[1].(map[string]any)["compound_family"] = CompoundFamilyB
	})
	if _, err := DecodePilot(raw, EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
		t.Errorf("rev3 compound_family: %v", err)
	}
}

// P: the revision-4 derivation selects the compound slot by the DC-1 pair
// rule (first proven pair in target-key order, both >= 1.15 rps), seals
// member B and the proof, rejects worlds without a pair and records the
// rule. The slot draws exactly one seed (seed accounting).
func TestC14Revision4DerivationSealsTheDC1Pair(t *testing.T) {
	f := newCompoundFixture(t)
	if f.sched.Status != StatusPilotSealed || len(f.sched.Slots) != 2 {
		t.Fatalf("schedule %s %d slots", f.sched.Status, len(f.sched.Slots))
	}
	if !reflect.DeepEqual(f.sched.EligibilityDerivation, append(append([]string(nil), PilotCaseEligibilityDerivation...), CompoundEligibilityDerivation...)) {
		t.Fatal("revision-4 derivation lines")
	}
	h, c := f.sched.Slots[0], f.sched.Slots[1]
	if h.IsCompound() || h.FaultB != nil || h.CompoundProof != nil {
		t.Fatalf("healthy slot %+v", h)
	}
	if c.Empty || !c.IsCompound() || c.Fault == nil || c.FaultB == nil || c.CompoundProof == nil {
		t.Fatalf("compound slot %+v", c)
	}
	if c.Fault.ProviderRef != "target/p000002" || c.FaultB.ProviderRef != "target/p000002-b" || c.Fault.ParametersSealed || c.FaultB.ParametersSealed {
		t.Fatalf("members %+v / %+v", c.Fault, c.FaultB)
	}
	p := c.CompoundProof
	if p.CallerX != c.Fault.TargetService || p.CalleeY != c.FaultB.TargetService || p.Rule != dc1.TopologyRule || p.PairsEvaluated < 1 {
		t.Fatalf("proof %+v", p)
	}
	// The selected pair is a proven DOWN1 pair and the first in key order.
	if _, err := dc1.ProveDependent((&compoundJudge{}).graphFor(t, c.Seed), p.CallerX, p.CalleeY, []string{"svc-000"}, allRequired((&compoundJudge{}).graphFor(t, c.Seed))); err != nil {
		t.Fatal(err)
	}
	if p.CalleeY == "svc-005" || p.CalleeY == "svc-001" {
		t.Fatalf("selected a queue consumer or a sub-floor target %s", p.CalleeY)
	}
	// Worlds without a pair were rejected NO_DEPENDENT_FAULT_PAIR (some seed
	// in the slot's draw order has none).
	rejected := 0
	for _, r := range c.RejectedBeforeSelected {
		if r.Verdict == VerdictNoDependentFaultPair {
			rejected++
		}
	}
	t.Logf("compound slot seed %d, %d candidates rejected for no pair, %d evaluated", c.Seed, rejected, c.EvaluatedCount)
	// Seed accounting: one selected seed per slot, two in total.
	if c.Seed == 0 || h.Seed == 0 || c.Seed == h.Seed {
		t.Fatalf("seeds %d %d", h.Seed, c.Seed)
	}
	// Deterministic: re-derivation is byte-identical.
	again, err := DerivePilot(PilotDeriveInput{Sealed: f.s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &compoundJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, sha, _ := again.Encode(); sha != f.sha {
		t.Fatal("revision-4 derivation is not deterministic")
	}
	if _, err := DecodePilotSchedule(f.raw, f.sha, f.s.Authority); err != nil {
		t.Fatal(err)
	}
}

func (c *compoundJudge) graphFor(t *testing.T, seed int64) map[string]config.SlotGroundTruth {
	t.Helper()
	j, err := c.Judge("small_sparse", seed, "HEALTHY_LOW", "ep-x")
	if err != nil {
		t.Fatal(err)
	}

	return j.Slots
}

// N: no pair in any candidate: the compound slot is EMPTY, never relaxed.
func TestC14Revision4NoPairIsEmpty(t *testing.T) {
	s := mustRev4(t)
	j := &compoundJudge{slots: map[string]config.SlotGroundTruth{"svc-000": {Calls: map[string]string{"c0": "svc-001", "c1": "svc-003"}}}}
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: j})
	if err != nil {
		t.Fatal(err)
	}
	c := sched.Slots[1]
	if !c.Empty || c.FaultB != nil || c.CompoundProof != nil {
		t.Fatalf("slot %+v", c)
	}
	for _, r := range c.RejectedBeforeSelected {
		if r.Verdict != VerdictNoDependentFaultPair && r.Verdict != VerdictProfileIneligible {
			t.Fatalf("rejection %+v", r)
		}
	}
}

// N + adversarial: a decoded schedule never carries compound fields below
// revision 4, a sealed member-B parameter, or a compound slot without its
// member B and proof.
func TestC14ScheduleDecodeRefusesCompoundTampering(t *testing.T) {
	f := newCompoundFixture(t)
	mut := func(name string, a PilotAuthority, edit func(*Schedule)) {
		t.Helper()
		var s Schedule
		if err := json.Unmarshal(f.raw, &s); err != nil {
			t.Fatal(err)
		}
		edit(&s)
		raw, sha := reseal(t, s)
		if _, err := DecodePilotSchedule(raw, sha, a); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s: %v", name, err)
		}
	}
	mut("B params sealed", f.s.Authority, func(s *Schedule) { s.Slots[1].FaultB.ParametersSealed = true })
	mut("no proof", f.s.Authority, func(s *Schedule) { s.Slots[1].CompoundProof = nil })
	mut("no member B", f.s.Authority, func(s *Schedule) { s.Slots[1].FaultB = nil })
	mut("B on healthy slot", f.s.Authority, func(s *Schedule) { s.Slots[0].FaultB = s.Slots[1].FaultB })
	r3 := mustRev3(t, "c14-dc1", 3, 64).Authority
	mut("rev3 schedule with member B", r3, func(s *Schedule) {})
}

func compoundPlan(t *testing.T, f compoundFixture) (PilotSlotPlan, SlotPlan) {
	t.Helper()
	p, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), 2, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := p.BindGateACompound(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}},
		GateAParameters{ReceiptSHA256: strings.Repeat("d", 64), Params: map[string]int64{"pod_count": 1}})
	if err != nil {
		t.Fatal(err)
	}

	return p, plan
}

// P: the compound plan awaits both Gate-A stages and binds both receipts:
// E4 [A, B], both context plans, both targets-file bindings.
func TestC14CompoundPlanBindsBothMembers(t *testing.T) {
	f := newCompoundFixture(t)
	p, plan := compoundPlan(t, f)
	if !p.AwaitingGateA() || !p.IsCompound() || p.FaultB.ActuatorID != CompoundActuatorB || p.Fault.ActuatorID != CompoundActuatorA {
		t.Fatalf("pending %+v", p)
	}
	if _, err := p.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}}); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("single bind of a compound slot: %v", err)
	}
	if plan.ScenarioID != "E4" || !reflect.DeepEqual(plan.FaultIDs, []string{CompoundActuatorA, CompoundActuatorB}) {
		t.Fatalf("run arguments %s %v", plan.ScenarioID, plan.FaultIDs)
	}
	ca, cb := plan.Context.ControlledFault, plan.Context.ControlledFaultB
	if ca == nil || cb == nil || ca.SealedParametersSHA256 != testReceiptSHA || cb.SealedParametersSHA256 != strings.Repeat("d", 64) ||
		ca.ProviderRef != "target/p000002" || cb.ProviderRef != "target/p000002-b" || cb.Params["pod_count"] != 1 {
		t.Fatalf("contexts %+v / %+v", ca, cb)
	}
	var targets struct {
		Episode struct {
			Faults map[string]map[string]any `json:"faults"`
		} `json:"episode"`
		Targets map[string]map[string]any `json:"targets"`
	}
	if err := json.Unmarshal(plan.Files[0].Raw, &targets); err != nil {
		t.Fatal(err)
	}
	if len(targets.Episode.Faults) != 2 || len(targets.Targets) != 2 || targets.Targets["target/p000002-b"]["kind"] != "kubernetes" {
		t.Fatalf("targets file %s", plan.Files[0].Raw)
	}
	for name, g := range map[string][2]GateAParameters{
		"same receipt": {{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}}, {ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"pod_count": 1}}},
		"A not a rung": {{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 650}}, {ReceiptSHA256: strings.Repeat("d", 64), Params: map[string]int64{"pod_count": 1}}},
		"B not a rung": {{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}}, {ReceiptSHA256: strings.Repeat("d", 64), Params: map[string]int64{"pod_count": 2}}},
		"B digest":     {{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}}, {ReceiptSHA256: "x", Params: map[string]int64{"pod_count": 1}}},
		"bad deploy":   {{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}, BadDeploy: &EpisodeBadDeploy{}}, {ReceiptSHA256: strings.Repeat("d", 64), Params: map[string]int64{"pod_count": 1}}},
	} {
		if _, err := p.BindGateACompound(g[0], g[1]); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The healthy slot of a revision-4 schedule is a plain E1 plan.
	hp, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), 1, emptyRef)
	if err != nil || hp.Plan == nil || hp.FaultB != nil || hp.Plan.Context.ControlledFaultB != nil || hp.Plan.ScenarioID != "E1" {
		t.Fatalf("healthy %+v %v", hp, err)
	}
}

func compoundClaim(f compoundFixture, plan SlotPlan) EpisodeClaim {
	pf := pilotFixture{s: f.s, sched: f.sched, raw: f.raw, sha: f.sha}
	c := pilotClaimFor(pf, plan, f.raw)
	if cb := plan.Context.ControlledFaultB; cb != nil {
		x := *cb
		x.Params = cloneParams(cb.Params)
		c.Context.ControlledFaultB = &x
		c.FaultB = &ClaimFault{Service: cb.TargetService, Slot: cb.TargetSlot, Ref: cb.ProviderRef, Kind: cb.ProviderKind, Params: cloneParams(cb.Params)}
	}

	return c
}

// P: the exact compound claim is admitted with one attestation per member,
// each against its own receipt and binding.
func TestC14VerifyCompoundEpisodeAdmitsTheExactClaim(t *testing.T) {
	f := newCompoundFixture(t)
	_, plan := compoundPlan(t, f)
	att := &fakeAttestor{}
	if _, _, err := VerifyPilotEpisode(f.s, compoundClaim(f, plan), f.judge, att); err != nil {
		t.Fatal(err)
	}
	if len(att.seen) != 2 || att.seen[0].ActuatorID != CompoundActuatorB || att.seen[1].ActuatorID != CompoundActuatorA ||
		att.seen[0].ReceiptSHA256 == att.seen[1].ReceiptSHA256 || att.seen[0].TargetService == att.seen[1].TargetService {
		t.Fatalf("attestations %+v", att.seen)
	}
}

// N + adversarial: every deviation of a compound claim is refused.
func TestC14VerifyCompoundEpisodeRefusals(t *testing.T) {
	f := newCompoundFixture(t)
	_, plan := compoundPlan(t, f)
	cases := map[string]func(*EpisodeClaim){
		"members swapped":   func(c *EpisodeClaim) { c.FaultIDs = []string{CompoundActuatorB, CompoundActuatorA} },
		"one member":        func(c *EpisodeClaim) { c.FaultIDs = []string{CompoundActuatorA} },
		"E2":                func(c *EpisodeClaim) { c.ScenarioID = "E2" },
		"E3":                func(c *EpisodeClaim) { c.ScenarioID = "E3" },
		"no context B":      func(c *EpisodeClaim) { c.Context.ControlledFaultB = nil },
		"no targets B":      func(c *EpisodeClaim) { c.FaultB = nil },
		"B target":          func(c *EpisodeClaim) { c.Context.ControlledFaultB.TargetService = "svc-004" },
		"B binding service": func(c *EpisodeClaim) { c.FaultB.Service = "svc-004" },
		"B binding ref":     func(c *EpisodeClaim) { c.FaultB.Ref = "target/p000002" },
		"B params": func(c *EpisodeClaim) {
			c.Context.ControlledFaultB.Params = map[string]int64{"pod_count": 2}
			c.FaultB.Params = map[string]int64{"pod_count": 2}
		},
		"B receipt = A's": func(c *EpisodeClaim) { c.Context.ControlledFaultB.SealedParametersSHA256 = testReceiptSHA },
		"A target":        func(c *EpisodeClaim) { c.Context.ControlledFault.TargetService = "svc-099" },
	}
	for name, edit := range cases {
		c := compoundClaim(f, plan)
		edit(&c)
		_, _, err := VerifyPilotEpisode(f.s, c, f.judge, &fakeAttestor{})
		var r *Refusal
		if !errors.As(err, &r) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A member-B attestation failure refuses (A's receipt is never enough).
	failB := &selectiveAttestor{fail: CompoundActuatorB}
	if _, _, err := VerifyPilotEpisode(f.s, compoundClaim(f, plan), f.judge, failB); refusal(t, err) != RefuseGateAAttestationRejected {
		t.Errorf("B attestation: %v", err)
	}
	// The re-judged world must re-derive the sealed proof.
	other := &compoundJudge{slots: map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-001", "c1": "svc-002", "c2": "svc-007"}},
		"svc-001": {Calls: map[string]string{"c0": "svc-003"}}, "svc-002": {Calls: map[string]string{"c0": "svc-004", "c1": "svc-005"}},
		"svc-003": {Calls: map[string]string{"c0": "svc-006"}}, "svc-004": {}, "svc-005": {Queues: map[string]string{"q0": "queue-001"}},
		"svc-006": {Datastores: map[string]string{"d0": "ds-001"}}, "svc-007": {Calls: map[string]string{"c0": "svc-001"}},
	}}
	if _, _, err := VerifyPilotEpisode(f.s, compoundClaim(f, plan), other, &fakeAttestor{}); refusal(t, err) != RefuseCompoundMismatch {
		t.Errorf("proof drift: %v", err)
	}
	// No attestor at all refuses.
	if _, _, err := VerifyPilotEpisode(f.s, compoundClaim(f, plan), f.judge, nil); refusal(t, err) != RefuseGateAAttestationMissing {
		t.Errorf("nil attestor: %v", err)
	}
}

type selectiveAttestor struct{ fail string }

func (a *selectiveAttestor) AttestPilotGateA(b PilotFaultBinding) error {
	if b.ActuatorID == a.fail {
		return fmt.Errorf("refused %s", b.ActuatorID)
	}

	return nil
}

// Adversarial: member B fields on a single-fault (revision-3) claim are
// refused; the single path is otherwise unchanged.
func TestC14SingleFaultClaimRefusesMemberB(t *testing.T) {
	f := newPilotFixture(t)
	_, plan := faultPlan(t, f)
	c := pilotClaimFor(f, plan, f.raw)
	c.FaultB = &ClaimFault{Service: "svc-001", Ref: "target/p000002-b", Kind: "kubernetes", Params: map[string]int64{"pod_count": 1}}
	if _, _, err := VerifyPilotEpisode(f.s, c, f.judge, &fakeAttestor{}); refusal(t, err) != RefuseFaultPlanMismatch {
		t.Errorf("single claim with member B: %v", err)
	}
	h := pilotClaimFor(f, healthyPlan(t, f), f.raw)
	h.FaultB = &ClaimFault{}
	if _, _, err := VerifyPilotEpisode(f.s, h, f.judge, &fakeAttestor{}); refusal(t, err) != RefuseModeMismatch {
		t.Errorf("healthy claim with member B: %v", err)
	}
	_ = factory.EpisodeModeHealthy
}

// The real cluster-free judge (WorldJudge of the revision-4 authority)
// derives the compound slot from generated worlds: a selected pair re-proves
// on the regenerated world's own configs (required X->Y call, Y no queue
// consumer, neither a declared entry service, both >= 1.15 rps), every
// rejection is a recorded verdict, and the epoch replays byte for byte.
func TestC14RealWorldJudgeDerivesTheCompoundSlot(t *testing.T) {
	if testing.Short() {
		t.Skip("real world generation")
	}
	s := mustRev4(t)
	j := s.Authority.WorldJudge(pilotTestRuntime)
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: j})
	if err != nil {
		t.Fatal(err)
	}
	c := sched.Slots[1]
	for _, r := range c.RejectedBeforeSelected {
		t.Logf("rejected %s seed %d: %s %s", r.CandidateID, r.Seed, r.Verdict, r.Detail)
	}
	if c.Empty {
		t.Logf("compound slot EMPTY after %d candidates (no DC-1 pair in this test runtime's draws)", c.EvaluatedCount)
	} else {
		p := c.CompoundProof
		t.Logf("compound slot seed %d: X=%s Y=%s edge %v required %v x_callers %v", c.Seed, p.CallerX, p.CalleeY, p.EdgeSlots, p.RequiredEdgeSlots, p.XCallers)
		bundle, err := worldgenGenerate(s, c)
		if err != nil {
			t.Fatal(err)
		}
		slots, _ := ServiceSlots(bundle)
		cfgs, _ := ServiceConfigs(bundle)
		again, err := dc1.ProveDependent(slots, p.CallerX, p.CalleeY, bundle.World.EntryServices, dc1.RequiredCallSlots(cfgs))
		if err != nil || !reflect.DeepEqual(again, p.DependentProof) || p.EntryBasis != dc1.EntryBasisDeclared || p.RequiredBasis != dc1.RequiredBasisConfig {
			t.Fatalf("proof does not re-derive: %v\n%+v\n%+v", err, again, p.DependentProof)
		}
		for _, q := range bundle.World.Queues {
			if q.Consumer == p.CalleeY {
				t.Fatalf("Y %s consumes %s", p.CalleeY, q.Name)
			}
		}
		if c.Fault.TargetExpectedRPS < CompoundMinTargetRPS || c.FaultB.TargetExpectedRPS < CompoundMinTargetRPS {
			t.Fatalf("member rates %v / %v", c.Fault.TargetExpectedRPS, c.FaultB.TargetExpectedRPS)
		}
	}
	again, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: j})
	if err != nil {
		t.Fatal(err)
	}
	_, a1, _ := sched.Encode()
	_, a2, _ := again.Encode()
	if a1 != a2 {
		t.Fatal("real compound epoch does not replay")
	}
}

func worldgenGenerate(s PilotSealed, sl Slot) (worldgen.Bundle, error) {
	return worldgen.Generate(GenerationInput(s.Authority.JudgeAuthority(), pilotTestRuntime, sl.Regime, sl.Seed, sl.LoadProfile))
}

// Delta (d) of the q01c interface: an X whose call to Y is not a required
// synchronous call is never a member A; with every candidate X optional the
// slot is EMPTY.
func TestC14PairRuleNeedsARequiredCall(t *testing.T) {
	s := mustRev4(t)
	for _, optional := range []string{"svc-001", "svc-002", "svc-003"} {
		sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &compoundJudge{optional: optional}})
		if err != nil {
			t.Fatal(err)
		}
		if c := sched.Slots[1]; !c.Empty && c.CompoundProof.CallerX == optional {
			t.Fatalf("optional caller %s selected as X", optional)
		}
	}
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: noRequired{}})
	if err != nil {
		t.Fatal(err)
	}
	if c := sched.Slots[1]; !c.Empty {
		t.Fatalf("a world with no required call selected %+v", c.CompoundProof)
	}
}

// noRequired is compoundJudge with no required call anywhere (and, as a
// judgment that never read the configs would have, a nil map: fail closed).
type noRequired struct{}

func (noRequired) Judge(regime string, seed int64, profile, episodeID string) (Judgment, error) {
	j, err := (&compoundJudge{}).Judge(regime, seed, profile, episodeID)
	j.RequiredCalls = nil

	return j, err
}
