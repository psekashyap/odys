package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/liveenv"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// B1 (Factory V2 gen-b): v8 options in the V2 (non-factory) context.

// v2World is a complete V2 episode configuration whose world drives a
// load-profile plan at or below the guard's front-door ceiling, with the
// generated world and one non-front-door, non-consumer service of it.
func v2World(t *testing.T, ov *worldgen.WorldOverrides) (live.Config, worldgen.WorldSpec, string) {
	t.Helper()
	cfg := day5EpisodeConfig()
	cfg.Episode.World.LoadProfile = string(worldgen.LoadProfileHealthyLow)
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	consumers := map[string]bool{}
	for _, q := range bundle.World.Queues {
		consumers[q.Consumer] = true
	}
	target := ""
	for _, s := range bundle.World.Services {
		if s.Name != "svc-000" && !consumers[s.Name] {
			target = s.Name

			break
		}
	}
	if target == "" {
		t.Fatal("no targetable service in the fixture world")
	}
	cfg.Episode.World.WorldOverrides = ov

	return cfg, bundle.World, target
}

func v2E2Builtin(t *testing.T, service string) episodeharness.Scenario {
	t.Helper()
	sc, err := episodeharness.NewE2(episodeharness.FaultChoice{FaultID: actuator.ActuatorServiceLatency, Target: evaluator.FaultTarget{
		Service: service, ProviderKind: actuator.KindWorkloadControl, ProviderRef: provider.Ref("target/f-service-latency"),
	}, Params: map[string]int64{"latency_ms": 300}})
	if err != nil {
		t.Fatal(err)
	}

	return sc
}

func v2PhasePolicy() *episodeharness.ExperimentPhasePolicy {
	return &episodeharness.ExperimentPhasePolicy{Version: episodeharness.ExperimentPhasePolicyVersion, BaselineConsecutive: 2, BaselinePollS: 20, BaselineTimeoutS: 240, HealthyMinObservationS: 180,
		EffectMinEvidenceS: 90, EffectConsecutive: 3, EffectPollS: 10, RecoveryMinEvidenceS: 30, RecoveryConsecutive: 2, RecoveryPollS: 10}
}

// In the V2 context (frun == nil) a built-in E2 with sealed v2 options runs
// the world's own load-profile front door, the options' timing and phase
// policy; absent options it is today's scenario byte for byte.
func TestB1V2ContextFrontDoorIsTheWorldsLoadProfile(t *testing.T) {
	cfg0, world, target := v2World(t, nil)
	plan, err := world.LoadProfile.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	peak := world.Traffic.PeakMilliRPS()
	if peak > 2900 {
		t.Fatalf("fixture world front door %d milli-rps leaves no room for a targeted stream", peak)
	}
	load := []worldgen.TargetedStream{{Service: target, MilliRPS: 100}}
	cfg, _, _ := v2World(t, &worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema, TargetedLoad: load})
	sc := v2E2Builtin(t, target)
	o := episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchemaV2, TargetedLoad: load, PhasePolicy: v2PhasePolicy(),
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}},
			OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}}
	path, sum := writeOptions(t, o)
	getenv := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	on := getenv(map[string]string{EnvV2ExperimentOptions: path, EnvV2ExperimentOptionsSHA256: sum, EnvV2WorldOverridesSHA256: ovPin(t, cfg)})

	// Absent: unchanged, byte for byte.
	same, d, err := applyExperimentOptions(sc, cfg0, false, getenv(nil))
	c0, _ := sc.Canonical()
	c1, _ := same.Canonical()
	if err != nil || d != "" || string(c0) != string(c1) {
		t.Fatalf("absent options changed the scenario: %v", err)
	}
	got, d, err := applyExperimentOptions(sc, cfg, false, on)
	if err != nil {
		t.Fatal(err)
	}
	if d != sum || got.Version != episodeharness.ExperimentVersion || got.Plan.Traffic != plan || got.Plan.ObservationWindow != 1200*time.Second {
		t.Fatalf("v8 scenario: version %d traffic %+v (world plan %+v)", got.Version, got.Plan.Traffic, plan)
	}
	p, declared := got.ExperimentPhasePolicy()
	if !declared || p != v2PhasePolicy().Policy() || p.Digest() == episodeharness.DefaultPhasePolicy.Digest() {
		t.Fatalf("phase policy %+v declared=%v", p, declared)
	}
	if err := checkExperimentRun(got, label{}, 45*time.Minute); err != nil {
		t.Fatal(err)
	}
	// A v1 options file still applies, under DefaultPhasePolicy.
	o1 := o
	o1.Schema, o1.PhasePolicy = episodeharness.ExperimentOptionsSchema, nil
	p1, s1 := writeOptions(t, o1)
	v1, _, err := applyExperimentOptions(sc, cfg, false, getenv(map[string]string{EnvV2ExperimentOptions: p1, EnvV2ExperimentOptionsSHA256: s1, EnvV2WorldOverridesSHA256: ovPin(t, cfg)}))
	if err != nil {
		t.Fatal(err)
	}
	if p, declared := v1.ExperimentPhasePolicy(); declared || p != episodeharness.DefaultPhasePolicy {
		t.Fatalf("v1 options declare a phase policy")
	}

	// Refusals.
	e5, err := episodeharness.NewE5(sc.Faults[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := applyExperimentOptions(e5, cfg, false, on); err == nil || !strings.Contains(err.Error(), "front-door overlay") {
		t.Errorf("E5: %v", err)
	}
	otherPlan := cfg
	ep := *cfg.Episode
	ep.World.LoadProfile = string(worldgen.LoadProfileHealthyNormal)
	otherPlan.Episode = &ep
	pre := got // a v8 scenario cannot be re-optioned
	if _, _, err := applyExperimentOptions(pre, otherPlan, false, on); err == nil {
		t.Errorf("a non-v4 scenario under another world plan was admitted")
	}
	if err := checkExperimentRun(got, label{requiredLoadRPS: 20}, 45*time.Minute); err == nil || !strings.Contains(err.Error(), "tier") {
		t.Errorf("load-tier label: %v", err)
	}
	if err := checkExperimentRun(got, label{}, 20*time.Minute); err == nil || !strings.Contains(err.Error(), "run timeout") {
		t.Errorf("run timeout: %v", err)
	}
	// No episode world (and so no world targeted load): options without
	// targeted load reach the front door, which needs the world.
	o2 := o
	o2.TargetedLoad = nil
	p2, s2 := writeOptions(t, o2)
	noWorld := live.Config{}
	if _, _, err := applyExperimentOptions(sc, noWorld, false, getenv(map[string]string{EnvV2ExperimentOptions: p2, EnvV2ExperimentOptionsSHA256: s2})); !errors.Is(err, live.ErrNoEpisodeConfig) {
		t.Errorf("no episode world: %v", err)
	}
}

// m-1: every Factory-v4 context refuses the options, a campaign-sampling
// one (frun set, slot nil) included; run.go passes frun != nil.
func TestB1EveryFactoryContextRefusesOptions(t *testing.T) {
	cfg, _, target := v2World(t, nil)
	sc := v2E2Builtin(t, target)
	o := episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchema,
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}},
			OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}}
	path, sum := writeOptions(t, o)
	on := func(k string) string {
		return map[string]string{EnvV2ExperimentOptions: path, EnvV2ExperimentOptionsSHA256: sum}[k]
	}
	if _, _, err := applyExperimentOptions(sc, cfg, true, on); err == nil || !strings.Contains(err.Error(), "campaign") {
		t.Fatalf("factory context: %v", err)
	}
	if _, _, err := applyExperimentOptions(sc, cfg, false, on); err != nil {
		t.Fatalf("V2 context: %v", err)
	}
}

// The declared overheads are upper bounds of the executor's own budgets.
func TestB1DeclaredOverheadsCoverTheirSources(t *testing.T) {
	if episodeharness.ExperimentTeardownOverhead < cleanupTimeout {
		t.Fatalf("teardown overhead %s < cleanupTimeout %s", episodeharness.ExperimentTeardownOverhead, cleanupTimeout)
	}
	if episodeharness.ExperimentWarmOverhead < liveenv.DefaultWarm {
		t.Fatalf("warm overhead %s < liveenv.DefaultWarm %s", episodeharness.ExperimentWarmOverhead, liveenv.DefaultWarm)
	}
	if episodeharness.ExperimentDeployOverhead < 4*time.Minute+time.Minute {
		t.Fatalf("deploy overhead %s does not cover the 4-minute readiness budget + margin", episodeharness.ExperimentDeployOverhead)
	}
	if episodeharness.MaxExperimentWallClock != 3599*time.Second {
		t.Fatal("the class-S episode wall clock is 3599 s")
	}
}

func ovPin(t *testing.T, cfg live.Config) string {
	t.Helper()
	pin, err := cfg.Episode.World.WorldOverrides.CanonicalSHA256()
	if err != nil {
		t.Fatal(err)
	}

	return pin
}

// review MINOR-4: world overrides under options carry their I5 pin.
func TestB1WorldOverridesPin(t *testing.T) {
	load := []worldgen.TargetedStream{{Service: "svc-002", MilliRPS: 100}}
	ov := &worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema, TargetedLoad: load}
	pin, err := ov.CanonicalSHA256()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		o        *worldgen.WorldOverrides
		pin      string
		optioned bool
		ok       bool
	}{
		"pinned":                {ov, pin, true, true},
		"unpinned with options": {ov, "", true, false},
		"unpinned, no options":  {ov, "", false, true},
		"wrong pin":             {ov, strings.Repeat("0", 64), true, false},
		"pin without overrides": {nil, pin, true, false},
		"none":                  {nil, "", true, true},
	} {
		if err := checkWorldOverridesPin(tc.o, tc.pin, tc.optioned); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// NIT: the m-1 predicate itself: a campaign-sampling run (slot nil) is a
// Factory-v4 context.
func TestB1FactoryContextPredicate(t *testing.T) {
	if factoryContext(nil) || !factoryContext(&factoryRun{}) {
		t.Fatal("factoryContext must be frun != nil")
	}
}

// NIT: trailing data after the options object is refused.
func TestB1OptionsTrailingTokenRefused(t *testing.T) {
	cfg, _, target := v2World(t, nil)
	o := episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchema,
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}},
			OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}}
	raw, _ := json.Marshal(o)
	for _, tail := range []string{"}", "]", " {}"} {
		b := append(append([]byte{}, raw...), tail...)
		p := filepath.Join(t.TempDir(), "o.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		env := map[string]string{EnvV2ExperimentOptions: p, EnvV2ExperimentOptionsSHA256: hex.EncodeToString(sum[:])}
		if _, _, err := applyExperimentOptions(v2E2Builtin(t, target), cfg, false, func(k string) string { return env[k] }); err == nil {
			t.Errorf("trailing %q admitted", tail)
		}
	}
}

// delta-2 R-2: arena-gate recomputes max_inflight_s from the generated world
// and refuses a declared value above its own (checked on a scenario whose
// anchor is set directly: the anchor gate refuses any options file, below).
func TestB1MaxInflightRecomputedFromTheWorld(t *testing.T) {
	cfg, world, target := v2World(t, nil)
	own, err := worldgen.MaxInflight(world, []string{target})
	if err != nil || own <= time.Second {
		t.Fatalf("own bound %s: %v", own, err)
	}
	o := episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchemaV2, PhasePolicy: v2PhasePolicy(),
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}},
			OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}}
	path, sum := writeOptions(t, o)
	env := map[string]string{EnvV2ExperimentOptions: path, EnvV2ExperimentOptionsSHA256: sum}
	sc, _, err := applyExperimentOptions(v2E2Builtin(t, target), cfg, false, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	for declared, ok := range map[float64]bool{own.Seconds(): true, own.Seconds() + 0.5: false, 300: false} {
		sc.Experiment.RecoveryAnchor = &episodeharness.ExperimentRecoveryAnchor{Mode: episodeharness.RecoveryAnchorModeAfterRestoreTail, TailS: 1,
			MaxInflightS: declared, MaxInflightProvenance: "DECLARED"}
		if err := checkMaxInflight(sc, cfg); (err == nil) != ok {
			t.Errorf("declared %g s against the world's %s: %v", declared, own, err)
		}
	}
}

// delta-4 G-1: a hand-written, sha-pinned options file with a recovery
// anchor is refused by arena-gate while the gate is closed.
func TestG1HandWrittenAnchorRefused(t *testing.T) {
	cfg, _, target := v2World(t, nil)
	o := episodeharness.ExperimentOptions{Schema: episodeharness.ExperimentOptionsSchemaV2, PhasePolicy: v2PhasePolicy(),
		RecoveryAnchor: &episodeharness.ExperimentRecoveryAnchor{Mode: episodeharness.RecoveryAnchorModeAfterRestoreTail, TailS: 1,
			MaxInflightS: 2, MaxInflightProvenance: "DECLARED"},
		Timing: &episodeharness.ExperimentTiming{ObservationWindowS: 1200, BaselineS: 300, Faults: []episodeharness.ExperimentFaultTiming{{OnsetS: 420, TTLS: 300}},
			OnsetJitterS: 30, RecoveryObservationS: 60, RecoveryGraceS: 180}}
	path, sum := writeOptions(t, o)
	env := map[string]string{EnvV2ExperimentOptions: path, EnvV2ExperimentOptionsSHA256: sum}
	_, _, err := applyExperimentOptions(v2E2Builtin(t, target), cfg, false, func(k string) string { return env[k] })
	if episodeharness.RecoveryAnchorEnabled || err == nil || !strings.Contains(err.Error(), "recovery_anchor disabled pending N-5") {
		t.Fatalf("hand-written anchor with the gate closed: %v", err)
	}
}
