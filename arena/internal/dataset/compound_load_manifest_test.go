package dataset

import (
	"strings"
	"testing"
)

// COMPOUND-LP: the E4 causal chain under its world's load-profile plan
// (scenario_version 14) carries exactly the version-11 records and rules.

func TestLoadProfileCausalChainVersionIsTheHarnesss(t *testing.T) {
	if LoadProfileCausalChainScenarioVersion != 14 || !causalChainVersion(11) || !causalChainVersion(14) || causalChainVersion(13) ||
		causalChainVersion(RetiredCausalChainScenarioVersion) {
		t.Fatalf("version %d", LoadProfileCausalChainScenarioVersion)
	}
}

func v14(fs []FaultPhases) Manifest {
	m := v11(fs)
	m.ScenarioVersion = LoadProfileCausalChainScenarioVersion

	return m
}

func TestLoadProfileCausalChainKeepsTheV11Records(t *testing.T) {
	for name, fs := range map[string][]FaultPhases{"anchored": e4v11Faults(), "deferred": e4v11Deferred()} {
		if err := v14(fs).validateCausalChain(); err != nil {
			t.Errorf("v14 %s: %v", name, err)
		}
	}
	// The same post-cause bound: a read opening before cause removal + 20 s
	// is refused in a v14 manifest as in a v11 one.
	early := e4v11Faults()
	early[1].RecoveryAnchor = RecoveryAnchorEffectEnd
	early[1].Recovery.Start = early[0].ClearedAt
	if err := v14(early).validateCausalChain(); err == nil || !strings.Contains(err.Error(), "before the cause removal") {
		t.Fatalf("v14 early read: %v", err)
	}
	// The anchor stays bound to the E4 chain: an E3 v13 carrying it is refused.
	e3 := v14(e4v11Faults())
	e3.ScenarioShape, e3.ScenarioVersion = "E3", 13
	if err := e3.validateCausalChain(); err == nil {
		t.Fatal("an E3 v13 manifest carried AFTER_CAUSE_REMOVAL")
	}
}

func TestLoadProfileCausalChainRunsBehindTheGate(t *testing.T) {
	compound := func() *PreInjectionGate {
		return &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, RetryBound: 2, Record: gateRecord(ScreenVerdictAdmitted, 160.75, 2)}
	}
	if err := factoryManifest("E4", LoadProfileCausalChainScenarioVersion, compound()).Validate(); err != nil {
		t.Fatalf("gated E4 v14: %v", err)
	}
	g := compound()
	g.RetryBound, g.Record.RetryBound = 0, 0
	if err := factoryManifest("E4", LoadProfileCausalChainScenarioVersion, g).Validate(); err == nil || !strings.Contains(err.Error(), "retry bound") {
		t.Fatalf("E4 v14 without K: %v", err)
	}
	for _, v := range []int{13, 7} {
		if err := factoryManifest("E3", v, compound()).Validate(); err == nil || !strings.Contains(err.Error(), "pre_injection_gate") {
			t.Fatalf("gated E3 v%d: %v", v, err)
		}
	}
}
