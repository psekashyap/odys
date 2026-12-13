package brainplane

import (
	"math"
	"sort"
	"strconv"
)

// Every value derived here is computed from one Brain episode alone. Nothing
// in this file may consult evaluator data, and each derivation is named in
// the response's source.derivation so a reader can recompute it.

const (
	DerivationTopology = "observed service graph: edge parent(span).service -> span.service for every span whose parent belongs to another service; " +
		"per-step span and ERROR-status counts binned by span start"
	DerivationHealth = "per service and capture step: rps = sum(increase(http_requests_total))/step; error_ratio = increase(status 5xx)/increase(all); " +
		"p95 = linear histogram_quantile(0.95) over increase(http_request_duration_seconds_bucket); null where undefined; " +
		"a sample belongs to step i when it lies at or before i*step by less than 1 ms (millisecond sample timestamps)"
	DerivationQuality = "plane completeness as captured; per-series sample count vs the steps whose millisecond sample time lies inside the window, " +
		"step conformance and coverage; span parent resolution"
)

// Sample-to-step attribution. Arena's metric plane is a Prometheus range
// query: Prometheus evaluates at start + k*step and keeps timestamps as
// integer milliseconds, so arena's sample instants are the window start
// plus k*step truncated to the millisecond (brainview keeps a sample only
// when it lies inside the window). A window start with sub-millisecond
// digits (every genuine capture) therefore puts every sample the same
// phase, less than 1 ms, BEFORE its step, and the step-0 sample before the
// window start, outside the view. A sample is attributed to step i when
// i*step - t lies in [-gridEpsS, sampleResolutionS): the latest instant at
// or before the step (Prometheus lookback semantics) within exactly the
// truncation error, never later than the step beyond float rounding.
const (
	// sampleResolutionS is the timestamp resolution of a metric sample
	// (Prometheus: integer milliseconds); the truncation error is in
	// [0, 1 ms).
	sampleResolutionS = 1e-3
	// gridEpsS absorbs float64 rounding of window-relative seconds (an
	// exact grid time is exact in nanoseconds; seconds since the window
	// start below 1e6 s carry about 1e-10 s of rounding).
	gridEpsS = 1e-6
	// phaseEpsS separates a sample phase from none: capture instants are
	// whole nanoseconds, so a real phase is at least 1 ns, while float64
	// rounding of window-relative seconds stays below 1e-12 s.
	phaseEpsS = 5e-10
)

// stepOf returns the step a sample at window-relative time t belongs to.
// A BRAIN_5S window's metric pre-roll adds the steps -preSteps(w)..-1
// before the window start (their samples only serve as the counter history
// of step 0); every other window has none, so the rule is unchanged.
func stepOf(t float64, w Window, n int) (int, bool) {
	i := int(math.Round(t / w.StepS))
	if d := float64(i)*w.StepS - t; i < -preSteps(w) || i >= n || d < -gridEpsS || d >= sampleResolutionS {
		return 0, false
	}

	return i, true
}

// preSteps is the number of whole steps of the window's metric pre-roll
// (0 without one).
func preSteps(w Window) int {
	if w.MetricsFromS >= 0 || !(w.StepS > 0) {
		return 0
	}

	return int(math.Floor(-w.MetricsFromS/w.StepS + gridEpsS))
}

// samplePhase returns the episode's sample phase: the common lead of every
// metric sample before its step (0 when samples sit on the step grid), and
// whether one phase (within phaseEpsS) holds for every sample. No sample,
// or samples off the step lattice or with differing phases, is not one
// phase.
func samplePhase(w Window, metrics []MetricSeries) (float64, bool) {
	n := bins(w)
	phase, seen := 0.0, false
	for _, m := range metrics {
		for _, s := range m.Samples {
			i, ok := stepOf(s.TS, w, n)
			if !ok {
				return 0, false
			}
			d := float64(i)*w.StepS - s.TS
			if seen && math.Abs(d-phase) > phaseEpsS {
				return 0, false
			}
			phase, seen = d, true
		}
	}

	return phase, seen
}

// expectedSamples is the number of steps whose sample instant (the step
// minus the episode's phase) lies inside the metric window
// [metrics_from, duration] (the window itself without a pre-roll). With a
// phase the first step's sample precedes the metric window start and is not
// expected. Without one consistent phase every step is expected (the count
// is never lowered on uncertain evidence).
func expectedSamples(w Window, metrics []MetricSeries) int {
	n := bins(w) + preSteps(w)
	if phase, ok := samplePhase(w, metrics); ok && phase > phaseEpsS {
		return n - 1
	}

	return n
}

// Topology is the observed dependency graph of one episode.
type Topology struct {
	StepS float64        `json:"step_s"`
	Bins  int            `json:"bins"`
	Nodes []TopologyNode `json:"nodes"`
	Edges []TopologyEdge `json:"edges"`
}

// TopologyNode is one observed service. Slots are opaque local slot ids; the
// Brain plane never learns which dependency a slot points to.
type TopologyNode struct {
	Service        string   `json:"service"`
	Role           string   `json:"role,omitempty"`
	Spans          int      `json:"spans"`
	ErrorSpans     int      `json:"error_spans"`
	CallSlots      []string `json:"call_slots"`
	QueueSlots     []string `json:"queue_slots"`
	DatastoreSlots []string `json:"datastore_slots"`
}

// TopologyEdge is one observed caller -> callee relation.
type TopologyEdge struct {
	From       string   `json:"from"`
	To         string   `json:"to"`
	Spans      int      `json:"spans"`
	ErrorSpans int      `json:"error_spans"`
	P95MS      *float64 `json:"p95_ms"`
	BinSpans   []int    `json:"bin_spans"`
	BinErrors  []int    `json:"bin_errors"`
}

func bins(w Window) int { return int(math.Floor(w.DurationS/w.StepS)) + 1 }

func binOf(t float64, w Window) int {
	b := int(math.Floor(t / w.StepS))
	if b < 0 {
		return 0
	}
	if n := bins(w); b >= n {
		return n - 1
	}

	return b
}

// DeriveTopology builds the observed graph from the trace plane, with node
// roles from the log plane and slot badges from every plane.
func DeriveTopology(ep Episode) Topology { return deriveWhole(ep).topology() }

// deriveWhole feeds an in-memory episode to the streaming deriver, spans
// grouped by trace as the chunked store feeds them.
func deriveWhole(ep Episode) *deriver {
	d := newDeriver(ep.Window)
	for _, m := range ep.Metrics {
		d.metric(m)
	}
	for _, l := range ep.Logs {
		d.log(l)
	}
	idx := make([]int, len(ep.Spans))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return ep.Spans[idx[a]].TraceID < ep.Spans[idx[b]].TraceID })
	var group []Span
	for _, i := range idx {
		if len(group) > 0 && group[0].TraceID != ep.Spans[i].TraceID {
			d.trace(group)
			group = group[:0]
		}
		group = append(group, ep.Spans[i])
	}
	if len(group) > 0 {
		d.trace(group)
	}
	d.k8s += len(ep.Kubernetes.Pods) + len(ep.Kubernetes.Deployments) + len(ep.Kubernetes.Events)

	return d
}

// deriver accumulates every derivation with state bounded by the number of
// services, edges and metric series (plus one float per edge span for the
// exact edge p95), never by the number of log records or traces.
type deriver struct {
	w         Window
	nb        int
	nodes     map[string]*TopologyNode
	slots     map[string]map[string]bool
	roleVotes map[string]map[string]int
	edges     map[[2]string]*edgeAcc
	metrics   []MetricSeries
	logs      int
	spans     int
	traces    int
	orphans   int
	k8s       int
}

type edgeAcc struct {
	e    TopologyEdge
	durs []float64
}

func newDeriver(w Window) *deriver {
	return &deriver{w: w, nb: bins(w), nodes: map[string]*TopologyNode{}, slots: map[string]map[string]bool{},
		roleVotes: map[string]map[string]int{}, edges: map[[2]string]*edgeAcc{}}
}

func (d *deriver) node(svc string) *TopologyNode {
	n, ok := d.nodes[svc]
	if !ok {
		n = &TopologyNode{Service: svc, CallSlots: []string{}, QueueSlots: []string{}, DatastoreSlots: []string{}}
		d.nodes[svc] = n
	}

	return n
}

func (d *deriver) addSlot(svc string, slots ...string) {
	for _, slot := range slots {
		if slot == "" {
			continue
		}
		if d.slots[svc] == nil {
			d.slots[svc] = map[string]bool{}
		}
		d.slots[svc][slot] = true
	}
}

func (d *deriver) metric(m MetricSeries) {
	d.node(m.Service)
	d.addSlot(m.Service, m.CallSlot, m.QueueSlot, m.DatastoreSlot)
	d.metrics = append(d.metrics, m)
}

func (d *deriver) log(l LogRecord) {
	d.logs++
	d.node(l.Service)
	d.addSlot(l.Service, l.CallSlot, l.QueueSlot, l.DatastoreSlot)
	if l.Role != "" && l.Role != otherValue {
		if d.roleVotes[l.Service] == nil {
			d.roleVotes[l.Service] = map[string]int{}
		}
		d.roleVotes[l.Service][l.Role]++
	}
}

// trace takes every span of one trace (and of no other).
func (d *deriver) trace(spans []Span) {
	d.traces++
	d.spans += len(spans)
	byID := make(map[string]*Span, len(spans))
	for i := range spans {
		byID[spans[i].SpanID] = &spans[i]
	}
	for _, s := range spans {
		n := d.node(s.Service)
		n.Spans++
		if s.Status == "ERROR" {
			n.ErrorSpans++
		}
		d.addSlot(s.Service, s.CallSlot, s.QueueSlot, s.DatastoreSlot)
		if s.ParentSpanID == "" {
			continue
		}
		p, ok := byID[s.ParentSpanID]
		if !ok {
			d.orphans++
			continue
		}
		if p.Service == s.Service {
			continue
		}
		k := [2]string{p.Service, s.Service}
		a, ok := d.edges[k]
		if !ok {
			a = &edgeAcc{e: TopologyEdge{From: p.Service, To: s.Service, BinSpans: make([]int, d.nb), BinErrors: make([]int, d.nb)}}
			d.edges[k] = a
		}
		b := binOf(s.StartS, d.w)
		a.e.Spans++
		a.e.BinSpans[b]++
		if s.Status == "ERROR" {
			a.e.ErrorSpans++
			a.e.BinErrors[b]++
		}
		a.durs = append(a.durs, (s.EndS-s.StartS)*1000)
	}
}

func (d *deriver) topology() Topology {
	out := Topology{StepS: d.w.StepS, Bins: d.nb, Nodes: []TopologyNode{}, Edges: []TopologyEdge{}}
	for svc, n := range d.nodes {
		best, bestN := "", 0
		for r, c := range d.roleVotes[svc] {
			if c > bestN || (c == bestN && r < best) {
				best, bestN = r, c
			}
		}
		n.Role = best
		n.CallSlots, n.QueueSlots, n.DatastoreSlots = []string{}, []string{}, []string{}
		for s := range d.slots[svc] {
			switch s[0] {
			case 'c':
				n.CallSlots = append(n.CallSlots, s)
			case 'q':
				n.QueueSlots = append(n.QueueSlots, s)
			case 'd':
				n.DatastoreSlots = append(n.DatastoreSlots, s)
			}
		}
		sortSlots(n.CallSlots)
		sortSlots(n.QueueSlots)
		sortSlots(n.DatastoreSlots)
		out.Nodes = append(out.Nodes, *n)
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return out.Nodes[i].Service < out.Nodes[j].Service })
	for _, a := range d.edges {
		e := a.e
		if len(a.durs) > 0 {
			durs := append([]float64(nil), a.durs...)
			sort.Float64s(durs)
			p := quantileSorted(durs, 0.95)
			e.P95MS = &p
		}
		out.Edges = append(out.Edges, e)
	}
	sort.Slice(out.Edges, func(i, j int) bool {
		if out.Edges[i].From != out.Edges[j].From {
			return out.Edges[i].From < out.Edges[j].From
		}

		return out.Edges[i].To < out.Edges[j].To
	})

	return out
}

func sortSlots(s []string) {
	sort.Slice(s, func(i, j int) bool {
		a, _ := strconv.Atoi(s[i][1:])
		b, _ := strconv.Atoi(s[j][1:])

		return a < b
	})
}

func quantileSorted(xs []float64, q float64) float64 {
	if len(xs) == 1 {
		return xs[0]
	}
	pos := q * float64(len(xs)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))

	return xs[lo] + (xs[hi]-xs[lo])*(pos-float64(lo))
}

// Health is the per-service request health of one episode on the capture
// step grid. Arrays align with TS; nil marks an undefined value (no prior
// sample, no requests, or no histogram data), never an interpolation.
type Health struct {
	StepS    float64         `json:"step_s"`
	TS       []float64       `json:"t_s"`
	Services []ServiceHealth `json:"services"`
}

// ServiceHealth is one service's derived request health.
type ServiceHealth struct {
	Service    string     `json:"service"`
	RPS        []*float64 `json:"rps"`
	ErrorRatio []*float64 `json:"error_ratio"`
	P95MS      []*float64 `json:"p95_ms"`
}

// DeriveHealth derives request rate, 5xx ratio and p95 latency per service
// from the counter and histogram series of the metric plane.
func DeriveHealth(ep Episode) Health { return healthOf(ep.Window, ep.Metrics) }

func healthOf(w Window, metrics []MetricSeries) Health { return healthBy(w, metrics, stepOf) }

// stepFunc attributes a window-relative sample time to a step.
type stepFunc func(t float64, w Window, n int) (int, bool)

func healthBy(w Window, metrics []MetricSeries, step stepFunc) Health {
	n := bins(w)
	ts := make([]float64, n)
	for i := range ts {
		ts[i] = float64(i) * w.StepS
	}
	idx := func(t float64) (int, bool) { return step(t, w, n) }
	// increments returns per-bin counter increases (NaN where undefined),
	// treating a decrease as a counter reset.
	increments := func(m MetricSeries) []float64 {
		inc := make([]float64, n)
		for i := range inc {
			inc[i] = math.NaN()
		}
		prev, prevOK := 0.0, false
		prevI := -2
		for _, s := range m.Samples {
			i, ok := idx(s.TS)
			if !ok {
				prevOK = false
				continue
			}
			// a pre-roll step (i < 0) only provides step 0's prior sample
			if prevOK && prevI == i-1 && i >= 0 {
				d := s.V - prev
				if d < 0 {
					d = s.V
				}
				inc[i] = d
			}
			prev, prevOK, prevI = s.V, true, i
		}

		return inc
	}

	type acc struct {
		total, errors []float64
		buckets       map[float64][]float64
	}
	per := map[string]*acc{}
	get := func(svc string) *acc {
		a, ok := per[svc]
		if !ok {
			a = &acc{total: nanSlice(n), errors: nanSlice(n), buckets: map[float64][]float64{}}
			per[svc] = a
		}

		return a
	}
	for _, m := range metrics {
		switch m.Name {
		case "http_requests_total":
			a := get(m.Service)
			inc := increments(m)
			isErr := len(m.Status) == 3 && m.Status[0] == '5'
			for i, v := range inc {
				if math.IsNaN(v) {
					continue
				}
				a.total[i] = addNaN(a.total[i], v)
				if isErr {
					a.errors[i] = addNaN(a.errors[i], v)
				} else if math.IsNaN(a.errors[i]) {
					a.errors[i] = 0
				}
			}
		case "http_request_duration_seconds_bucket":
			le := math.Inf(1)
			if m.LE != "+Inf" {
				v, err := strconv.ParseFloat(m.LE, 64)
				if err != nil {
					continue
				}
				le = v
			}
			a := get(m.Service)
			if a.buckets[le] == nil {
				a.buckets[le] = nanSlice(n)
			}
			for i, v := range increments(m) {
				if !math.IsNaN(v) {
					a.buckets[le][i] = addNaN(a.buckets[le][i], v)
				}
			}
		}
	}

	out := Health{StepS: w.StepS, TS: ts, Services: []ServiceHealth{}}
	for svc, a := range per {
		sh := ServiceHealth{Service: svc, RPS: make([]*float64, n), ErrorRatio: make([]*float64, n), P95MS: make([]*float64, n)}
		les := make([]float64, 0, len(a.buckets))
		for le := range a.buckets {
			les = append(les, le)
		}
		sort.Float64s(les)
		for i := 0; i < n; i++ {
			if t := a.total[i]; !math.IsNaN(t) {
				rps := t / w.StepS
				sh.RPS[i] = &rps
				if t > 0 && !math.IsNaN(a.errors[i]) {
					r := a.errors[i] / t
					sh.ErrorRatio[i] = &r
				}
			}
			if q, ok := histogramQuantile(0.95, les, a.buckets, i); ok {
				ms := q * 1000
				sh.P95MS[i] = &ms
			}
		}
		out.Services = append(out.Services, sh)
	}
	sort.Slice(out.Services, func(i, j int) bool { return out.Services[i].Service < out.Services[j].Service })

	return out
}

func nanSlice(n int) []float64 {
	s := make([]float64, n)
	for i := range s {
		s[i] = math.NaN()
	}

	return s
}

func addNaN(a, b float64) float64 {
	if math.IsNaN(a) {
		return b
	}

	return a + b
}

// histogramQuantile follows Prometheus histogram_quantile: linear
// interpolation inside the bucket that crosses the rank; the +Inf bucket
// yields the highest finite bound.
func histogramQuantile(q float64, les []float64, buckets map[float64][]float64, i int) (float64, bool) {
	if len(les) < 2 || !math.IsInf(les[len(les)-1], 1) {
		return 0, false
	}
	total := buckets[les[len(les)-1]][i]
	if math.IsNaN(total) || total <= 0 {
		return 0, false
	}
	rank := q * total
	prevLE, prevCount := 0.0, 0.0
	for _, le := range les {
		c := buckets[le][i]
		if math.IsNaN(c) {
			return 0, false
		}
		if c >= rank {
			if math.IsInf(le, 1) {
				return prevLE, true
			}
			if c == prevCount {
				return le, true
			}

			return prevLE + (le-prevLE)*(rank-prevCount)/(c-prevCount), true
		}
		prevLE, prevCount = le, c
	}

	return prevLE, true
}

// Quality is the Brain-input quality of one episode: the genuine measure of
// what a future model would receive. It is not a model metric.
type Quality struct {
	Window          Window          `json:"window"`
	Completeness    Completeness    `json:"completeness"`
	ExpectedSamples int             `json:"expected_samples_per_series"`
	Series          int             `json:"series"`
	SeriesComplete  int             `json:"series_complete"`
	SeriesWithGaps  int             `json:"series_with_gaps"`
	StepConformant  int             `json:"series_step_conformant"`
	Families        []FamilyQuality `json:"families"`
	LogRecords      int             `json:"log_records"`
	Spans           int             `json:"spans"`
	Traces          int             `json:"traces"`
	OrphanSpans     int             `json:"orphan_spans"`
	K8sObjects      int             `json:"kubernetes_objects"`
}

// FamilyQuality summarizes one metric family's coverage.
type FamilyQuality struct {
	Family         string  `json:"family"`
	Series         int     `json:"series"`
	SeriesComplete int     `json:"series_complete"`
	MinCoverage    float64 `json:"min_coverage"`
}

// DeriveQuality computes input completeness and conformance measures.
func DeriveQuality(ep Episode) Quality { return deriveWhole(ep).quality(ep.Completeness) }

func (d *deriver) quality(c Completeness) Quality {
	return d.qualityBy(c, expectedSamples(d.w, d.metrics), stepOf)
}

// qualityBy measures every series against expected samples, a series
// conforming only when its spacing is the step and step attributes every
// sample.
func (d *deriver) qualityBy(c Completeness, expected int, step stepFunc) Quality {
	n := bins(d.w)
	q := Quality{Window: d.w, Completeness: c, ExpectedSamples: expected, Families: []FamilyQuality{}}
	fam := map[string]*FamilyQuality{}
	for _, m := range d.metrics {
		q.Series++
		f, _ := seriesFamily(m.Name)
		fq, ok := fam[f]
		if !ok {
			fq = &FamilyQuality{Family: f, MinCoverage: 1}
			fam[f] = fq
		}
		fq.Series++
		conform := true
		for j := 1; j < len(m.Samples); j++ {
			if math.Abs(m.Samples[j].TS-m.Samples[j-1].TS-d.w.StepS) > 1e-6 {
				conform = false
			}
		}
		for _, s := range m.Samples {
			if _, ok := step(s.TS, d.w, n); !ok {
				conform = false
			}
		}
		if conform {
			q.StepConformant++
		}
		cov := float64(len(m.Samples)) / float64(expected)
		if cov > 1 {
			cov = 1
		}
		if cov < fq.MinCoverage {
			fq.MinCoverage = cov
		}
		if len(m.Samples) >= expected && conform {
			q.SeriesComplete++
			fq.SeriesComplete++
		} else {
			q.SeriesWithGaps++
		}
	}
	for _, f := range fam {
		q.Families = append(q.Families, *f)
	}
	sort.Slice(q.Families, func(i, j int) bool { return q.Families[i].Family < q.Families[j].Family })
	q.LogRecords = d.logs
	q.Spans = d.spans
	q.Traces = d.traces
	q.OrphanSpans = d.orphans
	q.K8sObjects = d.k8s

	return q
}
