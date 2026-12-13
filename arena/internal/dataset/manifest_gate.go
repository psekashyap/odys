package dataset

import (
	"fmt"
	"math"
	"regexp"
	"time"
)

// The run-level pre-injection screen gate record (release candidate Path A).
//
// A run admitted under the gate (arena-gate factory-run with
// ARENA_FACTORY_PRE_INJECTION_GATE) carries pre_injection_gate: the gate
// file's schema and sha256 pin, the compound failure-retry bound K, and the
// screen evaluation when the run reached it. It exists only in a manifest
// of the two shapes the gate applies to (E2 version 4, E4 version 11), so
// every other manifest decodes, validates and re-encodes exactly as before.
// It is label-side only: it never reaches the BrainView.

// PreInjectionGateSchema mirrors the harness's PreInjectionGateSchema.
const PreInjectionGateSchema = "arena.factory.pre-injection-screen.v1"

// The screen verdicts (the harness's ScreenAdmitted / ScreenRefused).
const (
	ScreenVerdictAdmitted = "SCREEN_ADMITTED"
	ScreenVerdictRefused  = "SCREEN_REFUSED"
)

// GateInternalCeilingRPS mirrors the harness's InternalCeilingRPS (guard v4
// internal_http_rps_max).
const GateInternalCeilingRPS = 300.0

// Gate shapes: the bare E2 and the E4 causal chain (version 11). The bare
// E2 is the harness's reference E2 (episodeharness.Version: 4 before the
// fixed Factory timing, 12 since) or factory-run's FactoryFaultVersion (5)
// backstop overlay of it, which the bare E2 runs as since the fixed Factory
// timing.
const gateE4Version = CausalChainScenarioVersion

var gateE2Versions = map[int]bool{4: true, 5: true, 12: true}

var gateSHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PreInjectionGate is the gate the run was admitted under.
type PreInjectionGate struct {
	Schema string `json:"schema"`
	SHA256 string `json:"sha256"`
	// RetryBound is the compound's failure-retry bound K (E4 v11 only).
	RetryBound int `json:"retry_bound,omitempty"`
	// Record is the screen evaluation; absent when the run ended before
	// its baseline was admitted (nothing was screened or injected).
	Record *ScreenFacts `json:"record,omitempty"`
}

// ScreenFacts is one screen evaluation (the harness's ScreenRecord).
type ScreenFacts struct {
	Metric           string    `json:"metric"`
	BaselineStart    time.Time `json:"baseline_start"`
	BaselineEnd      time.Time `json:"baseline_end"`
	BaselineMedianB  float64   `json:"baseline_median_rps"`
	Amplification    float64   `json:"amplification"`
	Stress           float64   `json:"stress"`
	ProjectedRPS     float64   `json:"projected_rps"`
	CeilingRPS       float64   `json:"ceiling_rps"`
	Verdict          string    `json:"verdict"`
	UnavailableCause string    `json:"unavailable_cause,omitempty"`
	RetryBound       int       `json:"retry_bound,omitempty"`
}

// validatePreInjectionGate binds the record to its shapes and keeps it
// internally consistent: an admitted screen projected strictly below a
// ceiling that never exceeds the guard's, a refused one either at or above
// it or with its unavailable cause, and the compound's K on E4 v11 only.
func (m Manifest) validatePreInjectionGate() error {
	g := m.PreInjectionGate
	if g == nil {
		return nil
	}
	// The E4 chain at its tier (11) or under its world's load-profile plan
	// (14, factory-run's E4/v11 since COMPOUND-LP).
	compound := m.ScenarioShape == "E4" && causalChainVersion(m.ScenarioVersion)
	switch {
	case !(m.ScenarioShape == "E2" && gateE2Versions[m.ScenarioVersion]) && !compound:
		return fmt.Errorf("pre_injection_gate on %s v%d: only E2 v4, v5 or v12 and E4 v%d or v%d run behind the gate", m.ScenarioShape, m.ScenarioVersion,
			gateE4Version, LoadProfileCausalChainScenarioVersion)
	case g.Schema != PreInjectionGateSchema:
		return fmt.Errorf("pre_injection_gate schema %q", g.Schema)
	case !gateSHA256Pattern.MatchString(g.SHA256):
		return fmt.Errorf("pre_injection_gate sha256 %q", g.SHA256)
	case compound && g.RetryBound < 1:
		return fmt.Errorf("pre_injection_gate on E4 v%d needs its retry bound K >= 1", m.ScenarioVersion)
	case !compound && g.RetryBound != 0:
		return fmt.Errorf("pre_injection_gate on E2 carries no retry bound")
	}
	r := g.Record
	if r == nil {
		return nil
	}
	finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
	switch {
	case r.RetryBound != g.RetryBound:
		return fmt.Errorf("pre_injection_gate record retry bound %d, gate %d", r.RetryBound, g.RetryBound)
	case !finite(r.CeilingRPS) || !(r.CeilingRPS > 0) || r.CeilingRPS > GateInternalCeilingRPS:
		return fmt.Errorf("pre_injection_gate record ceiling %g outside (0, %g]", r.CeilingRPS, GateInternalCeilingRPS)
	case r.Verdict == ScreenVerdictAdmitted:
		if r.UnavailableCause != "" || !finite(r.ProjectedRPS) || r.ProjectedRPS >= r.CeilingRPS {
			return fmt.Errorf("pre_injection_gate record admitted at %g rps against ceiling %g (cause %q)", r.ProjectedRPS, r.CeilingRPS, r.UnavailableCause)
		}
	case r.Verdict == ScreenVerdictRefused:
		if r.UnavailableCause == "" && r.ProjectedRPS < r.CeilingRPS {
			return fmt.Errorf("pre_injection_gate record refused at %g rps below ceiling %g with no unavailable cause", r.ProjectedRPS, r.CeilingRPS)
		}
	default:
		return fmt.Errorf("pre_injection_gate record verdict %q", r.Verdict)
	}

	return nil
}
