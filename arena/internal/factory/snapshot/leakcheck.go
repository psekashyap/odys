package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// Leak is one evaluator-truth leak finding. A snapshot is published only
// when there are none (EVALUATOR_TRUTH_LEAK_COUNT=0).
type Leak struct {
	EpisodeID string `json:"episode_id"`
	Defense   string `json:"defense"`
	Detail    string `json:"detail"`
}

// Leak defenses (independent of one another; no single one relies on field
// names).
const (
	DefenseAllowlist  = "ALLOWLIST_CANONICAL_BRAINVIEW"
	DefenseTokenScan  = "PER_EPISODE_TRUTH_TOKEN_SCAN"
	DefenseVocabulary = "GLOBAL_EVALUATOR_VOCABULARY_SCAN"
	DefenseStructure  = "STRUCTURAL_SIDE_CHANNEL"
	DefenseTree       = "BRAIN_TREE_AUDIT"
	DefenseSentinel   = "SENTINEL_SELF_TEST"
)

// Vocabulary is every evaluator-only token no BrainView may carry: family,
// actuator, condition and mode names, the evaluator truth's own keys and
// the restoration vocabulary. Values a BrainView legitimately carries
// (service names, slots, timestamps of samples) are never in it.
func Vocabulary(a production.Authority) []string {
	set := map[string]bool{}
	for _, f := range a.FaultFamilies {
		set[f.Family], set[f.ActuatorID], set[f.ExpectedCondition] = true, true, true
	}
	for _, f := range a.DeferredFaultFamilies {
		set[f] = true
	}
	for _, t := range []string{
		`"HEALTHY"`, `"CONTROLLED_FAULT"`, `"FAULTED"`, "EXPERIMENT_RESTORATION", "episode_mode", "fault_family", "fault_target", "fault_config",
		"injection_time", "expected_experimental_condition", "recovery_start", "recovery_complete", "harness_recovery",
		"brain_remediation", "controlled_fault", "experiment-truth", "sealed_parameters", "truth_seal", "evaluator",
		"F-POD-CRASH", "F-BAD-DEPLOY", "F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN", "F-MINIO-LATENCY",
		"S-HEALTHY", "S-DEPENDENCY-TIMEOUT-CASCADE", "S-DB-CONTENTION", "S-BAD-DEPLOY", "S-KAFKA-BACKLOG", "S-RABBIT-BACKLOG",
	} {
		set[t] = true
	}
	// Day 9 A4: the vocabulary never depends on which families one
	// authority happens to authorize. All nine actuators, their families
	// and every catalogue scenario are evaluator-only words whatever the
	// sealed authority lists (an authority with fewer families must not
	// shrink the scan).
	for _, t := range externaldq.StaticVocabulary() {
		set[t] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)

	return out
}

// TruthTokens are one episode's own evaluator-truth values. Day 9 A4: the
// token set (every spelling a scan must catch) is defined once, in the leaf
// package externaldq, which the production controller can also import.
func TruthTokens(r experimenttruth.Record) []string {
	return externaldq.TruthTokens(r)
}

// ScanBrainView applies the allowlist, the per-episode token scan and the
// vocabulary scan to one BrainView. Day 9 A4: delegated to
// externaldq.ScanBrainViewLeaks (case-folded, separator-normalized matching
// on raw and decoded text; instants compared by value; an empty token list
// is a finding), so the snapshot and the controller apply one scan.
func ScanBrainView(episodeID string, raw []byte, tokens, vocabulary []string) []Leak {
	var leaks []Leak
	for _, f := range externaldq.ScanBrainViewLeaks(raw, tokens, vocabulary) {
		leaks = append(leaks, Leak{EpisodeID: episodeID, Defense: f.Defense, Detail: f.Detail})
	}

	return leaks
}

// StructuralInvariants are the construction-level facts every BrainView
// shares in both modes; a violation means the view's shape (not its
// observations) could reveal the mode.
type StructuralInvariants struct {
	WindowSeconds float64
	StepSeconds   float64
	SchemaVersion string
}

// CheckStructure enforces the invariants on one view.
func CheckStructure(episodeID string, s brainexport.Structure, inv StructuralInvariants) []Leak {
	var leaks []Leak
	add := func(format string, args ...any) {
		leaks = append(leaks, Leak{EpisodeID: episodeID, Defense: DefenseStructure, Detail: fmt.Sprintf(format, args...)})
	}
	if s.SchemaVersion != inv.SchemaVersion {
		add("schema %q", s.SchemaVersion)
	}
	if s.WindowSeconds != inv.WindowSeconds {
		add("window %.3f s, every episode's is %.0f s", s.WindowSeconds, inv.WindowSeconds)
	}
	if !s.CoverageMatchesWindow {
		add("metrics coverage is not the window")
	}
	for _, st := range s.SampleStepsSeconds {
		if st != inv.StepSeconds {
			add("metric sample step %.3f s, the capture step is %.0f s", st, inv.StepSeconds)

			break
		}
	}
	// Day 9 A4: an invariant that cannot be checked is not satisfied. The
	// step invariant is unverifiable exactly when no sample step was
	// measured; a measured step implies samples exist, so MetricSeries is
	// not consulted (a Structure that omits the series count but carries the
	// regular step is a regular structure, A7 C6s.pos).
	if len(s.SampleStepsSeconds) == 0 {
		add("no metric samples: the capture-step invariant cannot be verified")
	}
	if inv.WindowSeconds <= 0 || inv.StepSeconds <= 0 || inv.SchemaVersion == "" {
		add("structural invariants are not configured")
	}

	return leaks
}

// sentinelView is a synthetic, valid BrainView used by the self-test.
func sentinelView() []byte {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	v := map[string]any{"schema_version": "arena.brainview.v1",
		"window":       map[string]any{"start": start, "end": start.Add(720 * time.Second)},
		"completeness": map[string]any{"logs": map[string]any{"status": "UNAVAILABLE"}, "metrics": map[string]any{"status": "UNAVAILABLE"}, "traces": map[string]any{"status": "UNAVAILABLE"}, "kubernetes": map[string]any{"status": "UNAVAILABLE"}},
		"logs":         []any{}, "metrics": []any{}, "traces": []any{}, "kubernetes": map[string]any{"pods": []any{}, "deployments": []any{}, "events": []any{}},
	}
	raw, _ := json.Marshal(v)

	return raw
}

// SelfTest proves every scanning defense fires on planted leaks before a
// snapshot may be published: a planted truth value, a planted vocabulary
// word, a planted unknown key, and a shape-violating window. It returns the
// defenses that failed to fire.
func SelfTest(vocabulary []string) []string {
	var missed []string
	base := sentinelView()
	planted := bytes.Replace(base, []byte(`"logs":[]`), []byte(`"logs":[],"fault_family":"LATENCY_DEGRADATION"`), 1)
	if leaks := ScanBrainView("ep-sentinel0000000000", planted, nil, vocabulary); !has(leaks, DefenseAllowlist) || !has(leaks, DefenseVocabulary) {
		missed = append(missed, "planted key/vocabulary not detected")
	}
	token := "2026-01-01T00:03:20.123456789Z"
	inValue := bytes.Replace(base, []byte(`"schema_version":"arena.brainview.v1"`), []byte(`"schema_version":"arena.brainview.v1 `+token+`"`), 1)
	if leaks := ScanBrainView("ep-sentinel0000000000", inValue, []string{token}, nil); !has(leaks, DefenseTokenScan) {
		missed = append(missed, "planted truth value not detected")
	}
	if leaks := CheckStructure("ep-sentinel0000000000", brainexport.Structure{SchemaVersion: "arena.brainview.v1", WindowSeconds: 600, CoverageMatchesWindow: true},
		StructuralInvariants{WindowSeconds: 720, StepSeconds: 15, SchemaVersion: "arena.brainview.v1"}); !has(leaks, DefenseStructure) {
		missed = append(missed, "shape side channel not detected")
	}

	return missed
}

func has(leaks []Leak, defense string) bool {
	for _, l := range leaks {
		if l.Defense == defense {
			return true
		}
	}

	return false
}
