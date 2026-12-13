package brainview

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MetricInput is raw collector output: Prometheus series with their full
// label sets (including __name__) and samples in Prometheus lexical form.
type MetricInput struct {
	Capture Capture
	Series  []RawSeries
}

type RawSeries struct {
	Labels  map[string]string
	Samples []RawSample
}

type RawSample struct {
	At    time.Time
	Value string
}

// MetricSeries is a Brain-visible series. Each label is a named, typed field;
// there is no label map, so a scrape-added label (pod, instance, namespace,
// job) or any target/provider/fault label has nowhere to go.
type MetricSeries struct {
	Name          string   `json:"name"`
	Service       string   `json:"service"`
	Endpoint      string   `json:"endpoint,omitempty"`
	Status        string   `json:"status,omitempty"`
	CallSlot      string   `json:"call_slot,omitempty"`
	QueueSlot     string   `json:"queue_slot,omitempty"`
	DatastoreSlot string   `json:"datastore_slot,omitempty"`
	DatastoreKind string   `json:"kind,omitempty"`
	Op            string   `json:"op,omitempty"`
	Outcome       string   `json:"outcome,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	BucketLE      string   `json:"le,omitempty"`
	Samples       []Sample `json:"samples"`
}

// Sample is one observed value. A missing observation has no Sample; a
// present Sample with Value 0 is a genuine zero measurement.
type Sample struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

type labelRule struct {
	// identity labels drop the series when missing or invalid (mapping them
	// to a placeholder would merge distinct series).
	pattern *regexp.Regexp
	// closed labels map unknown values to "other".
	closedSet map[string]bool
}

var labelRules = map[string]labelRule{
	"service":        {pattern: serviceNamePattern},
	"endpoint":       {pattern: endpointPattern},
	"status":         {pattern: httpStatusPattern},
	"call_slot":      {pattern: callSlotPattern},
	"queue_slot":     {pattern: queueSlotPattern},
	"datastore_slot": {pattern: datastoreSlotPattern},
	"le":             {pattern: bucketBoundPattern},
	"kind":           {closedSet: datastoreKinds},
	"op":             {closedSet: datastoreOps},
	"outcome":        {closedSet: outcomes},
	"reason":         {closedSet: queueReasons},
}

// metricFamily is one catalogue family and its label set.
type metricFamily struct {
	labels    []string
	histogram bool
}

// metricFamilies is the frozen arena-node metric catalogue
// (internal/telemetry/metrics.go) with each family's label set. It is the
// FACTORY_72427B7 catalogue; BRAIN_5S extends it (brain5s.go).
var metricFamilies = map[string]metricFamily{
	"http_requests_total":            {labels: []string{"service", "endpoint", "status"}},
	"http_request_duration_seconds":  {labels: []string{"service", "endpoint"}, histogram: true},
	"downstream_calls_total":         {labels: []string{"service", "call_slot", "outcome"}},
	"downstream_duration_seconds":    {labels: []string{"service", "call_slot"}, histogram: true},
	"queue_depth":                    {labels: []string{"service", "queue_slot"}},
	"queue_depth_known":              {labels: []string{"service", "queue_slot"}},
	"queue_consume_duration_seconds": {labels: []string{"service", "queue_slot"}, histogram: true},
	"queue_poison_total":             {labels: []string{"service", "queue_slot", "reason"}},
	"queue_retry_total":              {labels: []string{"service", "queue_slot", "reason"}},
	"queue_dlq_publish_total":        {labels: []string{"service", "queue_slot", "outcome"}},
	"datastore_ops_total":            {labels: []string{"service", "datastore_slot", "kind", "op", "outcome"}},
	"datastore_duration_seconds":     {labels: []string{"service", "datastore_slot", "kind", "op"}, histogram: true},
	"datastore_object_size_bytes":    {labels: []string{"service", "datastore_slot", "kind", "op"}, histogram: true},
	"inflight_requests":              {labels: []string{"service"}},
	"shed_requests_total":            {labels: []string{"service", "endpoint"}},
}

// histogramSuffixes are the series a histogram family is exported as.
var histogramSuffixes = []string{"_bucket", "_sum", "_count"}

// MetricSeriesNames is every series name the metric plane projects, sorted:
// each plain family by its own name and each histogram family by its
// _bucket, _count and _sum components (a histogram's base name is never a
// series of its own). A collector selecting exactly these names can never
// drop a family the BrainView and dataset admission read (FC-P2-01).
func MetricSeriesNames() []string {
	names := make([]string, 0, len(metricFamilies)*len(histogramSuffixes))
	for name, fam := range metricFamilies {
		if !fam.histogram {
			names = append(names, name)

			continue
		}
		for _, suffix := range histogramSuffixes {
			names = append(names, name+suffix)
		}
	}
	sort.Strings(names)

	return names
}

// metricSchema resolves a full series name (including histogram suffixes)
// to the labels it may carry.
func metricSchema(name string) ([]string, bool) { return factoryRules.metricSchema(name) }

func (r projectionRules) metricSchema(name string) ([]string, bool) {
	if fam, ok := r.families[name]; ok && !fam.histogram {
		return fam.labels, true
	}
	for _, suffix := range histogramSuffixes {
		base, found := strings.CutSuffix(name, suffix)
		if !found {
			continue
		}
		fam, ok := r.families[base]
		if !ok || !fam.histogram {
			return nil, false
		}
		if suffix == "_bucket" {
			return append(append([]string(nil), fam.labels...), "le"), true
		}

		return fam.labels, true
	}

	return nil, false
}

func projectMetrics(series []RawSeries, w Window) []MetricSeries {
	out := make([]MetricSeries, 0, len(series))
	for _, rs := range series {
		if s, ok := projectSeries(rs, w); ok {
			out = append(out, s)
		}
	}
	sortSeries(out)

	return out
}

// projectSeries is the FACTORY_72427B7 series projection. Its families carry
// no attempt label, so the projected superset never has one to drop.
func projectSeries(rs RawSeries, w Window) (MetricSeries, bool) {
	s, ok := factoryRules.projectSeries(rs, w)
	if !ok {
		return MetricSeries{}, false
	}

	return s.factory(), true
}

// WorldScrapeJob is the one Prometheus scrape job whose series may enter the
// Brain's input view: the world's arena-node job
// (infra/arena-observability/configmap.yaml). ODYS's own telemetry is scraped
// by another job (odys-self) and its families are named odys_*.
const WorldScrapeJob = "arena-node"

// worldSeries reports whether a raw series may be projected at all: no other
// scrape job produced it (a job label, when present, is the world's), and its
// name is not an ODYS self-telemetry family (odys_*). The separation then
// holds even for an ODYS series that reuses a world family name and labels.
// A series without a job label was produced by no Prometheus scrape (Prometheus
// always attaches job): recorded and fixture inputs, which stay projectable.
func worldSeries(rs RawSeries) bool {
	if job, scraped := rs.Labels["job"]; scraped && job != WorldScrapeJob {
		return false
	}

	return !strings.HasPrefix(rs.Labels["__name__"], "odys_")
}

func (r projectionRules) projectSeries(rs RawSeries, w Window) (MetricSeries5s, bool) {
	if !worldSeries(rs) {
		return MetricSeries5s{}, false
	}
	name := rs.Labels["__name__"]
	labels, ok := r.metricSchema(name)
	if !ok {
		return MetricSeries5s{}, false
	}

	s := MetricSeries5s{Name: name}
	for _, key := range labels {
		value, ok := r.projectLabel(key, rs.Labels[key])
		if !ok {
			return MetricSeries5s{}, false
		}
		switch key {
		case "service":
			s.Service = value
		case "endpoint":
			s.Endpoint = value
		case "status":
			s.Status = value
		case "call_slot":
			s.CallSlot = value
		case "queue_slot":
			s.QueueSlot = value
		case "datastore_slot":
			s.DatastoreSlot = value
		case "kind":
			s.DatastoreKind = value
		case "op":
			s.Op = value
		case "outcome":
			s.Outcome = value
		case "reason":
			s.Reason = value
		case "attempt":
			s.Attempt = value
		case "le":
			s.BucketLE = value
		default:
			return MetricSeries5s{}, false
		}
	}

	s.Samples = make([]Sample, 0, len(rs.Samples))
	for _, raw := range rs.Samples {
		at := raw.At.UTC()
		if !w.contains(at) {
			continue
		}
		v, err := strconv.ParseFloat(raw.Value, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue // no measurement; never rendered as zero
		}
		s.Samples = append(s.Samples, Sample{At: at, Value: v})
	}
	if len(s.Samples) == 0 {
		return MetricSeries5s{}, false
	}
	sortSamples(s.Samples)

	return s, true
}

func projectLabel(key, value string) (string, bool) { return factoryRules.projectLabel(key, value) }

func (r projectionRules) projectLabel(key, value string) (string, bool) {
	rule, ok := r.labels[key]
	if !ok || value == "" {
		return "", false
	}
	if rule.closedSet != nil {
		return closed(value, rule.closedSet), true
	}
	if !rule.pattern.MatchString(value) {
		return "", false
	}

	return value, true
}

func sortSamples(xs []Sample) {
	sort.SliceStable(xs, func(i, j int) bool {
		if !xs[i].At.Equal(xs[j].At) {
			return xs[i].At.Before(xs[j].At)
		}

		return xs[i].Value < xs[j].Value
	})
}

func sortSeries(xs []MetricSeries) {
	sortedByKey(xs, func(a, b MetricSeries) int {
		if c := cmpString(a.Name, b.Name); c != 0 {
			return c
		}

		return cmpString(a.Service, b.Service)
	})
}
