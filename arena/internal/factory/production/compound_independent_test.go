package production

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// V2 WP1 item 4: pilot authority revision 5 (E3 independent compound,
// IC-1) and the member-B F-BAD-DEPLOY binding.

func icBlock(t *testing.T, famB, actB string) map[string]any {
	t.Helper()
	c := CompoundContract{Schema: CompoundContractSchema, Release: ICContractRelease, ScenarioID: ICScenarioID,
		HarnessScenario: ICHarnessScenario, ScenarioVersion: ICScenarioVersion, Relationship: ICRelationship,
		Members: []CompoundMember{{Role: "A", FaultFamily: CompoundFamilyA, ActuatorID: CompoundActuatorA, TargetRole: ICTargetRoleA},
			{Role: "B", FaultFamily: famB, ActuatorID: actB, TargetRole: ICTargetRoleB}},
		TopologyRule: ICTopologyRule, MinTargetRPS: ICMinTargetRPS, Schedule: ICSchedule()}
	raw, _ := json.Marshal(c)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}

	return m
}

// rev5Raw is a revision-5 authority: member A F-SERVICE-LATENCY, member B the
// given family, [HEALTHY, compound] small_dense.
func rev5Raw(t *testing.T, famB string, bindingB map[string]any, edit func(map[string]any)) []byte {
	t.Helper()
	actB := bindingB["actuator_id"].(string)

	return rev3Raw(t, "v2-ic1", 3, 64, func(m map[string]any) {
		m["authority_revision"] = PilotAuthorityRevisionIndependentCompound
		for _, x := range m["actuator_families"].([]any) {
			af := x.(map[string]any)
			switch af["actuator_id"] {
			case CompoundActuatorA:
			case actB:
				af["pilot_admitted"], af["schedule_binding"] = true, bindingB
				delete(af, "not_admitted_reason")
			default:
				if af["pilot_admitted"] == true {
					af["pilot_admitted"] = false
					delete(af, "schedule_binding")
					af["not_admitted_reason"] = "not an IC-1 member"
				}
			}
		}
		ep := m["epoch"].(map[string]any)
		ep["size"], ep["healthy_slots"], ep["controlled_fault_slots"] = 2, 1, 1
		ep["slots"] = []any{
			map[string]any{"slot_index": 0, "episode_mode": "HEALTHY", "regime": ICRegime, "load_profile": "HEALTHY_LOW"},
			map[string]any{"slot_index": 1, "episode_mode": "CONTROLLED_FAULT", "regime": ICRegime, "load_profile": "HEALTHY_LOW",
				"fault_family": CompoundFamilyA, "compound_family": famB},
		}
		m["compound"] = icBlock(t, famB, actB)
		if edit != nil {
			edit(m)
		}
	})
}

func podCrashMap(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(podCrashBinding), &m); err != nil {
		t.Fatal(err)
	}

	return m
}

// icJudge: fakeJudge plus an independent-pair graph.
//
//	svc-000 (entry) -> svc-001, svc-002
//	svc-001 -> svc-003 -> ds-001;  svc-002 -> svc-004
type icJudge struct {
	fakeJudge
	famB  string
	slots map[string]config.SlotGroundTruth
}

func icGraph() map[string]config.SlotGroundTruth {
	return map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-001", "c1": "svc-002"}},
		"svc-001": {Calls: map[string]string{"c0": "svc-003"}},
		"svc-002": {Calls: map[string]string{"c0": "svc-004"}},
		"svc-003": {Datastores: map[string]string{"d0": "ds-001"}},
		"svc-004": {},
	}
}

func (c *icJudge) Judge(regime string, seed int64, profile, episodeID string) (Judgment, error) {
	j, err := c.fakeJudge.Judge(regime, seed, profile, episodeID)
	if err != nil || j.Verdict != VerdictEligible {
		return j, err
	}
	slots := icGraph()
	if c.slots != nil {
		slots = c.slots
	}
	j.Targets = nil
	for _, svc := range []string{"svc-001", "svc-003"} {
		j.Targets = append(j.Targets, TargetFact{Family: CompoundFamilyA, Service: svc, ExpectedRPS: 2.5, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	}
	for _, svc := range []string{"svc-002", "svc-003", "svc-004"} {
		j.Targets = append(j.Targets, TargetFact{Family: c.famB, Service: svc, ExpectedRPS: 1.6, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	}
	judgeSlots(&j, slots, []string{"svc-000"})
	j.RequiredCalls = allRequired(slots)

	return j, nil
}

func icFixture(t *testing.T, famB string, bindingB map[string]any) compoundFixture {
	t.Helper()
	s, err := DecodePilot(rev5Raw(t, famB, bindingB, nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &icJudge{famB: famB}})
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return compoundFixture{s: s, sched: sched, raw: raw, sha: sha}
}

func TestV2ICScenarioVersionIsTheHarnessOverride(t *testing.T) {
	if ICScenarioVersion != episodeharness.FactoryIndependentCompoundVersion || ICOnsetShiftMaxS != 60 {
		t.Fatalf("IC-1 pins scenario v%d, the harness E3 override is v%d", ICScenarioVersion, episodeharness.FactoryIndependentCompoundVersion)
	}
}

func TestV2ICRevision5DecodesAndRefuses(t *testing.T) {
	s, err := DecodePilot(rev5Raw(t, "POD_CRASH_RESTART", podCrashMap(t), nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	if a := s.Authority; !a.IsIndependentCompound() || a.IsDependentCompound() || !a.IsCompound() || !a.compoundAuthority() {
		t.Fatalf("revision 5: IC %t DC-1 %t", a.IsIndependentCompound(), a.IsDependentCompound())
	}
	if _, err := DecodePilot(rev5Raw(t, "BAD_DEPLOY", nfAdmBinding("BAD_DEPLOY"), nil), EmbeddedNovelty); err != nil {
		t.Fatalf("F06 member B: %v", err)
	}
	cases := map[string]func(map[string]any){
		"DC-1 block": func(m map[string]any) { m["compound"] = compoundBlock(t) },
		"sparse regime": func(m map[string]any) {
			m["epoch"].(map[string]any)["slots"].([]any)[1].(map[string]any)["regime"] = "small_sparse"
		},
		"schedule": func(m map[string]any) { m["compound"].(map[string]any)["schedule"].(map[string]any)["ttl_s"] = 300 },
		"q01c rule": func(m map[string]any) {
			m["compound"].(map[string]any)["quiescence_contract"] = CompoundQuiescenceSchema
		},
		"version":     func(m map[string]any) { m["compound"].(map[string]any)["scenario_version"] = 6 },
		"harness":     func(m map[string]any) { m["compound"].(map[string]any)["harness_scenario"] = "E4" },
		"no compound": func(m map[string]any) { delete(m, "compound") },
		"slot family": func(m map[string]any) {
			m["epoch"].(map[string]any)["slots"].([]any)[1].(map[string]any)["compound_family"] = "SERVICE_ERROR"
		},
		"revision 4 tag": func(m map[string]any) { m["authority_revision"] = PilotAuthorityRevisionCompound },
	}
	for name, edit := range cases {
		if _, err := DecodePilot(rev5Raw(t, "POD_CRASH_RESTART", podCrashMap(t), edit), EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// F06 is member B only (X2): a block naming it as member A is refused.
	swap := func(m map[string]any) {
		mem := m["compound"].(map[string]any)["members"].([]any)
		mem[0].(map[string]any)["fault_family"], mem[0].(map[string]any)["actuator_id"] = "BAD_DEPLOY", "F-BAD-DEPLOY"
	}
	if _, err := DecodePilot(rev5Raw(t, "POD_CRASH_RESTART", podCrashMap(t), swap), EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
		t.Fatalf("F06 member A admitted: %v", err)
	}
}

func TestV2ICDerivationSealsAnIndependentPair(t *testing.T) {
	f := icFixture(t, "POD_CRASH_RESTART", podCrashMap(t))
	c := f.sched.Slots[1]
	if c.Empty || !c.IsCompound() || c.CompoundProof == nil || c.CompoundProof.Independent == nil || c.CompoundProof.CallerX != "" {
		t.Fatalf("compound slot %+v", c)
	}
	pr := c.CompoundProof.Independent
	if pr.ServiceA != c.Fault.TargetService || pr.ServiceB != c.FaultB.TargetService || pr.Rule != ICTopologyRule {
		t.Fatalf("proof %+v", pr)
	}
	if _, err := ProveIndependentPair(icGraph(), TargetFact{Service: pr.ServiceA}, TargetFact{Service: pr.ServiceB}, []string{"svc-000"}); err != nil {
		t.Fatalf("sealed pair is not independent: %v", err)
	}
	if !reflect.DeepEqual(f.sched.EligibilityDerivation, append(append([]string(nil), PilotCaseEligibilityDerivation...), ICEligibilityDerivation...)) {
		t.Fatal("revision-5 derivation lines")
	}
	if _, err := DecodePilotSchedule(f.raw, f.sha, f.s.Authority); err != nil {
		t.Fatal(err)
	}
	// A DC-1 authority refuses an IC schedule (and vice versa by the proof).
	if _, err := DecodePilotSchedule(f.raw, f.sha, mustRev4(t).Authority); err == nil {
		t.Fatal("a revision-4 authority decoded a revision-5 schedule")
	}
}

func TestV2ICProveIndependentPair(t *testing.T) {
	g := icGraph()
	for name, tc := range map[string]struct {
		a, b TargetFact
		ok   bool
	}{
		"disjoint":          {TargetFact{Service: "svc-001"}, TargetFact{Service: "svc-002"}, true},
		"caller of callee":  {TargetFact{Service: "svc-001"}, TargetFact{Service: "svc-003"}, false},
		"same service":      {TargetFact{Service: "svc-002"}, TargetFact{Service: "svc-002"}, false},
		"entry":             {TargetFact{Service: "svc-000"}, TargetFact{Service: "svc-004"}, false},
		"shared datastore":  {TargetFact{Service: "svc-003", Slot: "d0"}, TargetFact{Service: "svc-001"}, false},
		"unknown slot":      {TargetFact{Service: "svc-004", Slot: "q3"}, TargetFact{Service: "svc-001"}, false},
		"downstream callee": {TargetFact{Service: "svc-004"}, TargetFact{Service: "svc-003"}, true},
	} {
		_, err := ProveIndependentPair(g, tc.a, tc.b, []string{"svc-000"})
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func icPlan(t *testing.T, f compoundFixture) (PilotSlotPlan, SlotPlan) {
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

// The IC-1 plan runs E3 [A, B]; the exact claim verifies with one
// attestation per member, and a re-judged world whose pair is no longer
// independent is refused.
func TestV2ICPlanAndVerify(t *testing.T) {
	f := icFixture(t, "POD_CRASH_RESTART", podCrashMap(t))
	_, plan := icPlan(t, f)
	if plan.ScenarioID != ICHarnessScenario || !reflect.DeepEqual(plan.FaultIDs, []string{CompoundActuatorA, CompoundActuatorB}) ||
		plan.Context.ControlledFaultB == nil {
		t.Fatalf("run arguments %s %v", plan.ScenarioID, plan.FaultIDs)
	}
	j := &icJudge{famB: "POD_CRASH_RESTART"}
	att := &fakeAttestor{}
	if _, _, err := VerifyPilotEpisode(f.s, compoundClaim(f, plan), j, att); err != nil {
		t.Fatal(err)
	}
	if len(att.seen) != 2 {
		t.Fatalf("attestations %+v", att.seen)
	}
	claim := compoundClaim(f, plan)
	claim.ScenarioID = "E4"
	if _, _, err := VerifyPilotEpisode(f.s, claim, j, &fakeAttestor{}); err == nil {
		t.Fatal("an IC-1 claim ran as E4")
	}
	// Re-judged world: member A now calls member B's service.
	coupled := icGraph()
	sl := f.sched.Slots[1]
	coupled[sl.Fault.TargetService] = config.SlotGroundTruth{Calls: map[string]string{"c0": sl.FaultB.TargetService}}
	if _, _, err := VerifyPilotEpisode(f.s, compoundClaim(f, plan), &icJudge{famB: "POD_CRASH_RESTART", slots: coupled}, &fakeAttestor{}); err == nil {
		t.Fatal("a re-judged coupled pair was admitted")
	}
}

// X2: member B may carry an F-BAD-DEPLOY binding, under exactly the
// single-fault F06 checks; member A never; DC-1's member B (F-POD-CRASH)
// refuses one as a single F01 slot would.
func TestV2CompoundMemberBBadDeployBinding(t *testing.T) {
	f := icFixture(t, "BAD_DEPLOY", nfAdmBinding("BAD_DEPLOY"))
	p, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), 2, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	if p.FaultB == nil || p.FaultB.ActuatorID != episodeBadDeployID {
		t.Fatalf("member B %+v", p.FaultB)
	}
	ga := GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}}
	rung := map[string]int64{"bad_variant": 1, "restore_on_recover": 1}
	gb := GateAParameters{ReceiptSHA256: strings.Repeat("d", 64), Params: rung}
	if _, err := p.BindGateACompound(ga, gb); !errors.Is(err, ErrInvalidSelection) || !strings.Contains(err.Error(), "member B F-BAD-DEPLOY needs") {
		t.Fatalf("F06 member B without a binding: %v", err)
	}
	withA := ga
	withA.BadDeploy = nfBadDeploy()
	gbd := gb
	gbd.BadDeploy = nfBadDeploy()
	if _, err := p.BindGateACompound(withA, gbd); !errors.Is(err, ErrInvalidSelection) || !strings.Contains(err.Error(), "member A") {
		t.Fatalf("bad-deploy on member A: %v", err)
	}
	// The single-fault checks apply to member B: a wrong good image, a wrong
	// source revision and a non-approved variant are refused exactly as for
	// an F06 slot; with a valid binding the remaining check is the sealed
	// world allowance target (this fixture's fake world is not a real
	// bundle, so it is refused there -- the same rule a single F06 slot runs).
	for name, mut := range map[string]func(*EpisodeBadDeploy){
		"good image":      func(b *EpisodeBadDeploy) { b.GoodImage = "other@sha256:" + strings.Repeat("0", 64) },
		"source revision": func(b *EpisodeBadDeploy) { b.SourceRevision = strings.Repeat("9", 40) },
		"variant":         func(b *EpisodeBadDeploy) { b.Number = "2" },
		"world target":    func(*EpisodeBadDeploy) {},
	} {
		bd := nfBadDeploy()
		mut(bd)
		g := gb
		g.BadDeploy = bd
		if _, err := p.BindGateACompound(ga, g); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s: %v", name, err)
		}
		if err := p.CheckEpisodeTargetB(bd); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("pre-Gate-A %s: %v", name, err)
		}
	}
	// DC-1: a bad-deploy binding for member B F-POD-CRASH is refused.
	dc := newCompoundFixture(t)
	dp, err := BuildPilotSlotPlan(dc.s, dc.raw, dc.sha, layout(), 2, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dp.BindGateACompound(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 600}},
		GateAParameters{ReceiptSHA256: strings.Repeat("d", 64), Params: map[string]int64{"pod_count": 1}, BadDeploy: nfBadDeploy()}); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("DC-1 member B bad-deploy: %v", err)
	}
	// DC-1 without one is unchanged.
	compoundPlan(t, dc)
}
