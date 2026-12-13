package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// gateBDeps is testDeps with the Gate-B durable roots configured, so the
// environment checks are not what a case is accidentally failing on.
func gateBDeps(t *testing.T, called *bool) deps {
	t.Helper()

	d := testDeps(t, called)
	journal, archive, datasetDir := t.TempDir(), t.TempDir(), t.TempDir()
	d.getenv = func(key string) string {
		switch key {
		case live.EnvEpisodeJournal:
			return journal
		case live.EnvEpisodeArchive:
			return archive
		case EnvDatasetDir:
			return datasetDir
		default:
			return ""
		}
	}

	return d
}

// TestGateBRunValidatesEveryScenarioBeforeTouchingAnything. The entrypoint
// must reject a malformed request with no cluster access, no receipt
// directory and no archive: failure provenance has to be unambiguous.
func TestGateBRunValidatesEveryScenarioBeforeTouchingAnything(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")

	cases := map[string][]string{
		"unknown scenario":   {"run", "E9", dir, "ep-1", "1"},
		"lowercase scenario": {"run", "e1", dir, "ep-1", "1"},
		"E1 with a fault":    {"run", "E1", dir, "ep-1", "1", actuator.ActuatorPodCrash},
		"E2 with no fault":   {"run", "E2", dir, "ep-1", "1"},
		"E2 with two faults": {"run", "E2", dir, "ep-1", "1", actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency},
		"E3 with one fault":  {"run", "E3", dir, "ep-1", "1", actuator.ActuatorPodCrash},
		"E4 with one fault":  {"run", "E4", dir, "ep-1", "1", actuator.ActuatorPodCrash},
		"E5 with two faults": {"run", "E5", dir, "ep-1", "1", actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency},
		"non-integer seed":   {"run", "E1", dir, "ep-1", "not-a-seed"},
		"empty episode id":   {"run", "E1", dir, "", "1"},
	}

	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var called bool
			code, out, errOut := invoke(t, gateBDeps(t, &called), args...)
			if code != exitUsage {
				t.Errorf("exit=%d want %d (stderr %q)", code, exitUsage, errOut)
			}
			if out != "" {
				t.Errorf("stdout=%q; a refused run must print no result", out)
			}
			if called {
				t.Error("a refused run reached the live environment")
			}
		})
	}

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("a refused run created the receipt directory")
	}
}

// TestGateBRunNeverSelectsAnUnknownActuator: an unknown actuator is never
// selectable, and the entrypoint says so before any cluster access. (The
// provider actuators are nameable; admission refuses them unless QUALIFIED.)
func TestGateBRunNeverSelectsAnUnknownActuator(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")

	for _, id := range []string{"F-UNKNOWN", "f-redis-latency"} {
		var called bool
		code, out, errOut := invoke(t, gateBDeps(t, &called), "run", "E2", dir, "ep-1", "1", id)
		if code != exitUsage {
			t.Errorf("%s: exit=%d want %d", id, code, exitUsage)
		}
		if !strings.Contains(errOut, "never episode-selectable") {
			t.Errorf("%s: stderr=%q", id, errOut)
		}
		if out != "" || called {
			t.Errorf("%s: stdout=%q resolver=%v", id, out, called)
		}
	}
}

// TestGateBRunRequiresItsDurableRoots: an episode with nowhere to journal or
// archive must not start, because an unjournaled fault cannot be recovered
// and an unarchived episode proves nothing.
func TestGateBRunRequiresItsDurableRoots(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")

	var called bool
	d := testDeps(t, &called)
	code, out, errOut := invoke(t, d, "run", "E1", dir, "ep-1", "1")
	if code != exitUsage {
		t.Fatalf("exit=%d want %d", code, exitUsage)
	}
	if !strings.Contains(errOut, live.EnvEpisodeJournal) || !strings.Contains(errOut, live.EnvEpisodeArchive) {
		t.Errorf("stderr=%q must name both roots", errOut)
	}
	if out != "" || called {
		t.Errorf("stdout=%q resolver=%v", out, called)
	}
}

// TestGateBRunHasNoRunAll pins that there is no way to ask for more than one
// scenario in one command.
func TestGateBRunHasNoRunAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")

	for _, scenario := range []string{"all", "ALL", "E1,E2", "E*"} {
		var called bool
		code, _, _ := invoke(t, gateBDeps(t, &called), "run", scenario, dir, "ep-1", "1")
		if code != exitUsage {
			t.Errorf("%q: exit=%d want %d", scenario, code, exitUsage)
		}
	}
}

// day5EpisodeConfig is a complete operator configuration for Gate B.
func day5EpisodeConfig() live.Config {
	return live.Config{
		Targets: map[provider.Ref]live.Target{
			// Episode targets name stable logical identity only: the
			// namespace and pod are bound to the episode world at run time.
			"kubernetes/svc-orders": {Kind: provider.KindKubernetes, Scope: live.ScopeEpisode, Deployment: "svc-orders", Container: "arena-node"},
			"redis/cart-cache":      {Kind: provider.KindRedis, Scope: live.ScopeEpisode, Deployment: "svc-cart", Container: "arena-node", Slot: "d0"},
		},
		Episode: &live.EpisodeConfig{
			World: live.EpisodeWorld{
				Seed: 47001, Regime: "small_sparse", GeneratorSHA: "day5",
				WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: "HEALTHY_NORMAL",
				ProfileName: "kind-local", ArenaImageRepository: "docker.io/library/arena-runtime",
				ArenaImageDigest: "sha256:" + strings.Repeat("a", 64),
				ClusterCPUMilli:  10000, ClusterMemoryMiB: 20000, ClusterPods: 100,
			},
			Faults: map[string]live.EpisodeFaultBinding{
				actuator.ActuatorPodCrash: {
					Ref: "kubernetes/svc-orders", Service: "svc-orders",
					Params: map[string]int64{"pod_count": 1},
				},
				actuator.ActuatorRedisLatency: {
					Ref: "redis/cart-cache", Service: "svc-cart", Slot: "d0",
					Params: map[string]int64{"latency_ms": 200},
				},
			},
		},
	}
}

// TestEveryScenarioBuildsFromOperatorBindings proves E1-E5 are all runnable
// from shipped source once the operator has bound their faults, with no
// additional product code.
func TestEveryScenarioBuildsFromOperatorBindings(t *testing.T) {
	t.Parallel()

	cfg := day5EpisodeConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}

	crash, redis := actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency

	for _, tc := range []struct {
		id     episodeharness.ID
		faults []string
	}{
		{episodeharness.E1, nil},
		{episodeharness.E2, []string{crash}},
		{episodeharness.E3, []string{crash, redis}},
		{episodeharness.E4, []string{crash, redis}},
		{episodeharness.E5, []string{redis}},
	} {
		scenario, err := buildScenario(tc.id, tc.faults, cfg)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if err := scenario.Validate(); err != nil {
			t.Fatalf("%s: validate: %v", tc.id, err)
		}
		if scenario.ID != tc.id {
			t.Errorf("scenario id=%s want %s", scenario.ID, tc.id)
		}
		if len(scenario.Faults) != len(tc.faults) {
			t.Errorf("%s: %d bindings want %d", tc.id, len(scenario.Faults), len(tc.faults))
		}
		for i, f := range scenario.Faults {
			if f.FaultID != tc.faults[i] {
				t.Errorf("%s: fault %d=%s want %s", tc.id, i, f.FaultID, tc.faults[i])
			}
			if f.Target.ProviderRef == "" || f.Target.Service == "" {
				t.Errorf("%s: fault %s has no real target: %+v", tc.id, f.FaultID, f.Target)
			}
		}
	}
}

// TestScenarioBindingNeverInventsATarget: an unbound or misbound fault must
// be an error, so a Gate-B run can never quietly point a fault elsewhere.
func TestScenarioBindingNeverInventsATarget(t *testing.T) {
	t.Parallel()

	cfg := day5EpisodeConfig()

	if _, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorServiceLatency}, cfg); err == nil {
		t.Fatal("an unbound fault was given a target")
	}

	none := live.Config{Targets: cfg.Targets}
	if _, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorPodCrash}, none); !errors.Is(err, live.ErrNoEpisodeConfig) {
		t.Fatalf("err=%v want ErrNoEpisodeConfig", err)
	}

	wrongRef := day5EpisodeConfig()
	wrongRef.Episode.Faults[actuator.ActuatorPodCrash] = live.EpisodeFaultBinding{
		Ref: "kubernetes/does-not-exist", Service: "svc-orders",
	}
	if err := wrongRef.Validate(); err == nil {
		t.Fatal("a binding naming an undeclared target validated")
	}
}

// TestEpisodeConfigIsOptionalForGateA: an existing Gate-A targets file with
// no episode section must keep loading unchanged.
func TestEpisodeConfigIsOptionalForGateA(t *testing.T) {
	t.Parallel()

	cfg, err := live.LoadConfig(strings.NewReader(`{
		"targets": {"kubernetes/svc-orders": {"kind":"kubernetes","namespace":"arena-ep","deployment":"svc-orders","container":"arena-node"}},
		"qualify": {"F-POD-CRASH": "kubernetes/svc-orders"}
	}`))
	if err != nil {
		t.Fatalf("a DAY4-era Gate-A config no longer loads: %v", err)
	}
	if cfg.Episode != nil {
		t.Fatal("an episode section appeared from nowhere")
	}
}

// TestGateBWorldSpecAlwaysRequestsTheTracePlane.
func TestGateBWorldSpecAlwaysRequestsTheTracePlane(t *testing.T) {
	t.Parallel()

	spec := day5EpisodeConfig().Episode.World.Spec("ep-trace", 10)
	if !spec.TraceSink {
		t.Fatal("a Gate-B episode world does not deploy the trace plane")
	}
	if spec.EpisodeID != "ep-trace" {
		t.Errorf("episode id=%q; it must come from the run, never the config", spec.EpisodeID)
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("the Gate-B world spec is not deployable: %v", err)
	}
}

// TestGateBBuildsItsRegistryOnlyThroughTheReceiptPath pins that the run
// command has no way to register, qualify or promote an actuator: its only
// registry source is qualification.NewEpisodeRegistry, which is itself
// pinned as the sole non-test source that can register QUALIFIED.
func TestGateBBuildsItsRegistryOnlyThroughTheReceiptPath(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parse arena-gate: %v", err)
	}

	banned := map[string]string{
		"NewRegistry":                     "builds a registry outside the receipt path",
		"Register":                        "registers an actuator directly",
		"RegisterUnverified":              "registers an unverified actuator",
		"ResolveForProviderQualification": "reaches an actuator through the provider-qualification gate",
		"ResolveForQualification":         "reaches an actuator through the qualification-harness gate",
		"Issue":                           "constructs a receipt",
	}

	registryCalls := 0
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if reason, bad := banned[sel.Sel.Name]; bad {
					t.Errorf("arena-gate %s at %s", reason, fset.Position(call.Pos()))
				}
				if sel.Sel.Name == "NewEpisodeRegistry" {
					registryCalls++
				}

				return true
			})
		}
	}

	// qualify, qualified and run each build the same registry.
	if registryCalls < 2 {
		t.Fatalf("NewEpisodeRegistry is called %d time(s); the Gate-B run must build the same registry the inspector prints", registryCalls)
	}
}
