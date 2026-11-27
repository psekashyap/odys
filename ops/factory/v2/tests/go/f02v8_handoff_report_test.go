package main

// F02 Path B handoff at the PRODUCTION run timeout (V2-F02:E2v8/v1). NOT part of the arena source tree and never committed
// under arena/: the offline check ops/factory/v2/tests/f02_v8_handoff_offline.py copies this file into the throw-away copy
// of arena/ inside the pinned toolchain container (--network none, repository mounted read-only) next to
// factory_handoff_test.go, and runs it with TestFactoryHandoffGeneratedInputs over the same fixtures.
//
// Why it exists: TestFactoryHandoffGeneratedInputs runs factory-run under the test deps' 1-minute run timeout
// (main_test.go gateBDeps), so ANY optioned episode is refused there by checkExperimentRun ("declared run-context budget
// ... exceeds the run timeout 1m0s"). The released binary runs with 45 minutes (main.go:119), lowered by factory-run to
// ARENA_FACTORY_MAX_RUN_S - cleanup (factoryrun.go:222-223). This test replays EXACTLY the same invocation with the same
// deps, the same cluster-binding stop and the same assertions, with only the run timeout set to the production value.
//
// For every fixture carrying production_expect it asserts that expectation and logs:
//   - the executor's own stdout lines (factory ADMITTED / FAULT, factory_v4 V2_EXPERIMENT_OPTIONS / V2_EXPERIMENT_BUDGET);
//   - the scenario the executor's own code builds from those options (buildScenario + applyExperimentOptions, as execute
//     does): version, front-door plan, fault offset / TTL, onset jitter, window, timing, phase policy, screen.
// The Python check compares these lines with the planner's projection (rules/f02_path_b.projection).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

const productionRunTimeout = 45 * time.Minute // main.go: deps{timeout: 45 * time.Minute}

type productionLaunch struct {
	handoffLaunch
	ProductionExpect      string `json:"production_expect"`
	ProductionExpectError string `json:"production_expect_error"`
}

func TestF02V8HandoffReport(t *testing.T) {
	for _, dir := range handoffFixtureDirs(t) {
		dir := dir
		t.Run(filepath.Base(dir), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, "launch.json"))
			if err != nil {
				t.Fatal(err)
			}
			var L productionLaunch
			if err := json.Unmarshal(raw, &L); err != nil {
				t.Fatal(err)
			}
			if L.ProductionExpect == "" {
				t.Skip("no production expectation")
			}
			targets, _ := filepath.Abs(filepath.Join(dir, "targets.json"))
			env := map[string]string{}
			for k, v := range L.Env {
				if handoffDropEnv[k] || strings.HasSuffix(k, "_ROOT") || strings.HasSuffix(k, "_DIR") {
					continue
				}
				env[k] = v
			}
			env[live.EnvTargets] = targets
			lookup := func(k string) string { return env[k] }
			cfg, err := live.LoadConfigFromEnv(lookup)
			if err != nil {
				t.Fatalf("live configuration: %v", err)
			}
			d, k, _ := factoryRunDeps(t, cfg, env)
			k.uid = "5e5e0007-ffff-4fff-8fff-ffffffffffff" // stop at the environment binding: nothing can be deployed
			d.build = func() (qualification.BuildIdentity, error) {
				return qualification.BuildIdentity{ExecutableSHA256: env[EnvFactoryExpectExecutable], GoVersion: "go1.22.12",
					VCSRevision: env[EnvFactoryExpectRevision]}, nil
			}
			d.timeout = productionRunTimeout
			code, out, errOut := invoke(t, d, L.Argv...)
			for _, ln := range strings.Split(out, "\n") {
				if strings.HasPrefix(ln, "factory") {
					t.Logf("STDOUT\t%s", ln)
				}
			}
			t.Logf("EXIT\t%d\tSTDERR\t%s\tKUBECTL\t%v", code, strings.TrimSpace(errOut), k.calls)
			switch L.ProductionExpect {
			case "ADMITTED":
				if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") {
					t.Fatalf("not admitted up to the cluster binding: exit=%d stderr=%q stdout=%q", code, errOut, out)
				}
				for _, want := range []string{"factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED", "factory_v4\tV2_EXPERIMENT_OPTIONS\tsha256=" + env[EnvV2ExperimentOptionsSHA256] + "\tscenario_version=8"} {
					if !strings.Contains(out, want) {
						t.Fatalf("no %q line: %q", want, out)
					}
				}
				for _, a := range L.Actuators {
					if !strings.Contains(out, "factory\tFAULT\t"+a) {
						t.Fatalf("actuator %s was not admitted: %q", a, out)
					}
				}
				if len(k.calls) != 1 || strings.Join(k.calls[0], " ") != "get namespace kube-system -o jsonpath={.metadata.uid}" {
					t.Fatalf("kubectl calls %v: only the read-only identity lookup is allowed", k.calls)
				}
			case "REFUSED_FACTORY_RUN":
				if code == exitOK || !strings.Contains(errOut, L.ProductionExpectError) || strings.Contains(errOut, "nothing was deployed") || len(k.calls) > 1 {
					t.Fatalf("want a refusal with %q before the cluster binding: exit=%d stderr=%q kubectl=%v", L.ProductionExpectError, code, errOut, k.calls)
				}
				return
			default:
				t.Fatalf("unknown production expectation %q", L.ProductionExpect)
			}

			sc, err := buildScenario(episodeharness.ID(L.Argv[1]), L.Argv[4:], cfg)
			if err != nil {
				t.Fatalf("buildScenario: %v", err)
			}
			t.Logf("BASE\tscenario=%s\tversion=%d\tfront_door=%s/%g\toffset_s=%d\tttl_s=%d\twindow_s=%d",
				sc.ID, sc.Version, sc.Plan.Traffic.Kind, sc.Plan.Traffic.BaseRPS, int(sc.Plan.Faults[0].Offset/time.Second),
				int(sc.Plan.Faults[0].TTL/time.Second), int(sc.Plan.ObservationWindow/time.Second))
			v8, sha, err := applyExperimentOptions(sc, cfg, false, lookup)
			if err != nil {
				t.Fatalf("applyExperimentOptions: %v", err)
			}
			x := v8.Experiment
			pp, declared := v8.ExperimentPhasePolicy()
			b, _ := v8.ExperimentBudget()
			off, jit := int(v8.Plan.Faults[0].Offset/time.Second), x.Timing.OnsetJitterS
			t.Logf("V8\toptions_sha256=%s\tscenario_version=%d\tfront_door=%s/%g\tonset_s=%d\tonset_jitter_s=%d\tonset_range_s=[%d,%d]\tttl_s=%d\twindow_s=%d\trecovery_observation_s=%d\trecovery_grace_s=%d\tphase_policy_declared=%v\tphase_policy_version=%s\tphase_policy_sha256=%s\twall_clock_s=%d\tin_run_context_s=%d\tscreen=%s/%g/%g/%g",
				sha, v8.Version, v8.Plan.Traffic.Kind, v8.Plan.Traffic.BaseRPS, off, jit, off, off+jit,
				int(v8.Plan.Faults[0].TTL/time.Second), int(v8.Plan.ObservationWindow/time.Second),
				int(v8.Timing.RecoveryObservation/time.Second), int(v8.Timing.RecoveryGrace/time.Second), declared, x.PhasePolicy.Version,
				pp.Digest(), int(b.Total/time.Second), int(b.InRunContext/time.Second), x.PreInjectionScreen.Metric,
				x.PreInjectionScreen.Amplification, x.PreInjectionScreen.Stress, x.PreInjectionScreen.CeilingRPS)
			t.Logf("V8_PHASES\tbaseline_consecutive=%d\tbaseline_poll_s=%d\tbaseline_timeout_s=%d\thealthy_min_observation_s=%d\teffect_min_evidence_s=%d\teffect_consecutive=%d\teffect_poll_s=%d\trecovery_min_evidence_s=%d\trecovery_consecutive=%d\trecovery_poll_s=%d",
				pp.BaselineConsecutive, int(pp.BaselinePoll/time.Second), int(pp.BaselineTimeout/time.Second),
				int(pp.HealthyMinObservation/time.Second), int(pp.EffectMinEvidence/time.Second), pp.EffectConsecutive,
				int(pp.EffectPoll/time.Second), int(pp.RecoveryMinEvidence/time.Second), pp.RecoveryConsecutive, int(pp.RecoveryPoll/time.Second))
		})
	}
}
