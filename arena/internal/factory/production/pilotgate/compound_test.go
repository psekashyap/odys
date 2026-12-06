package pilotgate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate/pilotgatetest"
	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// C14-COMPOUND: a compound slot is admitted with one receipt envelope per
// member (ARENA_D9_SLOT_GATE_A_RECEIPT for A, _B for B), each pinned by its
// own context plan, each returned as its own pending observed-cluster
// admission.

const podCrashBinding = `{"actuator_id": "F-POD-CRASH", "effect_receipt": {"affected_signal": "crashed_path_ops", "min_affected_fraction": 0.01, "min_affected_ops": 2}, "expected_experimental_condition": "POD_CRASH_RESTART", "family": "POD_CRASH_RESTART", "ladder": [{"pod_count": 1}], "operation": "kubernetes.pod_crash", "provider_kind": "kubernetes", "target_rule": "SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA", "wave": 1}`

func rev4Sealed(t *testing.T) production.PilotSealed {
	t.Helper()
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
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
	c := production.CompoundContract{Schema: production.CompoundContractSchema, Release: production.CompoundRelease, ScenarioID: production.CompoundScenarioID,
		HarnessScenario: production.CompoundHarnessScenario, ScenarioVersion: dc1.ScenarioVersion, Relationship: production.CompoundRelationship,
		Members: production.DC1Members(), TopologyRule: dc1.TopologyRule, MinTargetRPS: production.CompoundMinTargetRPS,
		Schedule: production.DC1Schedule(), DrainRule: dc1.DrainRule, F01MemberRule: dc1.MemberRule,
		QuiescenceContract: production.CompoundQuiescenceSchema, QuiescenceRecordSHA256: strings.Repeat("e", 64)}
	m["compound"] = c
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	s, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// dc1Judge is judge plus a DOWN1 graph (svc-001 -> svc-004) and DC-1 facts.
type dc1Judge struct{ judge }

func (j dc1Judge) Judge(regime string, seed int64, profile, episodeID string) (production.Judgment, error) {
	out, err := j.judge.Judge(regime, seed, profile, episodeID)
	out.Targets = []production.TargetFact{
		{Family: "LATENCY_DEGRADATION", Service: "svc-001", ExpectedRPS: 5, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 10},
		{Family: "POD_CRASH_RESTART", Service: "svc-004", ExpectedRPS: 2, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 10},
	}
	out.Slots = map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-001"}},
		"svc-001": {Calls: map[string]string{"c0": "svc-004"}},
		"svc-004": {},
	}
	out.EntryServices = []string{"svc-000"}
	out.RequiredCalls = map[string]map[string]bool{"svc-000": {"c0": true}, "svc-001": {"c0": true}}

	return out, err
}

type compoundCase struct {
	in       Input
	envA     []byte
	envB     []byte
	qrA, qrB []byte
	pathA    string
	pathB    string
}

func newCompoundCase(t *testing.T) compoundCase {
	t.Helper()
	s := rev4Sealed(t)
	sched, err := production.DerivePilot(production.PilotDeriveInput{Sealed: s, Runtime: testRuntime, Epoch: 1, Judge: dc1Judge{}})
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	spath := filepath.Join(dir, "SCHEDULE.json")
	if err := os.WriteFile(spath, raw, 0o444); err != nil {
		t.Fatal(err)
	}
	sl := sched.Slots[1]
	if !sl.IsCompound() || sl.FaultB == nil {
		t.Fatalf("compound slot %+v", sl)
	}
	envelope := func(f *production.SlotFault, params map[string]int64, name string) ([]byte, []byte, string) {
		b := slotadmission.Binding{BuildSHA256: testBuild.ExecutableSHA256, GoVersion: testBuild.GoVersion, Revision: testBuild.VCSRevision,
			KubeContext: "kind-arena-day6", ClusterUID: testUID, WorldBundleSHA256: sl.WorldBundleSHA256, ActuatorID: f.ActuatorID, Family: f.Family,
			Target: slotadmission.Target{Kind: f.ProviderKind, Service: f.TargetService, Slot: f.TargetSlot}, Params: params}
		env, qr, err := pilotgatetest.Envelope(b, time.Date(2026, 10, 15, 11, 50, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, env, 0o444); err != nil {
			t.Fatal(err)
		}

		return env, qr, p
	}
	pa, pb := map[string]int64{"latency_ms": 600}, map[string]int64{"pod_count": 1}
	envA, qrA, pathA := envelope(sl.Fault, pa, "gate-a-receipt-envelope.json")
	envB, qrB, pathB := envelope(sl.FaultB, pb, "gate-a-b-receipt-envelope.json")
	a := s.Authority
	seq := sl.Sequence
	h := func(b []byte) string { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }
	plan := func(f *production.SlotFault, params map[string]int64, receipt string) *factory.ControlledFaultPlan {
		return &factory.ControlledFaultPlan{Family: f.Family, ActuatorID: f.ActuatorID, TargetService: f.TargetService, TargetSlot: f.TargetSlot,
			ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef, Params: params, ExpectedCondition: f.ExpectedCondition, SealedParametersSHA256: receipt}
	}
	ctx := factory.CampaignContext{Schema: factory.CampaignContextSchemaV2, Program: a.Program, CampaignOrigin: a.CampaignID, CampaignGeneration: &seq,
		SelectionMode: factory.SelectionCampaignSampling, QualificationMode: factory.QualificationNone, CampaignAuthoritySHA256: s.SHA256,
		RuntimeCohortID: a.Cohort.ID, EpisodeMode: factory.EpisodeModeControlledFault,
		ProductionSelection: &factory.ProductionSelectionRef{SchedulePath: spath, ScheduleSHA256: sha, Sequence: seq},
		ControlledFault:     plan(sl.Fault, pa, h(envA)), ControlledFaultB: plan(sl.FaultB, pb, h(envB))}
	claim := production.EpisodeClaim{EpisodeID: sl.EpisodeID, RunSeed: sl.Seed,
		World:         production.EpisodeSpec(a.JudgeAuthority(), sched.Runtime, sl.Regime, sl.Seed, sl.LoadProfile, sl.EpisodeID),
		BuildRevision: sched.Runtime.GeneratorSHA, ScenarioID: "E4", FaultIDs: []string{sl.Fault.ActuatorID, sl.FaultB.ActuatorID},
		FaultService: sl.Fault.TargetService, FaultSlot: sl.Fault.TargetSlot, FaultRef: sl.Fault.ProviderRef, FaultKind: sl.Fault.ProviderKind, FaultParams: pa,
		FaultB: &production.ClaimFault{Service: sl.FaultB.TargetService, Slot: sl.FaultB.TargetSlot, Ref: sl.FaultB.ProviderRef, Kind: sl.FaultB.ProviderKind, Params: pb}}
	env := map[string]string{EnvSlotGateAReceipt: pathA, EnvSlotGateAReceiptB: pathB, EnvClusterUID: testUID}
	in := Input{Context: ctx, Claim: claim, Build: testBuild, KubeContext: "kind-arena-day6", Getenv: func(k string) string { return env[k] },
		Now: func() time.Time { return time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC) }, Judge: dc1Judge{}, Sealed: &s}

	return compoundCase{in: in, envA: envA, envB: envB, qrA: qrA, qrB: qrB, pathA: pathA, pathB: pathB}
}

func TestC14CompoundSlotAdmitsOneReceiptPerMember(t *testing.T) {
	c := newCompoundCase(t)
	adm, reason, err := VerifyAdmission(c.in)
	if err != nil {
		t.Fatalf("compound claim: %s %v", reason, err)
	}
	if adm.Pending == nil || adm.PendingB == nil || adm.Pending.ActuatorID() != production.CompoundActuatorA || adm.PendingB.ActuatorID() != production.CompoundActuatorB {
		t.Fatalf("pendings %+v / %+v", adm.Pending, adm.PendingB)
	}
	observed := qualification.EnvironmentIdentity{KubeContext: "kind-arena-day6", ClusterUID: testUID}
	if v, reason, err := adm.Pending.AdmitObserved(observed, testBuild, c.qrA, nil); err != nil || !v.Admitted() {
		t.Fatalf("member A: %s %v", reason, err)
	}
	if v, reason, err := adm.PendingB.AdmitObserved(observed, testBuild, c.qrB, nil); err != nil || !v.Admitted() {
		t.Fatalf("member B: %s %v", reason, err)
	}
	// A receipt-store file swapped across members is refused.
	if _, reason, err := adm.PendingB.AdmitObserved(observed, testBuild, c.qrA, nil); err == nil || reason != RefuseReceiptStoreMismatch {
		t.Fatalf("B admitted against A's store receipt: %s %v", reason, err)
	}
}

func TestC14CompoundSlotRefusals(t *testing.T) {
	cases := map[string]func(c *compoundCase){
		"no B envelope": func(c *compoundCase) {
			env := map[string]string{EnvSlotGateAReceipt: c.pathA, EnvClusterUID: testUID}
			c.in.Getenv = func(k string) string { return env[k] }
		},
		"one envelope for both": func(c *compoundCase) {
			env := map[string]string{EnvSlotGateAReceipt: c.pathA, EnvSlotGateAReceiptB: c.pathA, EnvClusterUID: testUID}
			c.in.Getenv = func(k string) string { return env[k] }
		},
		"envelopes swapped": func(c *compoundCase) {
			env := map[string]string{EnvSlotGateAReceipt: c.pathB, EnvSlotGateAReceiptB: c.pathA, EnvClusterUID: testUID}
			c.in.Getenv = func(k string) string { return env[k] }
		},
		"B pinned to A's envelope": func(c *compoundCase) {
			c.in.Context.ControlledFaultB.SealedParametersSHA256 = c.in.Context.ControlledFault.SealedParametersSHA256
		},
		"cluster undeclared": func(c *compoundCase) {
			env := map[string]string{EnvSlotGateAReceipt: c.pathA, EnvSlotGateAReceiptB: c.pathB}
			c.in.Getenv = func(k string) string { return env[k] }
		},
		"no context B": func(c *compoundCase) { c.in.Context.ControlledFaultB = nil },
	}
	for name, mut := range cases {
		c := newCompoundCase(t)
		mut(&c)
		if _, reason, err := VerifyAdmission(c.in); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			t.Logf("%s: %s", name, reason)
		}
	}
	// A single-fault slot refuses the member-B envelope variable.
	f := newFixture(t, nil)
	fi := f.first(factory.EpisodeModeControlledFault)
	in := f.input(t, fi, map[string]string{EnvSlotGateAReceipt: "/x", EnvSlotGateAReceiptB: "/y", EnvClusterUID: testUID})
	if _, reason, err := VerifyAdmission(in); err == nil || reason != production.RefuseCompoundMismatch {
		t.Errorf("single slot with B envelope: %s %v", reason, err)
	}
}
