package externaldq

import (
	"strings"
	"testing"
)

// C14-COMPOUND: member B is passed as a second --expect-actuator only under
// a MultiActuator (v4c) authority; under every existing generation the argv
// is byte-for-byte the single-actuator one (DQ-1).
func TestC14MemberBActuatorOnlyUnderAMultiActuatorAuthority(t *testing.T) {
	inv := Invocation{Python: "/usr/bin/python3", ToolDir: "/tools", Authority: measured(AuthorityV4Proposed()), Stage: "P000002", StageDir: "/stage/P000002",
		Kind: "fault", SealFile: "/dq/STAGE-SEAL.sha256", ExpectActuator: "F-SERVICE-LATENCY", OutDir: "/dq/out",
		Expect: Expectation{EpisodeID: "ep-x", WorldBundleSHA256: strings.Repeat("a", 64), SourceRevision: strings.Repeat("b", 40), GateSHA256: strings.Repeat("c", 64),
			ImageDigest: "sha256:" + strings.Repeat("d", 64), ClusterUID: "u", StageSealSHA256: strings.Repeat("e", 64), Scenario: "E4"}}
	single, err := Plan(inv)
	if err != nil {
		t.Fatal(err)
	}
	inv.ExpectActuatorB = "F-POD-CRASH"
	v4, _ := Plan(inv)
	if strings.Join(v4.DQArgv, " ") != strings.Join(single.DQArgv, " ") || strings.Count(strings.Join(v4.DQArgv, " "), "--expect-actuator") != 1 {
		t.Fatalf("v4 argv changed: %v", v4.DQArgv)
	}
	inv.Authority.MultiActuator = true
	v4c, _ := Plan(inv)
	got := strings.Join(v4c.DQArgv, " ")
	if !strings.Contains(got, "--expect-actuator F-SERVICE-LATENCY --expect-actuator F-POD-CRASH") || !strings.HasSuffix(got, "--out /dq/out/dq.json") ||
		!strings.Contains(strings.Join(v4c.EligibilityArgv, " "), "--expect-actuator F-SERVICE-LATENCY --expect-actuator F-POD-CRASH") {
		t.Fatalf("v4c argv %v / %v", v4c.DQArgv, v4c.EligibilityArgv)
	}
}
