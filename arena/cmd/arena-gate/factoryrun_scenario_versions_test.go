package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Release candidate v10 on the factory-run command line: exactly E3/v10 and
// E4/v11 select the new versions; bare IDs keep their built-in version; any
// other version suffix, the retired E4/v9 included, is refused before the
// resolver or any cluster call.

func TestFactoryScenarioTokenKnowsExactlyE3V10AndE4V11(t *testing.T) {
	for _, tc := range []struct {
		arg     string
		id      episodeharness.ID
		version int
		ok      bool
	}{
		{"E3/v10", episodeharness.E3, episodeharness.IndependentF01MemberVersion, true},
		{"E4/v11", episodeharness.E4, episodeharness.CausalChainVersion, true},
		{"E1", episodeharness.E1, 0, true}, {"E2", episodeharness.E2, 0, true}, {"E3", episodeharness.E3, 0, true},
		{"E4", episodeharness.E4, 0, true}, {"E5", episodeharness.E5, 0, true},
		{"E4/v9", "", 0, false}, {"E4/v10", "", 0, false}, {"E3/v11", "", 0, false}, {"E3/v9", "", 0, false},
		{"E4/v4", "", 0, false}, {"E3/v4", "", 0, false}, {"E3/v7", "", 0, false}, {"E4/v6", "", 0, false},
		{"E4/v8", "", 0, false}, {"E2/v10", "", 0, false}, {"E5/v11", "", 0, false}, {"E4/V11", "", 0, false},
		{"E3v10", "", 0, false}, {"E4/v11 ", "", 0, false}, {" E3/v10", "", 0, false}, {"E4/v011", "", 0, false}, {"", "", 0, false},
	} {
		id, version, ok := factoryScenarioToken(tc.arg)
		if ok != tc.ok || (ok && (id != tc.id || version != tc.version)) {
			t.Errorf("%q: id %s version %d ok %v", tc.arg, id, version, ok)
		}
	}
	if factoryE3MemberToken != "E3/v10" || factoryCausalChainToken != "E4/v11" {
		t.Fatalf("tokens %q %q", factoryE3MemberToken, factoryCausalChainToken)
	}
	if _, err := factoryVersioned(episodeharness.Scenario{}, episodeharness.RetiredCausalChainVersion); err == nil {
		t.Fatal("factoryVersioned built the retired v9")
	}
}

// Unknown versions are refused before anything is touched; Gate B (run)
// knows neither token.
func TestFactoryRunRefusesUnknownScenarioVersions(t *testing.T) {
	cfg := factoryWorldConfig()
	for _, tok := range []string{"E4/v9", "E4/v8", "E4/v4", "E2/v9", "E4/v6", "E4/v10", "E3/v11", "E3/v7", "E3/v9"} {
		d, k, called := factoryRunDeps(t, cfg, nil)
		code, out, errOut := invoke(t, d, "factory-run", tok, "ep-f-v10", "7", actuator.ActuatorRedisLatency, actuator.ActuatorPodCrash)
		if code == exitOK || out != "" || !strings.Contains(errOut, "unknown scenario or scenario version") {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", tok, code, out, errOut)
		}
		if *called || len(k.calls) != 0 {
			t.Fatalf("%s reached the resolver (%v) or kubectl %v", tok, *called, k.calls)
		}
	}
	for _, tok := range []string{"E4/v11", "E3/v10", "E4/v9"} {
		d, _, called := factoryRunDeps(t, cfg, nil)
		if code, _, _ := invoke(t, d, "run", tok, t.TempDir(), "ep-f-v10", "7", actuator.ActuatorRedisLatency, actuator.ActuatorPodCrash); code == exitOK || *called {
			t.Fatalf("Gate B accepted %s", tok)
		}
	}
}

// E4/v11 needs an F-POD-CRASH effect member, E3/v10 an F-POD-CRASH second
// member: any other binding is refused before any kubectl call.
func TestFactoryRunVersionedTokensRefuseANonF01Member(t *testing.T) {
	for _, tc := range []struct{ tok, a, b string }{
		{"E4/v11", actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency},
		{"E3/v10", actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency},
	} {
		d, k, _ := factoryRunDeps(t, factoryWorldConfig(), nil)
		code, out, errOut := invoke(t, d, "factory-run", tc.tok, "ep-f-v10", "7", tc.a, tc.b)
		if code == exitOK || out != "" || !strings.Contains(errOut, "scenario "+tc.tok) {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", tc.tok, code, out, errOut)
		}
		if len(k.calls) != 0 {
			t.Fatalf("%s: kubectl %v", tc.tok, k.calls)
		}
	}
}

// The versioned scenarios factory-run builds from the operator bindings:
// the exact versions, the v4 schedules, admitted by the FACTORY registry
// with no receipt, and bounded timelines (window + recovery grace +
// recovery observation) that the max-run check enforces; the v4 timelines
// are unchanged.
func TestFactoryRunVersionedScenariosAreAdmittedAndBounded(t *testing.T) {
	cfg := day5EpisodeConfig()
	faults := []string{actuator.ActuatorRedisLatency, actuator.ActuatorPodCrash}
	for _, tc := range []struct {
		id       episodeharness.ID
		version  int
		timeline time.Duration
		v4       time.Duration
	}{
		{episodeharness.E3, episodeharness.IndependentF01MemberVersion, 22*time.Minute + 3*time.Minute + time.Minute, 26 * time.Minute},
		{episodeharness.E4, episodeharness.CausalChainVersion, 22*time.Minute + 5*time.Minute + time.Minute, 26 * time.Minute},
	} {
		v4, err := buildScenario(tc.id, faults, cfg)
		if err != nil {
			t.Fatal(err)
		}
		v, err := factoryVersioned(v4, tc.version)
		if err != nil {
			t.Fatalf("%s v%d: %v", tc.id, tc.version, err)
		}
		if v.Version != tc.version || v.ID != tc.id || v4.Version != episodeharness.Version {
			t.Fatalf("v4 %s v%d, versioned %s v%d", v4.ID, v4.Version, v.ID, v.Version)
		}
		for i := range v4.Plan.Faults {
			if v4.Plan.Faults[i] != v.Plan.Faults[i] {
				t.Fatalf("%s schedules differ: %+v vs %+v", tc.id, v4.Plan.Faults, v.Plan.Faults)
			}
		}
		if got := factoryTimeline(v); got != tc.timeline {
			t.Fatalf("%s v%d timeline %s, want %s", tc.id, tc.version, got, tc.timeline)
		}
		if got := factoryTimeline(v4); got != tc.v4 {
			t.Fatalf("%s v4 timeline %s, want %s (unchanged)", tc.id, got, tc.v4)
		}
		reg, err := qualification.NewFactoryEpisodeRegistry(actuator.Env{})
		if err != nil {
			t.Fatal(err)
		}
		admitted, err := reg.AdmitPlan(v.Plan)
		if err != nil {
			t.Fatalf("%s v%d FACTORY admission: %v", tc.id, tc.version, err)
		}
		for _, f := range faults {
			res, _ := admitted.Actuator(f)
			if res.Gate() != fault.GateFactoryEpisode {
				t.Fatalf("%s gate %s", f, res.Gate())
			}
		}
		if same, _ := factoryVersioned(v4, 0); same.Plan.ID != v4.Plan.ID {
			t.Fatal("a bare token changed the scenario")
		}
	}
}

// versionedWorldConfig binds F-ERROR-RATE on svc-001 and F-POD-CRASH on
// svc-002 (E3/v10: two services) or on svc-001 (E4/v11: the effect on the
// cause's own service, which the E4 relation rule admits) in the factory
// world.
func versionedWorldConfig(effectService string) live.Config {
	cfg := factoryWorldConfig()
	cfg.Targets["workload-control/svc-001"] = live.Target{Kind: actuator.KindWorkloadControl, Scope: live.ScopeEpisode, Deployment: "svc-001", Container: "arena-node"}
	cfg.Episode.Faults[actuator.ActuatorErrorRate] = live.EpisodeFaultBinding{Ref: "workload-control/svc-001", Service: "svc-001",
		Params: map[string]int64{"error_ppm": 100000}}
	if effectService != "svc-002" {
		ref := "kubernetes/" + effectService
		cfg.Targets[provider.Ref(ref)] = live.Target{Kind: "kubernetes", Scope: live.ScopeEpisode, Deployment: effectService, Container: "arena-node"}
		b := cfg.Episode.Faults[actuator.ActuatorPodCrash]
		b.Ref, b.Service = provider.Ref(ref), effectService
		cfg.Episode.Faults[actuator.ActuatorPodCrash] = b
	}

	return cfg
}

// Requirement 4 (total timeline within the declared max-run), end to end:
// a declared maximum run one second short of the version's timeline plus
// cleanup is refused before any kubectl call; exactly that maximum is
// ADMITTED with the exact token on the ADMITTED line (and then stopped at
// the read-only cluster-identity check, so nothing is deployed).
func TestFactoryRunVersionedTokensRespectTheDeclaredMaxRun(t *testing.T) {
	for _, tc := range []struct {
		tok, effectService string
		bound              time.Duration
	}{
		{"E3/v10", "svc-002", 26*time.Minute + cleanupTimeout},
		{"E4/v11", "svc-001", 28*time.Minute + cleanupTimeout},
	} {
		t.Run(tc.tok, func(t *testing.T) {
			cfg := versionedWorldConfig(tc.effectService)
			short := fmt.Sprint(int(tc.bound/time.Second) - 1)
			d, k, _ := factoryRunDeps(t, cfg, map[string]string{EnvFactoryMaxRunSeconds: short})
			code, out, errOut := invoke(t, d, "factory-run", tc.tok, "ep-f-v10-max", "7", actuator.ActuatorErrorRate, actuator.ActuatorPodCrash)
			if code == exitOK || out != "" || !strings.Contains(errOut, "declared maximum run") || len(k.calls) != 0 {
				t.Fatalf("max run %s s: exit=%d stdout=%q stderr=%q kubectl %v", short, code, out, errOut, k.calls)
			}
			exact := fmt.Sprint(int(tc.bound / time.Second))
			d, k, _ = factoryRunDeps(t, cfg, map[string]string{EnvFactoryMaxRunSeconds: exact})
			k.uid = "5e5e0007-4f50-4617-8899-aabbccddeeff"
			code, out, errOut = invoke(t, d, "factory-run", tc.tok, "ep-f-v10-max", "7", actuator.ActuatorErrorRate, actuator.ActuatorPodCrash)
			if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") {
				t.Fatalf("max run %s s: exit=%d stdout=%q stderr=%q", exact, code, out, errOut)
			}
			if !strings.Contains(out, "factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED\tscenario="+tc.tok+"\t") ||
				!strings.Contains(out, "\tmax_run_s="+exact+"\n") {
				t.Fatalf("stdout %q", out)
			}
			if len(k.calls) != 1 {
				t.Fatalf("kubectl calls %v: only the read-only identity lookup is allowed", k.calls)
			}
		})
	}
}

// The dataset manifest mirrors the harness's E4 v11 constants and carries
// its deferral record; the dataset admission path copies it.
func TestRC10DatasetMirrorsTheHarness(t *testing.T) {
	if dataset.CausalChainScenarioVersion != episodeharness.CausalChainVersion ||
		dataset.RetiredCausalChainScenarioVersion != episodeharness.RetiredCausalChainVersion ||
		dataset.PostCauseOffsetNS != int64(episodeharness.CausalChainPostCauseOffset) ||
		dataset.RecoveryAnchorAfterCauseRemoval != episodeharness.RecoveryAnchorAfterCauseRemoval ||
		dataset.RecoveryDeferralCauseNotRemoved != episodeharness.CriterionCauseNotRemoved ||
		dataset.RecoveryAnchorEffectEnd != episodeharness.RecoveryAnchorEffectEnd {
		t.Fatal("the dataset's E4 v11 constants are not the harness's")
	}
	t0 := time.Unix(1_800_000_000, 0).UTC()
	r := episodeharness.PhaseReport{PolicyVersion: "p", PolicyDigest: "d", Faults: []episodeharness.FaultPhases{
		{FaultID: actuator.ActuatorErrorRate, AppliedAt: t0},
		{FaultID: actuator.ActuatorPodCrash, AppliedAt: t0, RecoveryDeferral: episodeharness.CriterionCauseNotRemoved},
	}}
	out := phaseManifest(r, episodeharness.DefaultPhasePolicy)
	if len(out.Faults) != 2 || out.Faults[1].RecoveryDeferral != dataset.RecoveryDeferralCauseNotRemoved || out.Faults[0].RecoveryDeferral != "" {
		t.Fatalf("faults %+v", out.Faults)
	}
}
