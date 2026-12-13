package experimenttruth

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
)

var t0 = time.Date(2026, 10, 7, 10, 0, 0, 0, time.UTC)

func cfContext() factory.CampaignContext {
	return factory.CampaignContext{EpisodeMode: factory.EpisodeModeControlledFault, ControlledFault: &factory.ControlledFaultPlan{
		Family: "LATENCY_DEGRADATION", ActuatorID: "F-SERVICE-LATENCY", TargetService: "svc-011", ProviderKind: "workload_control",
		ProviderRef: "target/p000003", Params: map[string]int64{"latency_ms": 300}, ExpectedCondition: "SERVICE_LATENCY",
		SealedParametersSHA256: "aa"}}
}

func cfInput() Input {
	applied := t0.Add(200 * time.Second)

	return Input{CampaignID: "D7F4_CONTINUOUS_PRODUCTION_V1", Sequence: 3, EpisodeID: "ep-0123456789abcdef0123", Context: cfContext(),
		WindowStart: t0, WindowEnd: t0.Add(720 * time.Second), BaselineStart: t0.Add(-157 * time.Second), BaselineEnd: t0.Add(-37 * time.Second),
		TruthSeal: "sha256:t", ScenarioDigest: "sha256:s", ScientificManifestSHA256: "m",
		Fault: &FaultRun{RecoveryMode: "TARGET_NATIVE_TTL", InjectStartedAt: applied.Add(-time.Second), AppliedAt: applied, ActuationConfirmedAt: applied.Add(time.Second),
			ActuationApplied: true, EffectEnd: applied.Add(240 * time.Second), EffectRecordedAt: applied.Add(240 * time.Second),
			RecoveryRequestedAt: applied.Add(241 * time.Second), RemovedAt: applied.Add(240 * time.Second), RecoveryEnd: applied.Add(290 * time.Second),
			RecoveryOutcome: "RECOVERED", Outcome: "RECOVERED", PlannedOffset: 180 * time.Second, OnsetShift: 20 * time.Second, TTL: 240 * time.Second}}
}

func TestControlledFaultRecordCarriesEveryRequiredTruth(t *testing.T) {
	r, err := Build(cfInput())
	if err != nil {
		t.Fatal(err)
	}
	if r.EpisodeMode != factory.EpisodeModeControlledFault || r.FaultFamily == "" || r.FaultTarget == nil || r.FaultConfig == nil ||
		r.InjectionTime == nil || r.ExpectedExperimentalCondition == "" || r.RecoveryStart == nil || r.RecoveryComplete == nil {
		t.Fatalf("missing truth: %+v", r)
	}
	if r.BrainRemediationUnderTest != "NO" || r.HarnessRecoveryRole != "EXPERIMENT_RESTORATION" {
		t.Fatal("restoration semantics")
	}
	if r.FaultConfig.ScheduledOffsetNS != int64(200*time.Second) {
		t.Fatal("scheduled offset")
	}
	stages := map[string]bool{}
	for _, e := range r.Lifecycle {
		stages[e.Stage] = true
	}
	for _, s := range []string{StageWorldReady, StageBaselineStart, StageBaselineCaptured, StageInjectionStart, StageInjectionConfirmed, StageObservationStart,
		StageObservationComplete, StageEvaluatorTruthRecorded, StageHarnessRecoveryStart, StageHarnessRecoveryComplete} {
		if !stages[s] {
			t.Errorf("lifecycle lacks %s", s)
		}
	}
	// A recovery that was not verified is never reported complete.
	in := cfInput()
	in.Fault.RecoveryOutcome = "RECOVERY_NOT_OBSERVED"
	r2, err := Build(in)
	if err != nil || r2.RecoveryComplete != nil {
		t.Fatalf("unverified recovery reported complete: %v", err)
	}
}

func TestHealthyRecordCarriesNoFaultTruth(t *testing.T) {
	in := cfInput()
	in.Context = factory.CampaignContext{EpisodeMode: factory.EpisodeModeHealthy}
	in.Fault = nil
	r, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := Encode(r)
	back, err := Decode(raw)
	if err != nil || back.FaultTarget != nil || back.InjectionTime != nil {
		t.Fatalf("healthy record %+v %v", back, err)
	}
	in.Fault = cfInput().Fault
	if _, err := Build(in); !errors.Is(err, ErrInvalid) {
		t.Fatal("healthy run with a fault accepted")
	}
}

func TestRecordValidationFailsClosed(t *testing.T) {
	good, _ := Build(cfInput())
	for name, mut := range map[string]func(r *Record){
		"remediation under test": func(r *Record) { r.BrainRemediationUnderTest = "YES" },
		"other role":             func(r *Record) { r.HarnessRecoveryRole = "AUTONOMOUS_ROLLBACK" },
		"recovery before inject": func(r *Record) { x := r.InjectionTime.Add(-time.Minute); r.RecoveryStart = &x },
		"injection after window": func(r *Record) { x := r.WindowEnd.Add(time.Second); r.InjectionTime = &x },
		"healthy with target":    func(r *Record) { r.EpisodeMode = factory.EpisodeModeHealthy },
		"unknown mode":           func(r *Record) { r.EpisodeMode = "FAULTED" },
		"no config":              func(r *Record) { r.FaultConfig = nil },
		"offset inconsistent":    func(r *Record) { c := *r.FaultConfig; c.OnsetShiftNS++; r.FaultConfig = &c },
	} {
		r := good
		mut(&r)
		if err := r.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func TestWriteOnceReadOnly(t *testing.T) {
	root := t.TempDir()
	r, _ := Build(cfInput())
	p, err := Write(root, r)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(p)
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("mode %v", info.Mode())
	}
	if _, err := Write(root, r); err != nil {
		t.Fatalf("identical rewrite: %v", err)
	}
	r2 := r
	r2.FaultOutcome = "OTHER"
	if _, err := Write(root, r2); !errors.Is(err, ErrCollision) {
		t.Fatalf("different rewrite: %v", err)
	}
	back, _, err := Read(root, r.EpisodeID)
	if err != nil || back.Sequence != 3 {
		t.Fatal(err)
	}
}

// Compound slots: member B's truth is recorded beside member A's, only when
// the context carries controlled_fault_b; a single-fault record is unchanged.
func TestC14CompoundMemberBTruth(t *testing.T) {
	in := cfInput()
	applied := in.Fault.AppliedAt.Add(120 * time.Second)
	in.Context.ControlledFaultB = &factory.ControlledFaultPlan{Family: "POD_CRASH_RESTART", ActuatorID: "F-POD-CRASH", TargetService: "svc-013",
		ProviderKind: "kubernetes", ProviderRef: "target/p000003-b", Params: map[string]int64{"pod_count": 1}, ExpectedCondition: "POD_CRASH_RESTART",
		SealedParametersSHA256: "bb"}
	in.FaultB = &FaultRun{RecoveryMode: "CONTROLLER_RECONCILE", AppliedAt: applied, ActuationApplied: true, RemovedAt: applied.Add(2 * time.Second),
		EffectEnd: applied.Add(75 * time.Second), RecoveryRequestedAt: applied.Add(75 * time.Second), RecoveryEnd: applied.Add(140 * time.Second),
		RecoveryOutcome: "RECOVERED", Outcome: "APPLIED/OBSERVED/RECOVERED", PlannedOffset: 240 * time.Second, OnsetShift: 60 * time.Second, TTL: 240 * time.Second}
	r, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b := r.CompoundMemberB
	if b == nil || b.FaultFamily != "POD_CRASH_RESTART" || b.InjectionTime == nil || b.RecoveryComplete == nil || b.EffectEnd == nil ||
		b.FaultConfig.ScheduledOffsetNS != int64(300*time.Second) || r.FaultFamily != "LATENCY_DEGRADATION" {
		t.Fatalf("member B %+v", b)
	}
	if _, err := Encode(r); err != nil {
		t.Fatal(err)
	}
	if single, _ := Build(cfInput()); single.CompoundMemberB != nil {
		t.Fatal("single record carries member B")
	}
	for name, mut := range map[string]func(*Input){
		"report without plan": func(x *Input) { x.Context.ControlledFaultB = nil },
		"plan without report": func(x *Input) { x.FaultB = nil },
		"B before A":          func(x *Input) { x.FaultB.AppliedAt = x.Fault.AppliedAt.Add(-time.Second) },
		"same actuator":       func(x *Input) { x.Context.ControlledFaultB.ActuatorID = "F-SERVICE-LATENCY" },
		"same receipt":        func(x *Input) { x.Context.ControlledFaultB.SealedParametersSHA256 = "aa" },
	} {
		x := in
		cb := *in.Context.ControlledFaultB
		x.Context.ControlledFaultB = &cb
		fb := *in.FaultB
		x.FaultB = &fb
		mut(&x)
		if _, err := Build(x); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
