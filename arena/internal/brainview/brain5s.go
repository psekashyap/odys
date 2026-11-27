package brainview

// DUAL-CADENCE CANDIDATE (not activated): two projection profiles.
//
//   - FACTORY_72427B7 is the 72427b7 BrainView exactly: Build, Marshal,
//     Validate and the BrainView type are unchanged, with c<n> call slots, no
//     attempt label, no derived family and no metric pre-roll. Every Factory
//     consumer (brain/brainview.json, live_evidence, dataset admission, the
//     Python evaluators, QUALIFY) reads only this profile.
//   - BRAIN_5S is the release-candidate rule set RC-1..RC-4b, built by
//     BuildBrain5s into its own type, BrainView5s, whose JSON shape is the
//     candidate's (window.metrics_from, metrics[].attempt). It is archived as
//     brain/brainview-5s.json for ODYS and read by no Factory consumer.
//
// The profiles share every projector; they differ only in projectionRules
// (the metric catalogue, the label rules and the call-slot grammar) and in
// the metric window.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"time"
)

// Profile names a BrainView projection profile.
type Profile string

const (
	// ProfileFactory72427B7 is the 72427b7 projection (Build).
	ProfileFactory72427B7 Profile = "FACTORY_72427B7"
	// ProfileBrain5S is the 5 s Brain-plane projection (BuildBrain5s).
	ProfileBrain5S Profile = "BRAIN_5S"
)

// MaxMetricPreroll bounds the BRAIN_5S metric pre-roll (RC-4): one 15 s
// feature window.
const MaxMetricPreroll = 15 * time.Second

// projectionRules is what a profile projects: its metric catalogue, its label
// rules and its call-slot grammar.
type projectionRules struct {
	families map[string]metricFamily
	// derived families are computed by the collector (not selected by name).
	derived  map[string]bool
	labels   map[string]labelRule
	callSlot *regexp.Regexp
}

var (
	// brain5sCallSlotPattern (RC-3) also admits the front-door routing calls
	// r<n> (internal/config/slots.go RoutingSlot): ordinals only, no target.
	brain5sCallSlotPattern = regexp.MustCompile(`^[cr][0-9]{1,4}$`)

	// attempts is the downstream_attempts_total attempt vocabulary
	// (internal/telemetry/metrics.go), RC-1.
	attempts = set("first", "retry")

	factoryRules = projectionRules{
		families: metricFamilies,
		derived:  map[string]bool{},
		labels:   labelRules,
		callSlot: callSlotPattern,
	}

	brain5sRules = func() projectionRules {
		families := make(map[string]metricFamily, len(metricFamilies)+2)
		for name, fam := range metricFamilies {
			families[name] = fam
		}
		// RC-1: retries per declared/routing call, closed attempt set.
		families["downstream_attempts_total"] = metricFamily{labels: []string{"service", "call_slot", "attempt"}}
		// RC-2: not an arena-node family. The collector reads it as
		// timestamp(inflight_requests), the time of the scrape each step
		// point was evaluated from (ScrapeTimestampQuery).
		families[scrapeTimestampFamily] = metricFamily{labels: []string{"service"}}

		labels := make(map[string]labelRule, len(labelRules)+1)
		for key, rule := range labelRules {
			labels[key] = rule
		}
		labels["call_slot"] = labelRule{pattern: brain5sCallSlotPattern}
		labels["attempt"] = labelRule{closedSet: attempts}

		return projectionRules{
			families: families,
			derived:  map[string]bool{scrapeTimestampFamily: true},
			labels:   labels,
			callSlot: brain5sCallSlotPattern,
		}
	}()
)

const scrapeTimestampFamily = "scrape_timestamp_seconds"

// seriesNames is every by-name series a profile selects, sorted (see
// MetricSeriesNames); derived families are never selected by name.
func (r projectionRules) seriesNames() []string {
	names := make([]string, 0, len(r.families)*len(histogramSuffixes))
	for name, fam := range r.families {
		if r.derived[name] {
			continue
		}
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

// Brain5sAddedSeriesNames is every by-name series BRAIN_5S selects that
// FACTORY_72427B7 does not (downstream_attempts_total), sorted. The Brain
// plane reads them with their own query, so the Factory selector stays the
// 72427b7 one byte for byte.
func Brain5sAddedSeriesNames() []string {
	factory := map[string]bool{}
	for _, n := range MetricSeriesNames() {
		factory[n] = true
	}
	var out []string
	for _, n := range brain5sRules.seriesNames() {
		if !factory[n] {
			out = append(out, n)
		}
	}

	return out
}

// ScrapeTimestampQuery (RC-2) reads, for every arena-node pod of a
// namespace, the timestamp of the scrape each step point was evaluated
// from, named scrape_timestamp_seconds (labels of inflight_requests, which
// every arena node exports once per service and pod).
func ScrapeTimestampQuery(namespace string) string {
	return fmt.Sprintf(`label_replace(timestamp(inflight_requests{namespace="%s"}), "__name__", "%s", "", "")`, namespace, scrapeTimestampFamily)
}

// Window5s is the BRAIN_5S window. MetricsFrom (RC-4) is the start of a
// bounded real metric pre-roll: the metric plane may hold samples in
// [MetricsFrom, End], so the first feature window has its counter history.
// Every other plane stays in [Start, End]. Absent on a view without one.
type Window5s struct {
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end"`
	MetricsFrom *time.Time `json:"metrics_from,omitempty"`
}

func (w Window5s) plain() Window { return Window{Start: w.Start, End: w.End} }

func (w Window5s) valid() bool {
	if !w.plain().valid() {
		return false
	}
	if w.MetricsFrom != nil {
		if w.MetricsFrom.After(w.Start) || w.Start.Sub(*w.MetricsFrom) > MaxMetricPreroll {
			return false
		}
	}

	return true
}

// metricWindow is the window metric samples may fall in.
func (w Window5s) metricWindow() Window {
	if w.MetricsFrom == nil {
		return w.plain()
	}

	return Window{Start: *w.MetricsFrom, End: w.End}
}

// PlaneCompleteness5s is a plane's completeness in a BRAIN_5S view. Only the
// metric plane's coverage may carry metrics_from (RC-4b).
type PlaneCompleteness5s struct {
	Status  PlaneStatus `json:"status"`
	Covered *Window5s   `json:"covered,omitempty"`
}

// Completeness5s is the BRAIN_5S completeness block.
type Completeness5s struct {
	Logs       PlaneCompleteness5s `json:"logs"`
	Metrics    PlaneCompleteness5s `json:"metrics"`
	Traces     PlaneCompleteness5s `json:"traces"`
	Kubernetes PlaneCompleteness5s `json:"kubernetes"`
}

// MetricSeries5s is a BRAIN_5S series: MetricSeries plus the RC-1 attempt
// label, in the candidate's field order.
type MetricSeries5s struct {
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
	Attempt       string   `json:"attempt,omitempty"`
	BucketLE      string   `json:"le,omitempty"`
	Samples       []Sample `json:"samples"`
}

// factory is the series as a FACTORY_72427B7 MetricSeries (no attempt).
func (s MetricSeries5s) factory() MetricSeries {
	return MetricSeries{
		Name: s.Name, Service: s.Service, Endpoint: s.Endpoint, Status: s.Status,
		CallSlot: s.CallSlot, QueueSlot: s.QueueSlot, DatastoreSlot: s.DatastoreSlot,
		DatastoreKind: s.DatastoreKind, Op: s.Op, Outcome: s.Outcome, Reason: s.Reason,
		BucketLE: s.BucketLE, Samples: s.Samples,
	}
}

func (s MetricSeries5s) labelValues() map[string]string {
	values := s.factory().labelValues()
	values["attempt"] = s.Attempt

	return values
}

// BrainView5s is the BRAIN_5S view: everything the Brain may see for one
// observation window at the genuine 5 s capture step. Same schema version
// and shape as the release candidate's view.
type BrainView5s struct {
	SchemaVersion string           `json:"schema_version"`
	Window        Window5s         `json:"window"`
	Completeness  Completeness5s   `json:"completeness"`
	Logs          []LogRecord      `json:"logs"`
	Metrics       []MetricSeries5s `json:"metrics"`
	Traces        []Span           `json:"traces"`
	Kubernetes    KubernetesView   `json:"kubernetes"`
}

func completeness5s(pc PlaneCompleteness, metricsFrom *time.Time) PlaneCompleteness5s {
	out := PlaneCompleteness5s{Status: pc.Status}
	if pc.Covered != nil {
		out.Covered = &Window5s{Start: pc.Covered.Start, End: pc.Covered.End}
		if pc.Status == PlaneComplete && metricsFrom != nil {
			from := *metricsFrom
			out.Covered.MetricsFrom = &from
		}
	}

	return out
}

func (pc PlaneCompleteness5s) plain() PlaneCompleteness {
	out := PlaneCompleteness{Status: pc.Status}
	if pc.Covered != nil {
		w := pc.Covered.plain()
		out.Covered = &w
	}

	return out
}

// BuildBrain5s constructs the BRAIN_5S view of one window. metricsFrom, when
// set, is the bounded metric pre-roll start (at most MaxMetricPreroll before
// the window start). The metric plane is expected to be the 5 s capture
// (with the attempts family and the scrape-timestamp read); every other plane
// is the same raw input the FACTORY_72427B7 view is built from.
func BuildBrain5s(in Input, metricsFrom *time.Time) (BrainView5s, error) {
	if !in.Window.valid() {
		return BrainView5s{}, fmt.Errorf("%w: window must have start < end", ErrInvalidInput)
	}
	w := Window5s{Start: in.Window.Start.UTC(), End: in.Window.End.UTC()}
	if metricsFrom != nil {
		from := metricsFrom.UTC()
		w.MetricsFrom = &from
	}
	if !w.valid() {
		return BrainView5s{}, fmt.Errorf("%w: metric pre-roll must start at most %s before the window", ErrInvalidInput, MaxMetricPreroll)
	}
	plain := w.plain()

	logs, err := planeCompleteness("logs", in.Logs.Capture, plain, len(in.Logs.Lines))
	if err != nil {
		return BrainView5s{}, err
	}
	metrics, err := planeCompleteness("metrics", in.Metrics.Capture, plain, len(in.Metrics.Series))
	if err != nil {
		return BrainView5s{}, err
	}
	traces, err := planeCompleteness("traces", in.Traces.Capture, plain, len(in.Traces.Spans))
	if err != nil {
		return BrainView5s{}, err
	}
	kube, err := planeCompleteness("kubernetes", in.Kubernetes.Capture, plain, len(in.Kubernetes.Objects))
	if err != nil {
		return BrainView5s{}, err
	}

	return BrainView5s{
		SchemaVersion: SchemaVersion,
		Window:        w,
		Completeness: Completeness5s{
			Logs:       completeness5s(logs, nil),
			Metrics:    completeness5s(metrics, w.MetricsFrom),
			Traces:     completeness5s(traces, nil),
			Kubernetes: completeness5s(kube, nil),
		},
		Logs:       projectLogsWith(brain5sRules.callSlot, in.Logs.Lines, plain),
		Metrics:    projectMetrics5s(in.Metrics.Series, w.metricWindow()),
		Traces:     projectSpansWith(brain5sRules.callSlot, in.Traces.Spans, plain),
		Kubernetes: projectKubernetes(in.Kubernetes.Objects, plain),
	}, nil
}

func projectMetrics5s(series []RawSeries, w Window) []MetricSeries5s {
	out := make([]MetricSeries5s, 0, len(series))
	for _, rs := range series {
		if s, ok := brain5sRules.projectSeries(rs, w); ok {
			out = append(out, s)
		}
	}
	sortSeries5s(out)

	return out
}

func sortSeries5s(xs []MetricSeries5s) {
	sortedByKey(xs, func(a, b MetricSeries5s) int {
		if c := cmpString(a.Name, b.Name); c != 0 {
			return c
		}

		return cmpString(a.Service, b.Service)
	})
}

// Validate re-checks every value of a BRAIN_5S view against the BRAIN_5S
// rules, exactly as BrainView.Validate does for FACTORY_72427B7, plus the
// pre-roll rules: metrics_from within MaxMetricPreroll, only on the metric
// plane's coverage, and metric samples in [metrics_from, end].
func (v BrainView5s) Validate() error {
	var errs []string
	bad := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if v.SchemaVersion != SchemaVersion {
		bad("schema_version %q", v.SchemaVersion)
	}
	if !v.Window.valid() {
		bad("window")
	}
	c := v.Completeness
	for name, pc := range map[string]PlaneCompleteness5s{"logs": c.Logs, "traces": c.Traces, "kubernetes": c.Kubernetes} {
		if pc.Covered != nil && pc.Covered.MetricsFrom != nil {
			bad("%s: coverage carries metrics_from", name)
		}
	}
	if mc := c.Metrics.Covered; mc != nil && mc.MetricsFrom != nil &&
		(v.Window.MetricsFrom == nil || !mc.MetricsFrom.Equal(*v.Window.MetricsFrom)) {
		bad("metrics: coverage metrics_from is not the window's")
	}
	base := BrainView{
		SchemaVersion: v.SchemaVersion,
		Window:        v.Window.plain(),
		Completeness: Completeness{
			Logs: c.Logs.plain(), Metrics: c.Metrics.plain(), Traces: c.Traces.plain(), Kubernetes: c.Kubernetes.plain(),
		},
		Logs:       v.Logs,
		Traces:     v.Traces,
		Kubernetes: v.Kubernetes,
	}
	base.validatePlanes(bad, brain5sRules, base.Window, len(v.Metrics))
	for i, s := range v.Metrics {
		validateSeries(bad, brain5sRules, i, s.Name, s.labelValues(), s.Samples, v.Window.metricWindow())
	}
	base.validateTracesAndKubernetes(bad, brain5sRules)

	if len(errs) > 0 {
		return fmt.Errorf("%w: %v", ErrInvalidView, errs)
	}

	return nil
}

// MarshalBrain5s is the canonical BRAIN_5S serialization (the same encoding
// rules as Marshal). It refuses a view that fails Validate.
func MarshalBrain5s(v BrainView5s) ([]byte, error) {
	if err := v.Validate(); err != nil {
		return nil, err
	}
	out := v
	out.Logs = append([]LogRecord{}, v.Logs...)
	out.Metrics = make([]MetricSeries5s, 0, len(v.Metrics))
	for _, s := range v.Metrics {
		s.Samples = append([]Sample{}, s.Samples...)
		sortSamples(s.Samples)
		out.Metrics = append(out.Metrics, s)
	}
	out.Traces = append([]Span{}, v.Traces...)
	out.Kubernetes = v.Kubernetes.canonical()
	sortLogs(out.Logs)
	sortSeries5s(out.Metrics)
	sortSpans(out.Traces)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// DecodeBrain5s strictly decodes canonical BRAIN_5S bytes: unknown keys, a
// non-canonical encoding or an invalid value are refused.
func DecodeBrain5s(data []byte) (BrainView5s, error) {
	var v BrainView5s
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return BrainView5s{}, fmt.Errorf("%w: %v", ErrInvalidView, err)
	}
	if dec.More() {
		return BrainView5s{}, fmt.Errorf("%w: trailing data", ErrInvalidView)
	}
	again, err := MarshalBrain5s(v)
	if err != nil {
		return BrainView5s{}, err
	}
	if !bytes.Equal(again, data) {
		return BrainView5s{}, fmt.Errorf("%w: not the canonical BRAIN_5S encoding", ErrInvalidView)
	}

	return v, nil
}
