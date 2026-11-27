package day9adversarial

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// recount rewrites the summary so it agrees with the per-signal states
// (isolates the intended rule from the H17 summary-disagreement rule).
func recount(s *factory.DQSidecar) {
	if s.TelemetryCompleteness == nil {
		return
	}
	sum := factory.TelemetryCompletenessSummary{}
	var minCov *float64
	for _, sig := range s.TelemetryCompleteness.Signals {
		sum.Expected++
		switch sig.State {
		case factory.SignalObservedValue:
			sum.ObservedValue++
		case factory.SignalObservedZero:
			sum.ObservedZero++
		case factory.SignalMissing:
			sum.Missing++
		case factory.SignalNotApplicable:
			sum.NotApplicable++
		case factory.SignalCollectionFailed:
			sum.CollectionFailed++
		}
		if sig.CoveragePct != nil && (minCov == nil || *sig.CoveragePct < *minCov) {
			v := *sig.CoveragePct
			minCov = &v
		}
	}
	sum.MinCoveragePct = minCov
	s.TelemetrySummary = &sum
}

// deepSidecar copies the pointer members a control edits.
func deepSidecar(s *factory.DQSidecar) {
	if s.TelemetryCompleteness != nil {
		tc := *s.TelemetryCompleteness
		tc.Signals = append([]factory.SignalCompleteness(nil), tc.Signals...)
		s.TelemetryCompleteness = &tc
	}
	if s.TelemetrySummary != nil {
		ts := *s.TelemetrySummary
		s.TelemetrySummary = &ts
	}
	if s.ResourceUsage != nil {
		r := *s.ResourceUsage
		r.Workloads = append([]factory.WorkloadResourceUsage(nil), r.Workloads...)
		s.ResourceUsage = &r
	}
	if s.Topology != nil {
		tp := *s.Topology
		s.Topology = &tp
	}
}

func fptr(v float64) *float64 { return &v }

func sigIndex(s *factory.DQSidecar, prefix string) int {
	for i, sig := range s.TelemetryCompleteness.Signals {
		if strings.HasPrefix(sig.Signal, prefix) {
			return i
		}
	}
	return -1
}

var dqRules = map[string]bool{"H13": true, "H16": true, "H17": true, "H18": true, "H19": true, "H20": true, "H32": true, "H34": true, "X01": true}

// C5: missing / malformed DQ. Contract §1: missing evidence is a refusal,
// never zero or pass. H13 sidecar missing, H20 schema, H17 blind zero-fill,
// H19 required telemetry missing, H18 collection failure, F02 truth missing.
func TestA7_C5_MissingDQ(t *testing.T) {
	type dqCase struct {
		id, what string
		want     []string // acceptable refusal rules; empty = any DQ-class rule
		strictOK bool     // true: current code is expected to refuse (regression if not)
		sidecar  func(s *factory.DQSidecar) error
		manifest func(m *dataset.Manifest) error
		truth    func(r *experimenttruth.Record) error
		sim      productionrun.SimOutcome
	}
	cases := []dqCase{
		{id: "C5a", what: "sidecar missing", want: []string{"H13"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { return errors.New("a7: sidecar file absent") }},
		{id: "C5b", what: "sidecar empty (zero value)", want: []string{"H20"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { *s = factory.DQSidecar{}; return nil }},
		{id: "C5c1", what: "telemetry_completeness absent", want: []string{"H20"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.TelemetryCompleteness = nil; return nil }},
		{id: "C5c2", what: "provenance absent", want: []string{"H20"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.Provenance = nil; return nil }},
		{id: "C5c3", what: "telemetry_summary absent", want: []string{"H20"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.TelemetrySummary = nil; return nil }},
		{id: "C5c4", what: "resource_usage absent", want: []string{"H19"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.ResourceUsage = nil; return nil }},
		{id: "C5c5", what: "load_profile absent", want: nil,
			sidecar: func(s *factory.DQSidecar) error { s.LoadProfile = nil; return nil }},
		{id: "C5c6", what: "topology (novelty) absent", want: nil,
			sidecar: func(s *factory.DQSidecar) error { s.Topology = nil; return nil }},
		{id: "C5d1", what: "NaN coverage on a signal", want: []string{"H17", "H20", "H32"},
			sidecar: func(s *factory.DQSidecar) error {
				i := sigIndex(s, "cpu_usage/")
				s.TelemetryCompleteness.Signals[i].CoveragePct = fptr(math.NaN())
				// keep the summary minimum a real number so the record is
				// serialisable; only the per-signal NaN is under test
				recount(s)
				s.TelemetrySummary.MinCoveragePct = fptr(100)
				return nil
			}},
		{id: "C5d2", what: "NaN workload cpu mean (OBSERVED_VALUE)", want: []string{"H17", "H20"},
			sidecar: func(s *factory.DQSidecar) error {
				w := &s.ResourceUsage.Workloads[0]
				w.CPUMeanCores = factory.EvidenceValue{State: factory.SignalObservedValue, Value: fptr(math.NaN())}
				return nil
			}},
		{id: "C5d3", what: "NaN novelty score", want: []string{"H17", "H20", "H34"},
			sidecar: func(s *factory.DQSidecar) error { s.Topology.NoveltyScore = math.NaN(); return nil }},
		{id: "C5d4", what: "NaN summary min coverage", want: []string{"H17", "H20", "H32"},
			sidecar: func(s *factory.DQSidecar) error { s.TelemetrySummary.MinCoveragePct = fptr(math.NaN()); return nil }},
		{id: "C5e1", what: "MISSING signal carrying coverage (zero-fill)", want: []string{"H17"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				i := sigIndex(s, "ingress_http_requests/")
				s.TelemetryCompleteness.Signals[i].State = factory.SignalMissing
				s.TelemetryCompleteness.Signals[i].SampleCount = 0
				recount(s)
				return nil
			}},
		{id: "C5e2", what: "workload cpu MISSING with value 0 (blind zero-fill)", want: []string{"H17"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				s.ResourceUsage.Workloads[0].CPUMeanCores = factory.EvidenceValue{State: factory.SignalMissing, Value: fptr(0)}
				return nil
			}},
		{id: "C5e3", what: "OBSERVED_VALUE with 0 samples", want: []string{"H17"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.TelemetryCompleteness.Signals[0].SampleCount = 0; return nil }},
		{id: "C5e4", what: "summary disagrees with signals", want: []string{"H17"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.TelemetrySummary.ObservedValue++; return nil }},
		{id: "C5e5", what: "OBSERVED_ZERO carrying a non-zero value", want: []string{"H17"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				s.ResourceUsage.Workloads[0].MemoryMeanBytes = factory.EvidenceValue{State: factory.SignalObservedZero, Value: fptr(5)}
				return nil
			}},
		{id: "C5f1", what: "required cpu telemetry MISSING", want: []string{"H19"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				i := sigIndex(s, "cpu_usage/")
				s.TelemetryCompleteness.Signals[i] = factory.SignalCompleteness{Signal: s.TelemetryCompleteness.Signals[i].Signal, State: factory.SignalMissing}
				recount(s)
				return nil
			}},
		{id: "C5f2", what: "no signals at all, summary all zero", want: []string{"H19"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				s.TelemetryCompleteness.Signals = []factory.SignalCompleteness{}
				recount(s)
				return nil
			}},
		{id: "C5f3", what: "cpu signal absent from the list", want: []string{"H19"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				i := sigIndex(s, "cpu_usage/")
				sg := s.TelemetryCompleteness.Signals
				s.TelemetryCompleteness.Signals = append(sg[:i:i], sg[i+1:]...)
				recount(s)
				return nil
			}},
		{id: "C5f4", what: "one signal COLLECTION_FAILED (max 0)", want: []string{"H18"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error {
				i := sigIndex(s, "ingress_http_requests/")
				s.TelemetryCompleteness.Signals[i] = factory.SignalCompleteness{Signal: s.TelemetryCompleteness.Signals[i].Signal, State: factory.SignalCollectionFailed}
				recount(s)
				return nil
			}},
		{id: "C5f5", what: "coverage 80% (< sealed include floor 90%) with fitness INCLUDE", want: nil,
			sidecar: func(s *factory.DQSidecar) error {
				for i := range s.TelemetryCompleteness.Signals {
					s.TelemetryCompleteness.Signals[i].CoveragePct = fptr(80)
				}
				recount(s)
				return nil
			}},
		{id: "C5g", what: "manifest unreadable", want: []string{"H10"}, strictOK: true,
			manifest: func(m *dataset.Manifest) error { return errors.New("a7: manifest unreadable") }},
		{id: "C5h", what: "experiment truth missing", want: []string{"F02"}, strictOK: true,
			sim: productionrun.SimOutcome{NoTruth: true}},
		{id: "C5i", what: "sidecar verdict differs from manifest", want: []string{"H16"}, strictOK: true,
			sidecar: func(s *factory.DQSidecar) error { s.ScientificVerdict = dataset.NotTrainable; return nil }},
	}
	for _, c := range cases {
		c := c
		t.Run(c.id+"_"+c.what, func(t *testing.T) {
			f := newFx(t, healthyOnly())
			for i := int64(1); i <= 24; i++ {
				f.sim.Outcomes[i] = c.sim
			}
			tap := evidenceTap{inner: f.sim, manifest: c.manifest, truth: c.truth}
			if c.sidecar != nil {
				tap.sidecar = func(s *factory.DQSidecar) error { deepSidecar(s); return c.sidecar(s) }
			}
			f.Evidence = tap
			o := runOutcome(t, f, 2, nil)
			rule := string(o.last.Rule)
			ok := o.err != nil && o.runs == 1 && indexOf(o.closedSTP, "STOPPED/") >= 0
			if len(c.want) == 0 {
				ok = ok && dqRules[rule]
			} else {
				m := false
				for _, w := range c.want {
					m = m || rule == w
				}
				ok = ok && m
			}
			exp := "refusal " + strings.Join(c.want, "|") + " (slot consumed STOPPED, never INCLUDE)"
			if len(c.want) == 0 {
				exp = "a DQ-class refusal (missing/unenforced evidence is never pass)"
			}
			if c.strictOK {
				mustPass(t, c.id, exp, o.String(), ok)
			} else {
				result(t, c.id, exp, o.String(), ok)
			}
		})
	}
}
