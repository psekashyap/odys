package brainplane

import (
	"regexp"
	"time"
)

// The release-candidate BrainView shape (5 s capture), mirrored exactly from
// arena/internal/brainview at release-candidate-5s-72427b7 (commit
// eb3f29d7; docs/odys-integration/CANDIDATE-VIEW-SHAPE-AND-FRESHNESS-RULE.md):
//
//	RC-1 downstream_attempts_total{service, call_slot, attempt}, attempt in
//	     the closed set {first, retry} (anything else projects to "other");
//	RC-2 scrape_timestamp_seconds{service} (a derived family);
//	RC-3 call_slot ^[cr][0-9]{1,4}$ (front-door routing calls r<n>);
//	RC-4 window.metrics_from: metric samples may lie in [metrics_from, end],
//	     at most 15 s before start; every other plane stays in [start, end].
//
// Everything else is the 72427b7 rule set. ViewShape selects the rules; a
// verifier applies the 72427b7 rules unless asked for the candidate's, so
// every existing path (custody archives, sealed exports, legacy bundles)
// is unchanged.

// ViewShape names a BrainView rule set.
type ViewShape int

const (
	// ShapeArena72427b7 is the frozen arena.brainview.v1 shape.
	ShapeArena72427b7 ViewShape = iota
	// ShapeRC5S is the release-candidate 5 s shape (RC-1..RC-4).
	ShapeRC5S
)

func (s ViewShape) String() string {
	if s == ShapeRC5S {
		return "RC_5S_EB3F29D7"
	}

	return "ARENA_72427B7"
}

// MaxMetricPreroll bounds the RC-4 metric pre-roll: one 15 s feature window.
const MaxMetricPreroll = 15 * time.Second

var (
	callSlotPatternRC = regexp.MustCompile(`^[cr][0-9]{1,4}$`)
	attemptsRC        = set("first", "retry")
	rcFamilies        = map[string]metricFamily{
		"downstream_attempts_total": {[]string{"service", "call_slot", "attempt"}, false},
		"scrape_timestamp_seconds":  {[]string{"service"}, false},
	}
)

// metricLabelsShape is metricLabels plus, for the candidate shape, its two
// new families.
func metricLabelsShape(name string, rc bool) ([]string, bool) {
	if rc {
		if f, ok := rcFamilies[name]; ok {
			return f.labels, true
		}
	}

	return metricLabels(name)
}

// projectLabelShape is projectLabel plus, for the candidate shape, the
// attempt closed set and the widened call slot.
func projectLabelShape(key, value string, rc bool) (string, bool) {
	if rc {
		switch key {
		case "attempt":
			if value == "" {
				return "", false
			}
			return closedValue(value, attemptsRC), true
		case "call_slot":
			if value == "" || !callSlotPatternRC.MatchString(value) {
				return "", false
			}
			return value, true
		}
	}

	return projectLabel(key, value)
}

// rcOnlyField names the first candidate-only field a decoded view carries
// ("" when none): under the 72427b7 shape such a field is an unknown field.
func rcOnlyField(v ArenaView) string {
	if v.Window.MetricsFrom != nil || coverageMetricsFrom(v.Completeness) {
		return "metrics_from"
	}
	for _, m := range v.Metrics {
		if m.Attempt != "" {
			return "attempt"
		}
	}

	return ""
}

// ShapeNeeds reports whether a view that verifies under the candidate shape
// actually uses a candidate-only feature (so it needs that shape).
func (v ArenaView) ShapeNeeds() bool {
	if rcOnlyField(v) != "" {
		return true
	}
	for _, m := range v.Metrics {
		if _, rc := rcFamilies[m.Name]; rc || (m.CallSlot != "" && !callSlotPattern.MatchString(m.CallSlot)) {
			return true
		}
	}

	return false
}

// coverageMetricsFrom reports a metrics_from inside any plane's coverage
// (the BRAIN_5S RC-4b field; an unknown field under the 72427b7 shape).
func coverageMetricsFrom(c ArenaCompleteness) bool {
	for _, pc := range []ArenaPlaneCompleteness{c.Logs, c.Metrics, c.Traces, c.Kubernetes} {
		if pc.Covered != nil && pc.Covered.MetricsFrom != nil {
			return true
		}
	}

	return false
}

// rc4bFindings applies arena BrainView5s.Validate's coverage rules (RC-4b):
// only the metric plane's coverage may carry metrics_from, and then it is
// the window's.
func rc4bFindings(w ArenaWindow, c ArenaCompleteness, bad func(string, ...any)) {
	for _, p := range []struct {
		name string
		pc   ArenaPlaneCompleteness
	}{{"logs", c.Logs}, {"traces", c.Traces}, {"kubernetes", c.Kubernetes}} {
		if p.pc.Covered != nil && p.pc.Covered.MetricsFrom != nil {
			bad("%s: coverage carries metrics_from", p.name)
		}
	}
	if mc := c.Metrics.Covered; mc != nil && mc.MetricsFrom != nil && (w.MetricsFrom == nil || !mc.MetricsFrom.Equal(*w.MetricsFrom)) {
		bad("metrics: coverage metrics_from is not the window's")
	}
}
