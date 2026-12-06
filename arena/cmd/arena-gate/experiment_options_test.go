package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func v2GateScenario(t *testing.T) episodeharness.Scenario {
	t.Helper()
	sc, err := episodeharness.NewE2(episodeharness.FaultChoice{FaultID: actuator.ActuatorServiceLatency, Target: evaluator.FaultTarget{
		Service: "svc-003", ProviderKind: actuator.KindWorkloadControl, ProviderRef: provider.Ref("target/f-service-latency"),
	}, Params: map[string]int64{"latency_ms": 300}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	if sc, err = sc.WithFactoryLoadTraffic(plan); err != nil {
		t.Fatal(err)
	}

	return sc
}

func writeOptions(t *testing.T, o episodeharness.ExperimentOptions) (string, string) {
	t.Helper()
	raw, _ := json.Marshal(o)
	p := filepath.Join(t.TempDir(), "options.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)

	return p, hex.EncodeToString(sum[:])
}

func TestV2ExperimentOptionsGate(t *testing.T) {
	// B1: the V2 context derives the front door from the episode world, so
	// the gate runs on a real generated world and the built-in E2.
	_, _, target := v2World(t, nil)
	sc := v2E2Builtin(t, target)
	load := []worldgen.TargetedStream{{Service: target, MilliRPS: 100}}
	o := episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchema, TargetedLoad: load,
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}},
			OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}}
	path, sum := writeOptions(t, o)
	world := func(ov *worldgen.WorldOverrides) live.Config {
		cfg, _, _ := v2World(t, ov)

		return cfg
	}
	withLoad := world(&worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema, TargetedLoad: load})
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}

		return func(k string) string { return m[k] }
	}
	// Unset: the scenario is unchanged.
	if got, d, err := applyExperimentOptions(sc, world(nil), false, env()); err != nil || d != "" || got.Plan.ID != sc.Plan.ID {
		t.Fatalf("unset: %v", err)
	}
	pin := ovPin(t, withLoad)
	got, d, err := applyExperimentOptions(sc, withLoad, false, env(EnvV2ExperimentOptions, path, EnvV2ExperimentOptionsSHA256, sum, EnvV2WorldOverridesSHA256, pin))
	if err != nil || d != sum || got.Version != episodeharness.ExperimentVersion {
		t.Fatalf("sealed options: %v", err)
	}
	for name, tc := range map[string]struct {
		cfg        live.Config
		production bool
		getenv     func(string) string
		want       string
	}{
		"digest":             {withLoad, false, env(EnvV2ExperimentOptions, path, EnvV2ExperimentOptionsSHA256, strings.Repeat("0", 64), EnvV2WorldOverridesSHA256, pin), "sha256"},
		"sha without path":   {withLoad, false, env(EnvV2ExperimentOptionsSHA256, sum), "without"},
		"production slot":    {withLoad, true, env(EnvV2ExperimentOptions, path, EnvV2ExperimentOptionsSHA256, sum, EnvV2WorldOverridesSHA256, pin), "production"},
		"unpinned overrides": {withLoad, false, env(EnvV2ExperimentOptions, path, EnvV2ExperimentOptionsSHA256, sum), "pin"},
		"world load differs": {world(nil), false, env(EnvV2ExperimentOptions, path, EnvV2ExperimentOptionsSHA256, sum), "targeted load"},
		"unrecorded load":    {withLoad, false, env(), "no experiment options"},
		"replicated target":  {world(&worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema, Replicas: []worldgen.ReplicaOverride{{Service: target, Replicas: 2}}}), false, env(), "replicas"},
	} {
		if _, _, err := applyExperimentOptions(sc, tc.cfg, tc.production, tc.getenv); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
