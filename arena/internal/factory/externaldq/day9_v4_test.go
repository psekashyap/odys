package externaldq

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Day 9 LW-2: dq_v4 (tools/data-quality/v4), judged here on REAL tool outputs
// produced with exactly the scenario-bound Plan argv on real sealed Day 8
// episode content in the Day 9 stage layout (testdata/PROVENANCE.txt). A
// positive here proves that the Day 9 layout and command form are judged by
// the real admission path; it is not live Day 9 scientific validity.

var v4Tools = "../../../../tools/data-quality/v4"

const (
	sealD9Healthy = "d65379452ff27efc1a11dd3e8ef4ae4975a1989876a4497b01494251d0311160"
	sealD9Fault   = "2585152eee0111c6e7f77fc134f0f21f5016558962e0b15df9e36bc2475f1584"
)

// adoptedV4ForTest is the measured v4 generation with its status flipped, so the tests
// can show what Evaluate would decide once a human adopts it. It is never
// returned by the package.
func adoptedV4ForTest() Authority {
	a := measured(AuthorityV4Proposed())
	a.Status = StatusAuthoritative

	return a
}

func expectD9Healthy() Expectation {
	x := expectS1H0(sealD9Healthy)
	x.Scenario = "E1"

	return x
}

func expectD9Fault() Expectation {
	return Expectation{EpisodeID: "d8c2-c050cab5d7ae", WorldBundleSHA256: worldS1, SourceRevision: source, GateSHA256: gate,
		ImageDigest: image, ClusterUID: cluster, StageSealSHA256: sealD9Fault, Scenario: "E2"}
}

func TestV4ToolsAreMeasuredNotPinned(t *testing.T) {
	if a := AuthorityV4Proposed(); a.Tools != nil || a.Validate() == nil {
		t.Fatalf("the constructor pins tool hashes: %+v", a.Tools)
	}
	a := measured(AuthorityV4Proposed())
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	if !a.ScenarioBound || a.Status != StatusProposed {
		t.Fatalf("v4 must be scenario-bound and PROPOSED: %+v", a)
	}
	for tool, name := range a.FileNames {
		b, err := os.ReadFile(filepath.Join(v4Tools, name))
		if err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		if got := hex.EncodeToString(s[:]); got != a.Tools[tool] {
			t.Errorf("%s: file sha256 %s, measured %s", name, got, a.Tools[tool])
		}
	}
	// v3 is unchanged by LW-2.
	if v3 := measured(AuthorityV3Proposed()); v3.ScenarioBound {
		t.Fatalf("v3 authority changed: %+v", v3)
	}
}

// The Day 9 healthy slot (`run E1`) and fault slot (`run E2 F-...`) in the
// Day 9 stage layout: ELIGIBLE under adopted v4, never under the PROPOSED
// pins (X02 AUTHORITY_NOT_ADOPTED with the external verdict recorded).
func TestV4D9HealthyAndFaultAreEpisodeVerdicts(t *testing.T) {
	for name, c := range map[string]struct {
		dir string
		x   Expectation
	}{"healthy E1": {"v4-D9-S1-H0-healthy-E1", expectD9Healthy()}, "fault E2": {"v4-D9-S1-E1-fault-E2", expectD9Fault()}} {
		t.Run(name, func(t *testing.T) {
			dq, el := stage(t, c.dir)
			v := Evaluate(input(measured(AuthorityV4Proposed()), v4Tools, dq, el, c.x, InternalTrainable))
			want(t, v, false, RuleX02, "AUTHORITY_NOT_ADOPTED")
			if v.ExternalVerdict != ExternalEligible || len(v.Reasons) != 1 {
				t.Fatalf("v4 comparison verdict %+v", v)
			}
			want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, c.x, InternalTrainable)), true, RuleNone)
		})
	}
}

// LW-2 reproduced at the controller: the v3 tools on the same Day 9 healthy
// stage give INELIGIBLE (EP_KIND), so v3 can never admit a Day 9 healthy slot.
func TestV3RefusesTheD9HealthySlot(t *testing.T) {
	dq, el := stage(t, "v3-D9-S1-H0-healthy-E1")
	v := Evaluate(input(adoptedForTest(), v3Tools, dq, el, expectS1H0(sealD9Healthy), InternalTrainable))
	if v.Eligible || v.ExternalVerdict != ExternalIneligible {
		t.Fatalf("v3 on the D9 healthy stage %+v", v)
	}
}

// The verdict is bound to the slot's contract scenario: another scenario,
// a missing one, or a record without the evaluated binding is X01.
func TestV4VerdictIsBoundToTheContractScenario(t *testing.T) {
	dq, el := stage(t, "v4-D9-S1-H0-healthy-E1")
	x := expectD9Healthy()
	x.Scenario = "E2"
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, x, InternalTrainable)), false, RuleX01, "IDENTITY_MISMATCH")
	x.Scenario = ""
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, x, InternalTrainable)), false, RuleX01, "EXPECTATION_MISSING")

	// A forger who drops the scenario requirement (and re-binds both files)
	// still gets X01: absent is never a pass.
	dq, el = stage(t, "v4-D9-S1-H0-healthy-E1")
	mutateJSON(t, dq, func(m map[string]any) { delete(m["requirements"].(map[string]any), "ID_SCENARIO") })
	rebind(t, dq, el)
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, expectD9Healthy(), InternalTrainable)), false, RuleX01, "SCENARIO_NOT_VERIFIED")

	// Or who rewrites the recorded scenario consistently in both files.
	dq, el = stage(t, "v4-D9-S1-H0-healthy-E1")
	mutateJSON(t, dq, func(m map[string]any) { m["identities"].(map[string]any)["expected_scenario"] = "E2" })
	mutateJSON(t, el, func(m map[string]any) {
		m["identities"].(map[string]any)["expected_scenario"] = "E2"
		m["expected_identity"].(map[string]any)["scenario"] = "E2"
	})
	rebind(t, dq, el)
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, expectD9Healthy(), InternalTrainable)), false, RuleX01, "IDENTITY_MISMATCH")
}

// The generations do not mix: v4 outputs under v3 pins and v3 outputs under
// v4 pins are X02.
func TestV4GenerationsDoNotMix(t *testing.T) {
	dq, el := stage(t, "v4-D9-S1-H0-healthy-E1")
	want(t, Evaluate(input(adoptedForTest(), v3Tools, dq, el, expectS1H0(sealD9Healthy), InternalTrainable)), false, RuleX02, "DQ_SCHEMA", "ELIGIBILITY_SCHEMA")
	dq, el = stage(t, "v3-S1-H0-healthy")
	x := expectS1H0(sealS1H0)
	x.Scenario = "S-HEALTHY"
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, x, InternalTrainable)), false, RuleX02, "DQ_SCHEMA", "ELIGIBILITY_SCHEMA")
}

// The fault slot's verdict is bound to its actuator as before.
func TestV4FaultVerdictIsForThisSlot(t *testing.T) {
	dq, el := stage(t, "v4-D9-S1-E1-fault-E2")
	x := expectD9Fault()
	x.EpisodeID = "d8c2-000000000000"
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, x, InternalTrainable)), false, RuleX01, "IDENTITY_MISMATCH")
	x = expectD9Fault()
	x.StageSealSHA256 = sealD9Healthy
	want(t, Evaluate(input(adoptedV4ForTest(), v4Tools, dq, el, x, InternalTrainable)), false, RuleX01, "IDENTITY_MISMATCH")
}

// Plan under a scenario-bound authority: both argvs carry the scenario in
// the order the v4 eligibility tool passes it to the validator, and an arm
// kind without a scenario is refused before anything runs.
func TestPlanV4BindsTheScenario(t *testing.T) {
	inv := invocation(t)
	inv.Authority, inv.Kind, inv.ExpectActuator = measured(AuthorityV4Proposed()), "fault", "F-SERVICE-LATENCY"
	inv.Expect.Scenario = "E2"
	o, err := Plan(inv)
	if err != nil {
		t.Fatal(err)
	}
	wantDQ := []string{"/usr/bin/python3", "-I", "-B", "/tools/stage_evidence_dq_v4.py", inv.StageDir, "fault", "--seal-file", inv.SealFile,
		"--expect-source", source, "--expect-gate-sha", gate, "--expect-image", image, "--expect-cluster-uid", cluster,
		"--expect-actuator", "F-SERVICE-LATENCY", "--expect-scenario", "E2", "--out", o.DQOutputPath}
	if !reflect.DeepEqual(o.DQArgv, wantDQ) {
		t.Fatalf("dq argv %v", o.DQArgv)
	}
	if v, _ := argAfter(o.EligibilityArgv, "--expect-scenario"); v != "E2" {
		t.Fatalf("eligibility argv %v", o.EligibilityArgv)
	}
	for _, kind := range []string{"healthy", "fault"} {
		inv.Kind, inv.Expect.Scenario = kind, ""
		if _, err := Plan(inv); err == nil {
			t.Fatalf("%s without a contract scenario accepted", kind)
		}
	}
	// The v3 argv is unchanged (no scenario flag).
	inv.Authority, inv.Expect.Scenario = measured(AuthorityV3Proposed()), "E2"
	o, _ = Plan(inv)
	if _, ok := argAfter(o.DQArgv, "--expect-scenario"); ok {
		t.Fatalf("v3 argv gained a scenario: %v", o.DQArgv)
	}
}
