package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Release candidate Path A: the run-level pre-injection screen gate
// (episodeharness.PreInjectionGate) on the factory-run command line.
//
// F-SERVICE-LATENCY (F02) runs in factory-run only behind the measured
// pre-injection traffic screen. Before this release the screen existed only
// inside version-8 V2 experiment options (Path B), which change the
// scenario. The gate carries the same screen as a sealed run-level file:
//
//	ARENA_FACTORY_PRE_INJECTION_GATE=<file> ARENA_FACTORY_PRE_INJECTION_GATE_SHA256=<sha256 of its bytes>
//
// of schema arena.factory.pre-injection-screen.v1, strictly decoded:
//
//	{"schema": "...", "metric": "internal_http_rps", "amplification": A, "stress": S, "ceiling_rps": C}
//
// It is admitted only for exactly two command lines, both before the
// resolver or any cluster call:
//
//	factory-run E2     <ep> <seed> F-SERVICE-LATENCY               (ordinary F02, E2 version 4 unchanged)
//	factory-run E4/v11 <ep> <seed> F-SERVICE-LATENCY F-POD-CRASH   (DC-1, E4 version 11 unchanged)
//
// and it is refused with V2 experiment options, on any other scenario or
// token (E1, E3, E3/v10, bare E4, E5, F02 as the effect, a non-F01 effect),
// in Gate B `run`, without ARENA_PROMETHEUS_URL, on a sha mismatch, an
// unknown field, trailing data, a screen outside its bounds, or an
// amplification or stress below the F02-MTA-1 floors.
const (
	EnvFactoryPreInjectionGate       = "ARENA_FACTORY_PRE_INJECTION_GATE"
	EnvFactoryPreInjectionGateSHA256 = "ARENA_FACTORY_PRE_INJECTION_GATE_SHA256"
)

// preInjectionGateFile is the sealed gate file.
type preInjectionGateFile struct {
	Schema        string  `json:"schema"`
	Metric        string  `json:"metric"`
	Amplification float64 `json:"amplification"`
	Stress        float64 `json:"stress"`
	CeilingRPS    float64 `json:"ceiling_rps"`
}

// gateRequested: either gate variable is set.
func gateRequested(getenv func(string) string) bool {
	return getenv(EnvFactoryPreInjectionGate) != "" || getenv(EnvFactoryPreInjectionGateSHA256) != ""
}

// optionsRequested: either V2 experiment options variable is set.
func optionsRequested(getenv func(string) string) bool {
	return getenv(EnvV2ExperimentOptions) != "" || getenv(EnvV2ExperimentOptionsSHA256) != ""
}

// gateTokenProblem admits exactly the two gated command lines; "" = admitted.
func gateTokenProblem(token string, faultIDs []string) string {
	switch {
	case token == string(episodeharness.E2) && len(faultIDs) == 1 && faultIDs[0] == actuator.ActuatorServiceLatency:
		return ""
	case token == factoryCausalChainToken && len(faultIDs) == 2 && faultIDs[0] == actuator.ActuatorServiceLatency &&
		faultIDs[1] == actuator.ActuatorPodCrash:
		return ""
	}

	return fmt.Sprintf("the pre-injection gate applies only to `E2 %s` (ordinary F02) and `%s %s %s` (DC-1); refused for %s %v",
		actuator.ActuatorServiceLatency, factoryCausalChainToken, actuator.ActuatorServiceLatency, actuator.ActuatorPodCrash, token, faultIDs)
}

// loadPreInjectionGate reads the sealed gate file (its sha256 must be the
// pinned one), strictly decodes it and validates it. It returns the gate
// (RetryBound 0) and the pinned sha256.
func loadPreInjectionGate(getenv func(string) string) (episodeharness.PreInjectionGate, string, error) {
	path, want := getenv(EnvFactoryPreInjectionGate), getenv(EnvFactoryPreInjectionGateSHA256)
	if path == "" || !hex64.MatchString(want) {
		return episodeharness.PreInjectionGate{}, "", fmt.Errorf("the pre-injection gate needs both %s and %s (64-hex)", EnvFactoryPreInjectionGate, EnvFactoryPreInjectionGateSHA256)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return episodeharness.PreInjectionGate{}, "", fmt.Errorf("pre-injection gate: %v", err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != want {
		return episodeharness.PreInjectionGate{}, "", fmt.Errorf("pre-injection gate sha256 %s, pinned %q", got, want)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f preInjectionGateFile
	if err := dec.Decode(&f); err != nil {
		return episodeharness.PreInjectionGate{}, "", fmt.Errorf("pre-injection gate is not one strict object: %v", err)
	}
	if tok, err := dec.Token(); err != io.EOF {
		return episodeharness.PreInjectionGate{}, "", fmt.Errorf("pre-injection gate carries trailing data (%v %v)", tok, err)
	}
	if f.Schema != episodeharness.PreInjectionGateSchema {
		return episodeharness.PreInjectionGate{}, "", fmt.Errorf("pre-injection gate schema %q, want %q", f.Schema, episodeharness.PreInjectionGateSchema)
	}
	g := episodeharness.PreInjectionGate{Screen: episodeharness.ExperimentScreen{
		Metric: f.Metric, Amplification: f.Amplification, Stress: f.Stress, CeilingRPS: f.CeilingRPS}}
	if err := g.Validate(); err != nil {
		return episodeharness.PreInjectionGate{}, "", err
	}

	return g, want, nil
}

// admitPreInjectionGate is factory-run's gate admission, before the
// resolver or any cluster call. It returns nil when no gate is requested.
func admitPreInjectionGate(token string, faultIDs []string, getenv func(string) string) (*episodeharness.PreInjectionGate, string, error) {
	if !gateRequested(getenv) {
		return nil, "", nil
	}
	if why := gateTokenProblem(token, faultIDs); why != "" {
		return nil, "", fmt.Errorf("%s", why)
	}
	if optionsRequested(getenv) {
		return nil, "", fmt.Errorf("the pre-injection gate and V2 experiment options (%s) are exclusive: one screen, one source", EnvV2ExperimentOptions)
	}
	if getenv(EnvPrometheusURL) == "" {
		return nil, "", fmt.Errorf("the pre-injection gate needs %s (the baseline internal rate is read from it)", EnvPrometheusURL)
	}
	g, sha, err := loadPreInjectionGate(getenv)
	if err != nil {
		return nil, "", err
	}

	return &g, sha, nil
}

// bindGateWorld completes the gate for the built scenario and its
// generated world: the shape must be one the gate applies to, and the E4
// v11 compound gets the world's failure-retry bound K over its two member
// services (worldgen.FailureRetryBound).
func bindGateWorld(g *episodeharness.PreInjectionGate, sc episodeharness.Scenario, world worldgen.WorldSpec) error {
	compound, err := episodeharness.GateShape(sc)
	if err != nil {
		return err
	}
	if compound {
		k, err := worldgen.FailureRetryBound(world, sc.Faults[0].Target.Service, sc.Faults[1].Target.Service)
		if err != nil {
			return fmt.Errorf("pre-injection gate: %w", err)
		}
		if k < 1 {
			return fmt.Errorf("pre-injection gate: failure retry bound %d < 1", k)
		}
		g.RetryBound = k
	}

	return nil
}

// factoryGate is the runner's gate: nil for Gate B and for any FACTORY run
// admitted without one.
func factoryGate(f *factoryAdmission) *episodeharness.PreInjectionGate {
	if f == nil {
		return nil
	}

	return f.gate
}

// gateManifest is the dataset record of the gate the run was admitted
// under (nil without one), with its evaluation when the run reached it.
func gateManifest(f *factoryAdmission, screen *episodeharness.ScreenRecord) *dataset.PreInjectionGate {
	if f == nil || f.gate == nil {
		return nil
	}
	m := &dataset.PreInjectionGate{Schema: episodeharness.PreInjectionGateSchema, SHA256: f.gateSHA256, RetryBound: f.gate.RetryBound}
	if s := screen; s != nil {
		m.Record = &dataset.ScreenFacts{
			Metric: s.Metric, BaselineStart: s.BaselineStart.UTC(), BaselineEnd: s.BaselineEnd.UTC(), BaselineMedianB: s.BaselineMedianB,
			Amplification: s.Amplification, Stress: s.Stress, ProjectedRPS: s.ProjectedRPS, CeilingRPS: s.CeilingRPS,
			Verdict: s.Verdict, UnavailableCause: s.UnavailableCause, RetryBound: s.RetryBound,
		}
	}

	return m
}
