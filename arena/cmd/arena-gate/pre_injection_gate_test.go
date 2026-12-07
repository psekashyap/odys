package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Release candidate Path A on the factory-run command line: the run-level
// pre-injection gate (ARENA_FACTORY_PRE_INJECTION_GATE + _SHA256).

const (
	gateFloorJSON = `{"schema":"arena.factory.pre-injection-screen.v1","metric":"internal_http_rps","amplification":6.43,"stress":1.25,"ceiling_rps":300}`
	promURL       = "http://prometheus.invalid:9090"
)

// writeGate writes body as a sealed gate file and returns its env.
func writeGate(t *testing.T, body string) map[string]string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pre-injection-gate.json")
	if err := os.WriteFile(p, []byte(body), 0o444); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))

	return map[string]string{EnvFactoryPreInjectionGate: p, EnvFactoryPreInjectionGateSHA256: hex.EncodeToString(sum[:]), EnvPrometheusURL: promURL}
}

func merged(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}

	return out
}

// f02WorldConfig binds F-SERVICE-LATENCY (100 ms) on svc-001 of the factory
// world and F-POD-CRASH on effectService ("" keeps svc-002).
func f02WorldConfig(effectService string) live.Config {
	cfg := factoryWorldConfig()
	cfg.Targets["workload-control/svc-001"] = live.Target{Kind: actuator.KindWorkloadControl, Scope: live.ScopeEpisode, Deployment: "svc-001", Container: "arena-node"}
	cfg.Episode.Faults[actuator.ActuatorServiceLatency] = live.EpisodeFaultBinding{Ref: "workload-control/svc-001", Service: "svc-001",
		Params: map[string]int64{"latency_ms": 100}}
	if effectService != "" && effectService != "svc-002" {
		ref := "kubernetes/" + effectService
		cfg.Targets[provider.Ref(ref)] = live.Target{Kind: "kubernetes", Scope: live.ScopeEpisode, Deployment: effectService, Container: "arena-node"}
		b := cfg.Episode.Faults[actuator.ActuatorPodCrash]
		b.Ref, b.Service = provider.Ref(ref), effectService
		cfg.Episode.Faults[actuator.ActuatorPodCrash] = b
	}

	return cfg
}

// dc1WorldConfig puts the F01 effect on a direct callee of svc-001 in the
// generated world (svc-001 itself when it calls nothing).
func dc1WorldConfig(t *testing.T) (live.Config, string) {
	t.Helper()
	b, err := worldgen.Generate(factoryWorldConfig().Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	effect := "svc-001"
	for _, e := range b.World.Edges {
		if e.From == "svc-001" && e.Kind == "sync" {
			effect = e.To

			break
		}
	}

	return f02WorldConfig(effect), effect
}

// TestF02ScreenGateKeepsOrdinaryE2: with and without the gate the ordinary
// F02 E2 is the same version-4 scenario (plan ID, digest, schedule, onset
// draw, traffic, timing), its deploy spec is the world.Spec(..., 10)
// branch, it declares no phase policy (DefaultPhasePolicy), and
// factory-run admits it with the PRE_INJECTION_GATE line and no options.
func TestF02ScreenGateKeepsOrdinaryE2(t *testing.T) {
	cfg := f02WorldConfig("")
	faults := []string{actuator.ActuatorServiceLatency}
	plain, err := buildScenario(episodeharness.E2, faults, cfg)
	if err != nil {
		t.Fatal(err)
	}
	env := writeGate(t, gateFloorJSON)
	getenv := func(k string) string { return env[k] }
	gate, sha, err := admitPreInjectionGate("E2", faults, getenv)
	if err != nil || gate == nil || sha != env[EnvFactoryPreInjectionGateSHA256] {
		t.Fatalf("gate %+v %s %v", gate, sha, err)
	}
	gated, err := buildScenario(episodeharness.E2, faults, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gated, err = factoryVersioned(gated, 0); err != nil {
		t.Fatal(err)
	}
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	if err := bindGateWorld(gate, gated, b.World); err != nil || gate.RetryBound != 0 {
		t.Fatalf("bind %v K %d", err, gate.RetryBound)
	}
	dp, _ := plain.Digest()
	dg, _ := gated.Digest()
	if gated.Version != episodeharness.Version || gated.Experiment != nil || dp != dg || gated.Plan.ID != plain.Plan.ID ||
		!strings.HasPrefix(gated.Plan.ID, fmt.Sprintf("scenario-E2-v%d-", episodeharness.Version)) || !reflect.DeepEqual(gated.Plan, plain.Plan) ||
		gated.Timing != plain.Timing || gated.Plan.Traffic != plain.Plan.Traffic {
		t.Fatalf("gated E2 v%d %s %s, plain %s %s", gated.Version, gated.Plan.ID, dg, plain.Plan.ID, dp)
	}
	// The onset draw is a function of the scenario and the run identity
	// only (onset.go); the scenarios are deeply equal, and the runner half
	// (episodeharness TestScreenGateRunKeepsTheScenarioIdentity) pins the
	// draw itself.
	if !reflect.DeepEqual(gated, plain) {
		t.Fatal("the gated scenario differs from the plain one")
	}
	if _, declared := gated.ExperimentPhasePolicy(); declared {
		t.Fatal("the gated E2 declares a phase policy")
	}
	spec, err := episodeSpec(cfg.Episode.World, gated, "ep-patha-spec", false)
	if err != nil || !reflect.DeepEqual(spec, cfg.Episode.World.Spec("ep-patha-spec", 10)) || gated.Plan.Traffic.BaseRPS != 10 {
		t.Fatalf("deploy spec %+v %v (traffic %+v)", spec, err, gated.Plan.Traffic)
	}

	d, k, _ := factoryRunDeps(t, cfg, env)
	k.uid = "5e5e0007-4f50-4617-8899-aabbccddeeff"
	code, out, errOut := invoke(t, d, "factory-run", "E2", "ep-patha-e2", "7", actuator.ActuatorServiceLatency)
	if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	for _, want := range []string{
		"factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED\tscenario=E2\t",
		"factory\tFAULT\t" + actuator.ActuatorServiceLatency + "\t",
		"factory\tPRE_INJECTION_GATE\tsha256=" + env[EnvFactoryPreInjectionGateSHA256] + "\tschema=arena.factory.pre-injection-screen.v1\tmetric=internal_http_rps\tamplification=6.43\tstress=1.25\tceiling_rps=300\tretry_bound=0\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "V2_EXPERIMENT_OPTIONS") || strings.Contains(out, "REFUSED") {
		t.Fatalf("stdout %q", out)
	}
	if len(k.calls) != 1 {
		t.Fatalf("kubectl calls %v: only the read-only identity lookup is allowed", k.calls)
	}
}

// TestScreenGateBounds: every malformed gate, every non-gated command
// line and Gate B are refused before the resolver or any kubectl call.
func TestScreenGateBounds(t *testing.T) {
	sum := func(s string) string { x := sha256.Sum256([]byte(s)); return hex.EncodeToString(x[:]) }
	body := func(metric string, a, s, c float64) string {
		return fmt.Sprintf(`{"schema":"arena.factory.pre-injection-screen.v1","metric":%q,"amplification":%g,"stress":%g,"ceiling_rps":%g}`, metric, a, s, c)
	}
	f02 := []string{actuator.ActuatorServiceLatency}
	for name, tc := range map[string]struct {
		body  string
		env   map[string]string
		token string
		fault []string
		want  string
	}{
		"bad metric":       {body: body("external_http_rps", 6.43, 1.25, 300), want: "screen metric"},
		"A below 1":        {body: body("internal_http_rps", 0.5, 1.25, 300), want: "outside [1"},
		"A below floor":    {body: body("internal_http_rps", 5, 1.25, 300), want: "raise-only floors"},
		"stress below 1":   {body: body("internal_http_rps", 6.43, 0.5, 300), want: "outside [1"},
		"stress below fl.": {body: body("internal_http_rps", 6.43, 1.2, 300), want: "raise-only floors"},
		"ceiling > 300":    {body: body("internal_http_rps", 6.43, 1.25, 301), want: "ceiling"},
		"ceiling 0":        {body: body("internal_http_rps", 6.43, 1.25, 0), want: "ceiling"},
		"unknown field":    {body: strings.TrimSuffix(gateFloorJSON, "}") + `,"retry_bound":1}`, want: "strict object"},
		"trailing data":    {body: gateFloorJSON + `{}`, want: "trailing"},
		"wrong schema":     {body: strings.Replace(gateFloorJSON, "pre-injection-screen.v1", "pre-injection-screen.v2", 1), want: "schema"},
		"sha mismatch":     {body: gateFloorJSON, env: map[string]string{EnvFactoryPreInjectionGateSHA256: strings.Repeat("f", 64)}, want: "pinned"},
		"sha missing":      {body: gateFloorJSON, env: map[string]string{EnvFactoryPreInjectionGateSHA256: ""}, want: "needs both"},
		"file missing":     {body: gateFloorJSON, env: map[string]string{EnvFactoryPreInjectionGate: ""}, want: "needs both"},
		"no prometheus":    {body: gateFloorJSON, env: map[string]string{EnvPrometheusURL: ""}, want: EnvPrometheusURL},
		"gate + options": {body: gateFloorJSON, env: map[string]string{EnvV2ExperimentOptions: "/nonexistent", EnvV2ExperimentOptionsSHA256: sum("x")},
			want: "exclusive"},
		"gate + options sha only": {body: gateFloorJSON, env: map[string]string{EnvV2ExperimentOptionsSHA256: sum("x")}, want: "exclusive"},
		"E2 non-F02":              {body: gateFloorJSON, fault: []string{actuator.ActuatorPodCrash}, want: "applies only"},
		"E1":                      {body: gateFloorJSON, token: "E1", fault: []string{}, want: "applies only"},
		"E3":                      {body: gateFloorJSON, token: "E3", fault: []string{actuator.ActuatorServiceLatency, actuator.ActuatorPodCrash}, want: "applies only"},
		"E3/v10":                  {body: gateFloorJSON, token: "E3/v10", fault: []string{actuator.ActuatorServiceLatency, actuator.ActuatorPodCrash}, want: "applies only"},
		"E4 bare":                 {body: gateFloorJSON, token: "E4", fault: []string{actuator.ActuatorServiceLatency, actuator.ActuatorPodCrash}, want: "applies only"},
		"E4/v11 F02 as effect":    {body: gateFloorJSON, token: "E4/v11", fault: []string{actuator.ActuatorPodCrash, actuator.ActuatorServiceLatency}, want: "applies only"},
		"E4/v11 non-F01 effect":   {body: gateFloorJSON, token: "E4/v11", fault: []string{actuator.ActuatorServiceLatency, actuator.ActuatorRedisLatency}, want: "applies only"},
		"E5":                      {body: gateFloorJSON, token: "E5", fault: f02, want: "applies only"},
	} {
		t.Run(name, func(t *testing.T) {
			env := merged(writeGate(t, tc.body), tc.env)
			token, faults := "E2", f02
			if tc.token != "" {
				token = tc.token
			}
			if tc.fault != nil {
				faults = tc.fault
			}
			d, k, called := factoryRunDeps(t, f02WorldConfig(""), env)
			code, out, errOut := invoke(t, d, append([]string{"factory-run", token, "ep-patha-bounds", "7"}, faults...)...)
			if code != exitUsage || out != "" || !strings.Contains(errOut, "factory-run refused") || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q (want %q)", code, out, errOut, tc.want)
			}
			if *called || len(k.calls) != 0 {
				t.Fatalf("reached the resolver (%v) or kubectl %v", *called, k.calls)
			}
		})
	}
	// Gate B (`run`) never runs behind the gate: refused before any kubectl.
	d, k, _ := factoryRunDeps(t, f02WorldConfig(""), writeGate(t, gateFloorJSON))
	code, _, errOut := invoke(t, d, "run", "E2", t.TempDir(), "ep-patha-gateb", "7", actuator.ActuatorServiceLatency)
	if code != exitUsage || !strings.Contains(errOut, EnvFactoryPreInjectionGate) || len(k.calls) != 0 {
		t.Fatalf("Gate B with a gate: exit=%d stderr=%q kubectl %v", code, errOut, k.calls)
	}
}

// DC-1 on the new gate: E4/v11 with an F02 cause and the F01 effect is
// admitted with K = worldgen.FailureRetryBound over its two member
// services, the E4/v11 scenario byte-identical to the ungated one; the gate
// on E3, bare E4, F02 as the effect, a non-F01 effect or with a mismatched
// sha is refused before any kubectl call (TestScreenGateBounds), and the
// E4/v11 F02 chain without any screen keeps the unchanged refusal.
func TestDC1PreInjectionGateAdmittedShape(t *testing.T) {
	cfg, effect := dc1WorldConfig(t)
	faults := []string{actuator.ActuatorServiceLatency, actuator.ActuatorPodCrash}
	v4, err := buildScenario(episodeharness.E4, faults, cfg)
	if err != nil {
		t.Fatal(err)
	}
	v11, err := factoryVersioned(v4, episodeharness.CausalChainVersion)
	if err != nil {
		t.Fatal(err)
	}
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatal(err)
	}
	wantK, err := worldgen.FailureRetryBound(b.World, "svc-001", effect)
	if err != nil || wantK < 1 {
		t.Fatalf("K %d %v", wantK, err)
	}
	env := writeGate(t, gateFloorJSON)
	gate, _, err := admitPreInjectionGate("E4/v11", faults, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	before, _ := v11.Digest()
	if err := bindGateWorld(gate, v11, b.World); err != nil || gate.RetryBound != wantK {
		t.Fatalf("bind %v K %d want %d", err, gate.RetryBound, wantK)
	}
	after, _ := v11.Digest()
	if before != after || v11.Version != episodeharness.CausalChainVersion || v11.Experiment != nil || v11.Timing != episodeharness.CompoundTiming {
		t.Fatalf("E4/v11 identity moved: %s -> %s", before, after)
	}
	d, k, _ := factoryRunDeps(t, cfg, env)
	k.uid = "5e5e0007-4f50-4617-8899-aabbccddeeff"
	code, out, errOut := invoke(t, d, "factory-run", "E4/v11", "ep-patha-dc1", "7", faults[0], faults[1])
	if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if !strings.Contains(out, "factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED\tscenario=E4/v11\t") ||
		!strings.Contains(out, fmt.Sprintf("\tretry_bound=%d\n", wantK)) || !strings.Contains(out, "factory\tPRE_INJECTION_GATE\t") {
		t.Fatalf("stdout %q", out)
	}
	if len(k.calls) != 1 {
		t.Fatalf("kubectl calls %v", k.calls)
	}

	d, k, called := factoryRunDeps(t, cfg, nil)
	code, _, errOut = invoke(t, d, "factory-run", "E4/v11", "ep-patha-dc1", "7", faults[0], faults[1])
	if code != exitUsage || !strings.Contains(errOut, "pre-injection traffic screen") || *called || len(k.calls) != 0 {
		t.Fatalf("ungated DC-1: exit=%d stderr=%q", code, errOut)
	}
}

// The gate is recorded in the dataset manifest (schema, pin, K and the
// screen evaluation), validated on write; without a gate the manifest has
// no such key; the dataset mirrors the harness's constants.
func TestPreInjectionGateManifest(t *testing.T) {
	if dataset.PreInjectionGateSchema != episodeharness.PreInjectionGateSchema || dataset.GateInternalCeilingRPS != episodeharness.InternalCeilingRPS ||
		dataset.ScreenVerdictAdmitted != episodeharness.ScreenAdmitted || dataset.ScreenVerdictRefused != episodeharness.ScreenRefused {
		t.Fatal("dataset gate constants are not the harness's")
	}
	cfg := f02WorldConfig("")
	sc, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorServiceLatency}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := &episodeharness.PreInjectionGate{Screen: episodeharness.ExperimentScreen{Metric: episodeharness.ScreenMetric, Amplification: 6.43, Stress: 1.25, CeilingRPS: 300}}
	f := &factoryAdmission{gate: g, gateSHA256: strings.Repeat("a", 64), maxRun: time.Hour, needsScreen: true}
	t0 := time.Unix(1_800_000_000, 0)
	rec := &episodeharness.ScreenRecord{Metric: episodeharness.ScreenMetric, BaselineStart: t0, BaselineEnd: t0.Add(2 * time.Minute),
		BaselineMedianB: 40, Amplification: 6.43, Stress: 1.25, ProjectedRPS: 40 * 6.43 * 1.25, CeilingRPS: 300, Verdict: episodeharness.ScreenRefused}
	dir := t.TempDir()
	for i, tc := range []struct {
		f    *factoryAdmission
		want bool
	}{{f, true}, {&factoryAdmission{maxRun: time.Hour}, false}, {nil, false}} {
		id := fmt.Sprintf("ep-patha-man-%d", i)
		a := admission{factory: true, label: label{catalogueID: "E2"}, scenario: sc,
			result: episodeharness.Result{Scenario: episodeharness.E2, EpisodeID: id, Screen: rec},
			runErr: episodeharness.ErrScreenRefused, cleanupState: cleanupDestroyedNoEnvelope, cfg: cfg, episodeID: id,
			gate: gateManifest(tc.f, rec)}
		path, code := admitRecorded(a, dir, &strings.Builder{}, &strings.Builder{})
		if code != exitOK {
			t.Fatalf("%d: admission exit %d", i, code)
		}
		m, err := dataset.Read(path)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		raw, _ := os.ReadFile(path)
		if !tc.want {
			if m.PreInjectionGate != nil || strings.Contains(string(raw), "pre_injection_gate") {
				t.Fatalf("%d: ungated manifest carries a gate: %s", i, raw)
			}

			continue
		}
		pg := m.PreInjectionGate
		if pg == nil || pg.Schema != episodeharness.PreInjectionGateSchema || pg.SHA256 != f.gateSHA256 || pg.RetryBound != 0 ||
			pg.Record == nil || pg.Record.Verdict != episodeharness.ScreenRefused || pg.Record.ProjectedRPS != rec.ProjectedRPS ||
			m.Decision.Disposition != dataset.NotTrainable || m.ScenarioVersion != episodeharness.Version {
			t.Fatalf("gate record %+v (manifest v%d %s)", pg, m.ScenarioVersion, m.Decision.Disposition)
		}
	}
}

// f02GateScreenChecks is the Path A extension of
// TestF02RunsOnlyBehindThePreInjectionScreen: the after-options check
// accepts the gate as the screen, refuses the gate together with options,
// and keeps the no-screen refusal byte for byte.
func f02GateScreenChecks(t *testing.T) {
	t.Helper()
	g := &episodeharness.PreInjectionGate{Screen: episodeharness.ExperimentScreen{Metric: episodeharness.ScreenMetric, Amplification: 6.43, Stress: 1.25, CeilingRPS: 300}}
	if err := factoryOptionsProblem(episodeharness.Scenario{}, &factoryAdmission{needsScreen: true, maxRun: time.Hour, gate: g}); err != nil {
		t.Fatalf("gated F02 refused: %v", err)
	}
	optioned := episodeharness.Scenario{Experiment: &episodeharness.ExperimentOptions{}}
	if err := factoryOptionsProblem(optioned, &factoryAdmission{needsScreen: true, maxRun: time.Hour, gate: g}); err == nil {
		t.Fatal("gate plus options passed")
	}
	if err := factoryOptionsProblem(episodeharness.Scenario{}, &factoryAdmission{needsScreen: true, maxRun: time.Hour}); err == nil {
		t.Fatal("F02 without any screen passed")
	}
	// Neither options nor a gate: the release's refusal, byte for byte.
	d, k, called := factoryRunDeps(t, f02WorldConfig(""), nil)
	code, _, errOut := invoke(t, d, "factory-run", "E2", "ep-patha-none", "7", actuator.ActuatorServiceLatency)
	want := "arena-gate: factory-run refused: F-SERVICE-LATENCY (F02) runs only behind the measured pre-injection traffic screen: set sealed V2 experiment options (ARENA_V2_EXPERIMENT_OPTIONS, ARENA_V2_EXPERIMENT_OPTIONS_SHA256) carrying pre_injection_screen from F02-MTA-1\n"
	if code != exitUsage || errOut != want || *called || len(k.calls) != 0 {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
}
