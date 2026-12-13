package testkit

import (
	"sort"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// A LABELLED SYNTHETIC dual-cadence variant of the Factory fixture
// (docs/DUAL-CADENCE-INGEST.md): the archive also holds the optional Brain
// plane of arena's exact-stage candidate, a BRAIN_5S view
// brain/brainview-5s.json and its raw record
// observation/brain-metrics-5s.json, and the dataset record states the
// plane's status. The 5 s view is derived from the synthetic 15 s view (5 s
// samples linearly between the 15 s ones, a 15 s metric pre-roll, one
// downstream_attempts_total series); it is synthetic, never evidence.

// FactoryCanaryRaw5s lives only in the raw 5 s record (EVALUATOR class):
// it must never reach the Brain partition.
const FactoryCanaryRaw5s = "CANARY-RAW5S-BRAIN-METRICS-V8N3"

// Pack shapes of the dual-cadence fixture.
const (
	// DualPackNested is apps/odys-cli/evidence_pack.py's dual-cadence
	// shape: the 15 s entry with a nested brainview_5s block (EXPORTED).
	DualPackNested = "nested"
	// DualPack15s indexes the 15 s view only.
	DualPack15s = "15s"
)

// DualPlant makes the fixture dual-cadence.
type DualPlant struct {
	// Status is the dataset record's brainview_5s_status (default
	// ARCHIVED, which names the view's digest; WITHHELD keeps the view in
	// the archive without naming it; any other status archives no plane).
	Status string
	// Pack is the pack shape (default DualPackNested when the status is
	// ARCHIVED, DualPack15s otherwise).
	Pack string
	// OmitView / OmitRecord archive only one of the pair (hostile).
	OmitView, OmitRecord bool
	// ForceArchive archives the plane whatever the status (hostile: a
	// record stating no plane beside an archived one).
	ForceArchive bool
	// Block is the pack's nested brainview_5s block when it is not the
	// default (EXPORTED for an ARCHIVED record in the nested shape,
	// NOT_NAMED_BY_RECORD otherwise), in apps/odys-cli/evidence_pack.py's
	// shapes: REFUSED (a record problem), REFUSED_NAMED (a failed export
	// or precheck: brainview_5s_sha256_named), NOT_NAMED_BY_RECORD, NONE
	// (no block), and hostile ones: FAIL_PRECHECK (EXPORTED with a FAIL
	// precheck), UNKNOWN_STATUS, EXTRA_KEY (EXPORTED with an unknown key).
	Block string
	// SeqEvalV1 keeps the independent evaluator's v1 sequence evaluation (bound to no view)
	// where the fixture would otherwise write the 5 s evaluation bound to
	// the archived 5 s view
	SeqEvalV1 bool
}

// archived reports whether the plan archives the plane's members.
func (d DualPlant) archived() bool {
	return d.ForceArchive || d.status() == "ARCHIVED" || d.status() == "WITHHELD"
}

func (d DualPlant) status() string {
	if d.Status == "" {
		return "ARCHIVED"
	}

	return d.Status
}

func (d DualPlant) pack() string {
	switch {
	case d.Pack != "":
		return d.Pack
	case d.status() == "ARCHIVED":
		return DualPackNested
	}

	return DualPack15s
}

// Make5sView derives a synthetic BRAIN_5S view from a 72427b7 view: every
// series gets samples every 5 s (linear between its 15 s samples, so
// counters stay monotone and histogram buckets ordered) and three pre-roll
// samples before the window start (the first value, metrics_from = start -
// 15 s); one downstream_attempts_total series (attempt "first") copies the
// first counter. Logs, spans and Kubernetes are the 15 s view's.
func Make5sView(v brainplane.ArenaView) brainplane.ArenaView {
	out := v
	from := v.Window.Start.Add(-15 * time.Second)
	out.Window.MetricsFrom = &from
	if c := v.Completeness.Metrics; c.Covered != nil && c.Status == brainplane.PlaneComplete {
		cov := *c.Covered
		cov.MetricsFrom = &from
		out.Completeness.Metrics.Covered = &cov
	}
	out.Metrics = make([]brainplane.ArenaMetricSeries, 0, len(v.Metrics)+1)
	var counter *brainplane.ArenaMetricSeries
	for _, m := range v.Metrics {
		s := m
		s.Samples = nil
		for i, smp := range m.Samples {
			if i == 0 && smp.At.Equal(v.Window.Start) {
				for k := 3; k >= 1; k-- {
					s.Samples = append(s.Samples, brainplane.ArenaSample{At: smp.At.Add(-time.Duration(k) * 5 * time.Second), Value: smp.Value})
				}
			}
			s.Samples = append(s.Samples, smp)
			if i+1 < len(m.Samples) {
				next := m.Samples[i+1]
				if next.At.Sub(smp.At) == 15*time.Second {
					for k := 1; k <= 2; k++ {
						s.Samples = append(s.Samples, brainplane.ArenaSample{At: smp.At.Add(time.Duration(k) * 5 * time.Second),
							Value: smp.Value + (next.Value-smp.Value)*float64(k)/3})
					}
				}
			}
		}
		out.Metrics = append(out.Metrics, s)
		if counter == nil && m.Name == "downstream_calls_total" && m.CallSlot != "" {
			c := s
			counter = &c
		}
	}
	if counter != nil {
		out.Metrics = append(out.Metrics, brainplane.ArenaMetricSeries{Name: "downstream_attempts_total", Service: counter.Service,
			CallSlot: counter.CallSlot, Attempt: "first", Samples: counter.Samples})
	}
	sort.SliceStable(out.Metrics, func(i, j int) bool {
		if out.Metrics[i].Name != out.Metrics[j].Name {
			return out.Metrics[i].Name < out.Metrics[j].Name
		}
		return out.Metrics[i].Service < out.Metrics[j].Service
	})

	return out
}

// raw5sRecord is the synthetic raw record of the 5 s view (EVALUATOR class):
// it carries FactoryCanaryRaw5s so a negative control can prove that no byte
// of it reaches the Brain partition.
func raw5sRecord() []byte {
	return []byte(`{"schema":"odys-synth.brain-metrics-5s","note":"SYNTHETIC raw 5 s record ` + FactoryCanaryRaw5s + `","series":[]}`)
}
