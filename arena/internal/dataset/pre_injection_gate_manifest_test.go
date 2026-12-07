package dataset

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"
)

// Release candidate Path A: the manifest's pre_injection_gate record.

const gateSHA = "1111111111111111111111111111111111111111111111111111111111111111"

func gateRecord(verdict string, projected float64, k int) *ScreenFacts {
	return &ScreenFacts{Metric: "internal_http_rps", BaselineStart: t0, BaselineEnd: t0.Add(2 * time.Minute), BaselineMedianB: 10,
		Amplification: 6.43, Stress: 1.25, ProjectedRPS: projected, CeilingRPS: 300, Verdict: verdict, RetryBound: k}
}

func factoryManifest(shape string, version int, g *PreInjectionGate) Manifest {
	m := manifest(Decision{Disposition: NotTrainable, Reasons: []Reason{ReasonFactoryNotQualified}})
	m.ScenarioShape, m.ScenarioVersion, m.PreInjectionGate = shape, version, g

	return m
}

// A gated E2 v4 and E4 v11 manifest write, re-read strictly and validate;
// a manifest without a gate encodes no pre_injection_gate key at all, so
// every existing manifest is byte-identical.
func TestPreInjectionGateManifestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	for i, m := range []Manifest{
		factoryManifest("E2", 4, &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, Record: gateRecord(ScreenVerdictAdmitted, 80.375, 0)}),
		factoryManifest("E4", CausalChainScenarioVersion, &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, RetryBound: 3,
			Record: gateRecord(ScreenVerdictRefused, 301.40625, 3)}),
		factoryManifest("E2", 4, &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA}),
		// The fixed Factory timing: factory-run's bare E2 runs as the v5
		// backstop overlay, and the reference E2 is v12.
		factoryManifest("E2", 5, &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, Record: gateRecord(ScreenVerdictAdmitted, 80.375, 0)}),
		factoryManifest("E2", 12, &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, Record: gateRecord(ScreenVerdictAdmitted, 80.375, 0)}),
	} {
		m.EpisodeID = []string{"ep-gate-a", "ep-gate-b", "ep-gate-c", "ep-gate-d", "ep-gate-e"}[i]
		p, err := Write(dir, m)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		back, err := Read(p)
		if err != nil || back.PreInjectionGate == nil || back.PreInjectionGate.SHA256 != gateSHA {
			t.Fatalf("%d: read %+v %v", i, back.PreInjectionGate, err)
		}
	}
	plain := factoryManifest("E2", 4, nil)
	raw, err := encode(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("pre_injection_gate")) || bytes.Contains(raw, []byte("retry_bound")) {
		t.Fatalf("an ungated manifest carries the gate key:\n%s", raw)
	}
}

// Every inconsistent or misplaced gate record is refused.
func TestPreInjectionGateManifestRefusals(t *testing.T) {
	ok := func() *PreInjectionGate {
		return &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, Record: gateRecord(ScreenVerdictAdmitted, 80.375, 0)}
	}
	compound := func() *PreInjectionGate {
		return &PreInjectionGate{Schema: PreInjectionGateSchema, SHA256: gateSHA, RetryBound: 2, Record: gateRecord(ScreenVerdictAdmitted, 160.75, 2)}
	}
	for name, tc := range map[string]struct {
		shape   string
		version int
		mut     func(*PreInjectionGate)
		base    func() *PreInjectionGate
	}{
		"E3 v4":               {"E3", 4, nil, ok},
		"E2 v8 options":       {"E2", 8, nil, ok},
		"E4 v4":               {"E4", 4, nil, compound},
		"E3 v10":              {"E3", 10, nil, ok},
		"schema":              {"E2", 4, func(g *PreInjectionGate) { g.Schema = "arena.episodeharness.experiment-options.v2" }, ok},
		"sha":                 {"E2", 4, func(g *PreInjectionGate) { g.SHA256 = "abc" }, ok},
		"E2 with K":           {"E2", 4, func(g *PreInjectionGate) { g.RetryBound = 2; g.Record.RetryBound = 2 }, ok},
		"E4 without K":        {"E4", CausalChainScenarioVersion, func(g *PreInjectionGate) { g.RetryBound = 0; g.Record.RetryBound = 0 }, compound},
		"record K mismatch":   {"E4", CausalChainScenarioVersion, func(g *PreInjectionGate) { g.Record.RetryBound = 3 }, compound},
		"admitted at ceiling": {"E2", 4, func(g *PreInjectionGate) { g.Record.ProjectedRPS = 300 }, ok},
		"admitted NaN":        {"E2", 4, func(g *PreInjectionGate) { g.Record.ProjectedRPS = math.NaN() }, ok},
		"admitted with cause": {"E2", 4, func(g *PreInjectionGate) { g.Record.UnavailableCause = "x" }, ok},
		"refused below":       {"E2", 4, func(g *PreInjectionGate) { g.Record.Verdict = ScreenVerdictRefused }, ok},
		"ceiling above guard": {"E2", 4, func(g *PreInjectionGate) { g.Record.CeilingRPS = 301 }, ok},
		"verdict":             {"E2", 4, func(g *PreInjectionGate) { g.Record.Verdict = "MAYBE" }, ok},
	} {
		g := tc.base()
		if tc.mut != nil {
			tc.mut(g)
		}
		m := factoryManifest(tc.shape, tc.version, g)
		if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "pre_injection_gate") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A refusal for unavailable telemetry needs no projection.
	g := ok()
	g.Record.Verdict, g.Record.ProjectedRPS, g.Record.UnavailableCause = ScreenVerdictRefused, 0, "baseline internal rate unobserved"
	if err := factoryManifest("E2", 4, g).Validate(); err != nil {
		t.Fatalf("unavailable refusal: %v", err)
	}
}
