package brainplane

// This file is the independent ODYS mirror of the arena.brainview.v1
// serialization (arena/internal/brainview): the absolute-time structs field
// for field, arena's Validate rules, its canonical sort orders and its
// encoding, so an archived brain/brainview.json can be verified byte for
// byte without importing arena's internal packages. Projection to the
// window-relative Brain episode lives at the end (chunked: chunked.go).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	// ErrArenaViewSchema: the member names a schema other than arena.brainview.v1.
	ErrArenaViewSchema = errors.New("brainplane: unsupported brainview schema")
	// ErrArenaViewInvalid: the member fails strict decoding, arena's
	// Validate rules or byte canonicality.
	ErrArenaViewInvalid = errors.New("brainplane: brainview rejected")
	// ErrStepIrregular: metric samples are not on the projection step grid.
	ErrStepIrregular = errors.New("brainplane: metric samples are not on the projection's step grid (15 s, or 5 s for BRAIN_5S)")
)

// StepS is the BrainView metric step every exported episode must use.
const StepS = 15.0

// ArenaView mirrors brainview.BrainView.
type ArenaView struct {
	SchemaVersion string              `json:"schema_version"`
	Window        ArenaWindow         `json:"window"`
	Completeness  ArenaCompleteness   `json:"completeness"`
	Logs          []ArenaLogRecord    `json:"logs"`
	Metrics       []ArenaMetricSeries `json:"metrics"`
	Traces        []ArenaSpan         `json:"traces"`
	Kubernetes    ArenaKubernetesView `json:"kubernetes"`
}

// ArenaWindow mirrors brainview.Window. MetricsFrom exists only in the
// release-candidate shape (RC-4, see ViewShape); a 72427b7 view never has it.
type ArenaWindow struct {
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end"`
	MetricsFrom *time.Time `json:"metrics_from,omitempty"`
}

func (w ArenaWindow) valid() bool { return !w.Start.IsZero() && w.End.After(w.Start) }

// validRC is the release candidate's Window.valid: a metric pre-roll, when
// present, starts at most MaxMetricPreroll before Start and not after it.
func (w ArenaWindow) validRC() bool {
	if !w.valid() {
		return false
	}
	if w.MetricsFrom != nil && (w.MetricsFrom.After(w.Start) || w.Start.Sub(*w.MetricsFrom) > MaxMetricPreroll) {
		return false
	}

	return true
}

// metricWindowRC is the release candidate's metricWindow: metric samples may
// lie in [MetricsFrom, End]; every other plane stays in [Start, End].
func (w ArenaWindow) metricWindowRC() ArenaWindow {
	if w.MetricsFrom == nil {
		return ArenaWindow{Start: w.Start, End: w.End}
	}

	return ArenaWindow{Start: *w.MetricsFrom, End: w.End}
}

func (w ArenaWindow) contains(t time.Time) bool { return !t.Before(w.Start) && !t.After(w.End) }

// ArenaPlaneCompleteness mirrors brainview.PlaneCompleteness.
type ArenaPlaneCompleteness struct {
	Status  PlaneStatus  `json:"status"`
	Covered *ArenaWindow `json:"covered,omitempty"`
}

// ArenaCompleteness mirrors brainview.Completeness.
type ArenaCompleteness struct {
	Logs       ArenaPlaneCompleteness `json:"logs"`
	Metrics    ArenaPlaneCompleteness `json:"metrics"`
	Traces     ArenaPlaneCompleteness `json:"traces"`
	Kubernetes ArenaPlaneCompleteness `json:"kubernetes"`
}

// ArenaLogRecord mirrors brainview.LogRecord.
type ArenaLogRecord struct {
	At            time.Time `json:"at"`
	Event         string    `json:"event"`
	Service       string    `json:"service"`
	Role          string    `json:"role,omitempty"`
	RequestID     string    `json:"request_id,omitempty"`
	TraceID       string    `json:"trace_id,omitempty"`
	SpanID        string    `json:"span_id,omitempty"`
	OrderID       string    `json:"order_id,omitempty"`
	EventID       string    `json:"event_id,omitempty"`
	DecisionID    string    `json:"decision_id,omitempty"`
	Endpoint      string    `json:"endpoint,omitempty"`
	Status        *int      `json:"status,omitempty"`
	Degraded      *bool     `json:"degraded,omitempty"`
	Outcome       string    `json:"outcome,omitempty"`
	Required      *bool     `json:"required,omitempty"`
	Attempt       *int      `json:"attempt,omitempty"`
	LatencyMS     *float64  `json:"latency_ms,omitempty"`
	CallSlot      string    `json:"call_slot,omitempty"`
	QueueSlot     string    `json:"queue_slot,omitempty"`
	DatastoreSlot string    `json:"datastore_slot,omitempty"`
	DatastoreKind string    `json:"kind,omitempty"`
	Op            string    `json:"op,omitempty"`
}

// ArenaMetricSeries mirrors brainview.MetricSeries.
type ArenaMetricSeries struct {
	Name          string        `json:"name"`
	Service       string        `json:"service"`
	Endpoint      string        `json:"endpoint,omitempty"`
	Status        string        `json:"status,omitempty"`
	CallSlot      string        `json:"call_slot,omitempty"`
	QueueSlot     string        `json:"queue_slot,omitempty"`
	DatastoreSlot string        `json:"datastore_slot,omitempty"`
	DatastoreKind string        `json:"kind,omitempty"`
	Op            string        `json:"op,omitempty"`
	Outcome       string        `json:"outcome,omitempty"`
	Reason        string        `json:"reason,omitempty"`
	Attempt       string        `json:"attempt,omitempty"` // release-candidate shape only (RC-1)
	BucketLE      string        `json:"le,omitempty"`
	Samples       []ArenaSample `json:"samples"`
}

// ArenaSample mirrors brainview.Sample.
type ArenaSample struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// ArenaSpan mirrors brainview.Span.
type ArenaSpan struct {
	TraceID         string    `json:"trace_id"`
	SpanID          string    `json:"span_id"`
	ParentSpanID    string    `json:"parent_span_id,omitempty"`
	Service         string    `json:"service"`
	Name            string    `json:"name"`
	Kind            string    `json:"kind"`
	Start           time.Time `json:"start"`
	End             time.Time `json:"end"`
	Status          string    `json:"status"`
	HTTPMethod      string    `json:"http_method,omitempty"`
	HTTPRoute       string    `json:"http_route,omitempty"`
	HTTPStatusCode  *int      `json:"http_status_code,omitempty"`
	DBOperation     string    `json:"db_operation,omitempty"`
	CallSlot        string    `json:"call_slot,omitempty"`
	QueueSlot       string    `json:"queue_slot,omitempty"`
	DatastoreSlot   string    `json:"datastore_slot,omitempty"`
	EndpointIndex   *int      `json:"endpoint_index,omitempty"`
	ConsumerAttempt *int      `json:"consumer_attempt,omitempty"`
	MessageID       string    `json:"message_id,omitempty"`
	CacheHit        *bool     `json:"cache_hit,omitempty"`
}

// ArenaKubernetesView mirrors brainview.KubernetesView.
type ArenaKubernetesView struct {
	Pods        []ArenaPodStatus        `json:"pods"`
	Deployments []ArenaDeploymentStatus `json:"deployments"`
	Events      []ArenaKubernetesEvent  `json:"events"`
	Rollouts    []ArenaRollout          `json:"rollouts,omitempty"`
}

// ArenaRollout mirrors brainview.Rollout (rollout.go): one revision of one
// arena-owned Deployment with an opaque per-episode image id (HMAC of the
// digest under a salt the Brain never sees) and the rollout's start and end.
// No image name or digest is ever part of a view.
type ArenaRollout struct {
	Workload string     `json:"workload"`
	Revision int        `json:"revision"`
	ImageID  string     `json:"image_id,omitempty"`
	Start    *time.Time `json:"start,omitempty"`
	End      *time.Time `json:"end,omitempty"`
}

// imageIDPattern is the only shape an image id has in a view (brainview
// imageIDPattern): "img-" and 64 bits in hex.
var imageIDPattern = regexp.MustCompile(`^img-[0-9a-f]{16}$`)

// ArenaPodStatus mirrors brainview.PodStatus.
type ArenaPodStatus struct {
	ObservedAt time.Time         `json:"observed_at"`
	Workload   string            `json:"workload"`
	Pod        string            `json:"pod"`
	Phase      string            `json:"phase"`
	Ready      *bool             `json:"ready,omitempty"`
	Containers []ContainerStatus `json:"containers"`
}

// ArenaDeploymentStatus mirrors brainview.DeploymentStatus.
type ArenaDeploymentStatus struct {
	ObservedAt          time.Time `json:"observed_at"`
	Workload            string    `json:"workload"`
	Revision            *int      `json:"revision,omitempty"`
	DesiredReplicas     *int      `json:"desired_replicas,omitempty"`
	ReadyReplicas       int       `json:"ready_replicas"`
	AvailableReplicas   int       `json:"available_replicas"`
	UpdatedReplicas     int       `json:"updated_replicas"`
	UnavailableReplicas int       `json:"unavailable_replicas"`
	Available           string    `json:"available,omitempty"`
	Progressing         string    `json:"progressing,omitempty"`
	ProgressingReason   string    `json:"progressing_reason,omitempty"`
}

// ArenaKubernetesEvent mirrors brainview.KubernetesEvent.
type ArenaKubernetesEvent struct {
	At         time.Time `json:"at"`
	Type       string    `json:"type"`
	Reason     string    `json:"reason"`
	ObjectKind string    `json:"object_kind"`
	ObjectName string    `json:"object_name"`
	Count      int       `json:"count"`
}

// labelRules mirrors brainview.labelRules: identity labels by pattern,
// closed labels by set ("other" for anything outside it).
var labelRules = map[string]struct {
	pattern   *regexp.Regexp
	closedSet map[string]bool
}{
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

func closedValue(v string, allowed map[string]bool) string {
	if v == "" {
		return ""
	}
	if allowed[v] {
		return v
	}

	return otherValue
}

func projectLabel(key, value string) (string, bool) {
	rule, ok := labelRules[key]
	if !ok || value == "" {
		return "", false
	}
	if rule.closedSet != nil {
		return closedValue(value, rule.closedSet), true
	}
	if !rule.pattern.MatchString(value) {
		return "", false
	}

	return value, true
}

func validTraceID(v string) bool {
	return traceIDPattern.MatchString(v) && v != strings.Repeat("0", 32)
}
func validSpanID(v string) bool { return spanIDPattern.MatchString(v) && v != strings.Repeat("0", 16) }

// viewValidator holds Validate's rules per element, so the whole-view
// Validate and the streaming verifier apply the same rules.
type viewValidator struct {
	rc           bool // the release-candidate shape (ViewShape)
	errs         []string
	schema       string
	window       ArenaWindow
	completeness ArenaCompleteness
	logs         int
	metrics      int
	traces       int
	kube         int
}

func newViewValidator() *viewValidator { return &viewValidator{} }

func newShapeValidator(shape ViewShape) *viewValidator { return &viewValidator{rc: shape == ShapeRC5S} }

func (v *viewValidator) callSlot() *regexp.Regexp {
	if v.rc {
		return callSlotPatternRC
	}

	return callSlotPattern
}

func (v *viewValidator) bad(format string, args ...any) {
	if len(v.errs) < 64 { // bounded: the verdict needs one, the report a few
		v.errs = append(v.errs, fmt.Sprintf(format, args...))
	}
}

func (v *viewValidator) pattern(what, val string, p *regexp.Regexp, required bool) {
	if val == "" {
		if required {
			v.bad("%s: required", what)
		}

		return
	}
	if !p.MatchString(val) {
		v.bad("%s: value rejected", what)
	}
}

func (v *viewValidator) closed(what, val string, allowed map[string]bool) {
	if val != "" && val != otherValue && !allowed[val] {
		v.bad("%s: value rejected", what)
	}
}

func (v *viewValidator) ids(what, traceID, spanID, parent string) {
	if traceID != "" && !validTraceID(traceID) {
		v.bad("%s: trace_id", what)
	}
	for _, id := range []string{spanID, parent} {
		if id != "" && !validSpanID(id) {
			v.bad("%s: span id", what)
		}
	}
}

func (v *viewValidator) header(schema string, w ArenaWindow) {
	v.schema, v.window = schema, w
}

func (v *viewValidator) log(i int, r ArenaLogRecord) {
	v.logs++
	if !logEvents[r.Event] || !v.window.contains(r.At) {
		v.bad("logs[%d]: event/time", i)
	}
	v.pattern("logs.service", r.Service, serviceNamePattern, true)
	v.closed("logs.role", r.Role, serviceRoles)
	v.pattern("logs.request_id", r.RequestID, requestIDPattern, false)
	v.pattern("logs.event_id", r.EventID, eventIDPattern, false)
	v.pattern("logs.order_id", r.OrderID, opaqueIDPattern, false)
	v.pattern("logs.decision_id", r.DecisionID, opaqueIDPattern, false)
	v.ids("logs", r.TraceID, r.SpanID, "")
	v.pattern("logs.endpoint", r.Endpoint, endpointPattern, false)
	v.closed("logs.outcome", r.Outcome, outcomes)
	v.pattern("logs.call_slot", r.CallSlot, v.callSlot(), false)
	v.pattern("logs.queue_slot", r.QueueSlot, queueSlotPattern, false)
	v.pattern("logs.datastore_slot", r.DatastoreSlot, datastoreSlotPattern, false)
	v.closed("logs.kind", r.DatastoreKind, datastoreKinds)
	v.closed("logs.op", r.Op, datastoreOps)
	if r.LatencyMS != nil && (math.IsNaN(*r.LatencyMS) || math.IsInf(*r.LatencyMS, 0) || *r.LatencyMS < 0) {
		v.bad("logs[%d]: latency", i)
	}
}

func (v *viewValidator) metric(i int, s ArenaMetricSeries) {
	v.metrics++
	labels, ok := metricLabelsShape(s.Name, v.rc)
	if !ok {
		v.bad("metrics[%d]: name %q", i, s.Name)

		return
	}
	allowed := map[string]bool{}
	for _, l := range labels {
		allowed[l] = true
	}
	for _, kv := range [][2]string{
		{"service", s.Service}, {"endpoint", s.Endpoint}, {"status", s.Status},
		{"call_slot", s.CallSlot}, {"queue_slot", s.QueueSlot}, {"datastore_slot", s.DatastoreSlot},
		{"kind", s.DatastoreKind}, {"op", s.Op}, {"outcome", s.Outcome}, {"reason", s.Reason}, {"attempt", s.Attempt},
		{"le", s.BucketLE},
	} {
		key, value := kv[0], kv[1]
		if value == "" {
			if allowed[key] {
				v.bad("metrics[%d]: missing label %s", i, key)
			}

			continue
		}
		if !allowed[key] {
			v.bad("metrics[%d]: label %s not in schema", i, key)

			continue
		}
		if got, ok := projectLabelShape(key, value, v.rc); !ok || got != value {
			v.bad("metrics[%d]: label %s value", i, key)
		}
	}
	mw := v.window
	if v.rc {
		mw = v.window.metricWindowRC()
	}
	for _, smp := range s.Samples {
		if !mw.contains(smp.At) || math.IsNaN(smp.Value) || math.IsInf(smp.Value, 0) {
			v.bad("metrics[%d]: sample", i)
		}
	}
}

func (v *viewValidator) trace(i int, s ArenaSpan) {
	v.traces++
	if s.TraceID == "" || s.SpanID == "" {
		v.bad("traces[%d]: ids", i)
	}
	v.ids("traces", s.TraceID, s.SpanID, s.ParentSpanID)
	v.pattern("traces.service", s.Service, serviceNamePattern, true)
	if !validSpanName(s.Name) {
		v.bad("traces[%d]: name", i)
	}
	v.closed("traces.kind", s.Kind, spanKinds)
	v.closed("traces.status", s.Status, spanStatuses)
	v.closed("traces.http_method", s.HTTPMethod, httpMethods)
	v.pattern("traces.http_route", s.HTTPRoute, endpointPattern, false)
	v.closed("traces.db_operation", s.DBOperation, datastoreOps)
	v.pattern("traces.call_slot", s.CallSlot, v.callSlot(), false)
	v.pattern("traces.queue_slot", s.QueueSlot, queueSlotPattern, false)
	v.pattern("traces.datastore_slot", s.DatastoreSlot, datastoreSlotPattern, false)
	v.pattern("traces.message_id", s.MessageID, eventIDPattern, false)
}

func (v *viewValidator) pod(p ArenaPodStatus) {
	v.kube++
	v.pattern("pods.workload", p.Workload, serviceNamePattern, true)
	v.pattern("pods.pod", p.Pod, objectNamePattern, true)
	v.closed("pods.phase", p.Phase, podPhases)
	for _, c := range p.Containers {
		v.pattern("pods.container", c.Name, containerPattern, true)
		if !containerStates[c.State] {
			v.bad("pods.container.state %q", c.State)
		}
		v.closed("pods.container.reason", c.StateReason, containerReasons)
		v.closed("pods.container.last_reason", c.LastTerminationReason, containerReasons)
	}
}

func (v *viewValidator) deployment(d ArenaDeploymentStatus) {
	v.kube++
	v.pattern("deployments.workload", d.Workload, serviceNamePattern, true)
	v.closed("deployments.available", d.Available, conditionValues)
	v.closed("deployments.progressing", d.Progressing, conditionValues)
	v.closed("deployments.progressing_reason", d.ProgressingReason, progressingReasons)
}

// rollout mirrors brainview.validateRollouts. Rollouts are not Kubernetes
// records for completeness (arena counts pods, deployments and events).
func (v *viewValidator) rollout(i int, r ArenaRollout) {
	v.pattern("rollouts.workload", r.Workload, serviceNamePattern, true)
	v.pattern("rollouts.image_id", r.ImageID, imageIDPattern, false)
	if r.Revision < 0 {
		v.bad("rollouts[%d]: revision", i)
	}
	if r.Start != nil && r.End != nil && r.End.Before(*r.Start) {
		v.bad("rollouts[%d]: ends before it starts", i)
	}
}

func (v *viewValidator) event(e ArenaKubernetesEvent) {
	v.kube++
	v.closed("events.type", e.Type, eventTypes)
	v.closed("events.reason", e.Reason, eventReasons)
	if !eventObjectKinds[e.ObjectKind] {
		v.bad("events.object_kind %q", e.ObjectKind)
	}
	v.pattern("events.object_name", e.ObjectName, objectNamePattern, true)
}

// finish applies the view-level rules (schema, window, completeness against
// the record counts) and returns the verdict.
func (v *viewValidator) finish() error {
	// view-level findings first, as Validate reports them
	var head []string
	bad := func(format string, args ...any) { head = append(head, fmt.Sprintf(format, args...)) }
	if v.schema != BrainViewSchema {
		bad("schema_version %q", v.schema)
	}
	if (!v.rc && !v.window.valid()) || (v.rc && !v.window.validRC()) {
		bad("window")
	}
	c := v.completeness
	if v.rc {
		rc4bFindings(v.window, c, bad)
	}
	for _, p := range []struct {
		name    string
		pc      ArenaPlaneCompleteness
		records int
	}{
		{"logs", c.Logs, v.logs}, {"metrics", c.Metrics, v.metrics}, {"traces", c.Traces, v.traces}, {"kubernetes", c.Kubernetes, v.kube},
	} {
		switch p.pc.Status {
		case PlaneComplete:
			if p.pc.Covered == nil || !p.pc.Covered.Start.Equal(v.window.Start) || !p.pc.Covered.End.Equal(v.window.End) {
				bad("%s: COMPLETE must cover the window", p.name)
			}
		case PlaneIncomplete:
		case PlaneMissing:
			if p.records != 0 || p.pc.Covered != nil {
				bad("%s: MISSING plane carries data", p.name)
			}
		default:
			bad("%s: completeness status %q", p.name, p.pc.Status)
		}
	}
	if all := append(head, v.errs...); len(all) > 0 {
		return fmt.Errorf("%w: %v", ErrArenaViewInvalid, all)
	}

	return nil
}

// Validate mirrors brainview.BrainView.Validate rule for rule (72427b7).
func (v ArenaView) Validate() error { return v.ValidateShape(ShapeArena72427b7) }

// ValidateShape is Validate under the rules of shape.
func (v ArenaView) ValidateShape(shape ViewShape) error {
	val := newShapeValidator(shape)
	val.header(v.SchemaVersion, v.Window)
	val.completeness = v.Completeness
	for i, r := range v.Logs {
		val.log(i, r)
	}
	for i, s := range v.Metrics {
		val.metric(i, s)
	}
	for i, s := range v.Traces {
		val.trace(i, s)
	}
	for _, p := range v.Kubernetes.Pods {
		val.pod(p)
	}
	for _, d := range v.Kubernetes.Deployments {
		val.deployment(d)
	}
	for _, e := range v.Kubernetes.Events {
		val.event(e)
	}
	for i, r := range v.Kubernetes.Rollouts {
		val.rollout(i, r)
	}

	return val.finish()
}

// sortedByKey mirrors brainview.sortedByKey: the primary order, then the
// default json.Marshal encoding of each element as the total tie-break.
func sortedByKey[T any](xs []T, less func(a, b T) int) {
	sort.SliceStable(xs, func(i, j int) bool {
		if c := less(xs[i], xs[j]); c != 0 {
			return c < 0
		}
		bi, _ := json.Marshal(xs[i])
		bj, _ := json.Marshal(xs[j])

		return bytes.Compare(bi, bj) < 0
	})
}

func cmpTime(a, b time.Time) int {
	switch {
	case a.Before(b):
		return -1
	case a.After(b):
		return 1
	default:
		return 0
	}
}

// The primary orders of canonical(), shared with the streaming verifier.
func cmpLog(a, b ArenaLogRecord) int {
	if c := cmpTime(a.At, b.At); c != 0 {
		return c
	}
	if c := strings.Compare(a.Service, b.Service); c != 0 {
		return c
	}
	if c := strings.Compare(a.TraceID, b.TraceID); c != 0 {
		return c
	}
	if c := strings.Compare(a.SpanID, b.SpanID); c != 0 {
		return c
	}

	return strings.Compare(a.Event, b.Event)
}

func cmpMetric(a, b ArenaMetricSeries) int {
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}

	return strings.Compare(a.Service, b.Service)
}

func cmpSpan(a, b ArenaSpan) int {
	if c := strings.Compare(a.TraceID, b.TraceID); c != 0 {
		return c
	}
	if c := cmpTime(a.Start, b.Start); c != 0 {
		return c
	}

	return strings.Compare(a.SpanID, b.SpanID)
}

func cmpContainer(a, b ContainerStatus) int { return strings.Compare(a.Name, b.Name) }

func cmpPod(a, b ArenaPodStatus) int {
	if c := cmpTime(a.ObservedAt, b.ObservedAt); c != 0 {
		return c
	}

	return strings.Compare(a.Pod, b.Pod)
}

func cmpDeployment(a, b ArenaDeploymentStatus) int {
	if c := cmpTime(a.ObservedAt, b.ObservedAt); c != 0 {
		return c
	}

	return strings.Compare(a.Workload, b.Workload)
}

func cmpRollout(a, b ArenaRollout) int {
	if c := strings.Compare(a.Workload, b.Workload); c != 0 {
		return c
	}

	return a.Revision - b.Revision
}

func cmpEvent(a, b ArenaKubernetesEvent) int {
	if c := cmpTime(a.At, b.At); c != 0 {
		return c
	}

	return strings.Compare(a.ObjectName, b.ObjectName)
}

// canonical mirrors brainview.BrainView.canonical.
func (v ArenaView) canonical() ArenaView {
	out := v
	out.Logs = append([]ArenaLogRecord{}, v.Logs...)
	out.Metrics = make([]ArenaMetricSeries, 0, len(v.Metrics))
	for _, s := range v.Metrics {
		s.Samples = append([]ArenaSample{}, s.Samples...)
		sort.SliceStable(s.Samples, func(i, j int) bool {
			if !s.Samples[i].At.Equal(s.Samples[j].At) {
				return s.Samples[i].At.Before(s.Samples[j].At)
			}

			return s.Samples[i].Value < s.Samples[j].Value
		})
		out.Metrics = append(out.Metrics, s)
	}
	out.Traces = append([]ArenaSpan{}, v.Traces...)

	sortedByKey(out.Logs, cmpLog)
	sortedByKey(out.Metrics, cmpMetric)
	sortedByKey(out.Traces, cmpSpan)

	k := ArenaKubernetesView{
		Pods:        make([]ArenaPodStatus, 0, len(v.Kubernetes.Pods)),
		Deployments: append([]ArenaDeploymentStatus{}, v.Kubernetes.Deployments...),
		Events:      append([]ArenaKubernetesEvent{}, v.Kubernetes.Events...),
	}
	for _, p := range v.Kubernetes.Pods {
		p.Containers = append([]ContainerStatus{}, p.Containers...)
		sortedByKey(p.Containers, cmpContainer)
		k.Pods = append(k.Pods, p)
	}
	sortedByKey(k.Pods, cmpPod)
	sortedByKey(k.Deployments, cmpDeployment)
	sortedByKey(k.Events, cmpEvent)
	if len(v.Kubernetes.Rollouts) > 0 {
		k.Rollouts = append([]ArenaRollout{}, v.Kubernetes.Rollouts...)
		sortedByKey(k.Rollouts, cmpRollout)
	}
	out.Kubernetes = k

	return out
}

// MarshalArenaView mirrors brainview.Marshal: Validate, canonical order,
// compact encoding without HTML escaping, trailing newline trimmed.
func MarshalArenaView(v ArenaView) ([]byte, error) {
	return marshalArenaViewShape(v, ShapeArena72427b7)
}

// MarshalArenaViewShape is MarshalArenaView under the rules of shape
// (ShapeRC5S: the BRAIN_5S canonical form; synthetic fixtures only).
func MarshalArenaViewShape(v ArenaView, shape ViewShape) ([]byte, error) {
	return marshalArenaViewShape(v, shape)
}

func marshalArenaViewShape(v ArenaView, shape ViewShape) ([]byte, error) {
	if err := v.ValidateShape(shape); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v.canonical()); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// DecodeArenaView mirrors the CP6 reader's decodeBrainView: strict decode
// (unknown fields and trailing data refused), the exact schema version, and
// byte equality with the canonical re-encoding.
func DecodeArenaView(data []byte) (ArenaView, error) {
	return DecodeArenaViewShape(data, ShapeArena72427b7)
}

// DecodeArenaViewShape is DecodeArenaView under the rules of shape. Under
// the 72427b7 shape the release-candidate fields are unknown fields, exactly
// as they were before the struct carried them.
func DecodeArenaViewShape(data []byte, shape ViewShape) (ArenaView, error) {
	var v ArenaView
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return ArenaView{}, fmt.Errorf("%w: %v", ErrArenaViewInvalid, err)
	}
	if shape != ShapeRC5S {
		if f := rcOnlyField(v); f != "" {
			return ArenaView{}, fmt.Errorf("%w: json: unknown field %q", ErrArenaViewInvalid, f)
		}
	}
	if dec.More() {
		return ArenaView{}, fmt.Errorf("%w: trailing data", ErrArenaViewInvalid)
	}
	if v.SchemaVersion != BrainViewSchema {
		return ArenaView{}, fmt.Errorf("%w: %q", ErrArenaViewSchema, v.SchemaVersion)
	}
	again, err := marshalArenaViewShape(v, shape)
	if err != nil {
		return ArenaView{}, err
	}
	if !bytes.Equal(again, data) {
		return ArenaView{}, fmt.Errorf("%w: not canonical", ErrArenaViewInvalid)
	}

	return v, nil
}

// projectRollout is r with its instants relative to the window start.
func projectRollout(r ArenaRollout, rel func(time.Time) float64) Rollout {
	out := Rollout{Workload: r.Workload, Revision: r.Revision, ImageID: r.ImageID}
	if r.Start != nil {
		s := rel(*r.Start)
		out.StartS = &s
	}
	if r.End != nil {
		e := rel(*r.End)
		out.EndS = &e
	}

	return out
}

// OpaqueEpisodeID derives the Brain-plane episode id from the BrainView
// digest alone, so the id carries no slot, case, seed or run order.
func OpaqueEpisodeID(brainViewSHA256 string) string {
	h := sha256.Sum256([]byte("odys.brain.episode-id.v1\x00" + brainViewSHA256))

	return "ep-" + hex.EncodeToString(h[:])[:20]
}

// ProjectArenaView turns a verified arena BrainView into the window-relative
// Brain episode: every instant becomes seconds since the window start and
// nothing else changes. kind is SEALED_ARCHIVE or SYNTHETIC_FIXTURE; the
// projection refuses metric samples off the 15 s grid.
func ProjectArenaView(v ArenaView, brainViewSHA256, kind string) (Episode, error) {
	return ProjectArenaViewShape(v, brainViewSHA256, kind, ShapeArena72427b7)
}

// ProjectArenaViewShape is ProjectArenaView for a view verified under
// shape: ShapeRC5S (the dual-cadence BRAIN_5S view) projects on the 5 s step
// and keeps the metric pre-roll (Window.MetricsFromS); only it may carry one.
func ProjectArenaViewShape(v ArenaView, brainViewSHA256, kind string, shape ViewShape) (Episode, error) {
	rel := func(t time.Time) float64 { return t.Sub(v.Window.Start).Seconds() }
	win := Window{DurationS: rel(v.Window.End), StepS: stepOfShape(shape)}
	switch {
	case shape == ShapeRC5S:
		win.Profile = ProfileBrain5S
		if v.Window.MetricsFrom != nil {
			win.MetricsFromS = rel(*v.Window.MetricsFrom)
		}
	case v.Window.MetricsFrom != nil:
		return Episode{}, fmt.Errorf("%w: a metric pre-roll outside the BRAIN_5S shape", ErrInvalidEpisode)
	}
	cover := func(pc ArenaPlaneCompleteness) PlaneCompleteness {
		out := PlaneCompleteness{Status: pc.Status}
		if pc.Covered != nil {
			out.Covered = &Range{FromS: rel(pc.Covered.Start), ToS: rel(pc.Covered.End)}
		}

		return out
	}
	ep := Episode{
		Schema:    EpisodeSchema,
		EpisodeID: OpaqueEpisodeID(brainViewSHA256),
		Origin:    Origin{Kind: kind, BrainViewSchema: BrainViewSchema, BrainViewSHA256: brainViewSHA256},
		Window:    win,
		Completeness: Completeness{Logs: cover(v.Completeness.Logs), Metrics: cover(v.Completeness.Metrics),
			Traces: cover(v.Completeness.Traces), Kubernetes: cover(v.Completeness.Kubernetes)},
		Metrics:    make([]MetricSeries, 0, len(v.Metrics)),
		Logs:       make([]LogRecord, 0, len(v.Logs)),
		Spans:      make([]Span, 0, len(v.Traces)),
		Kubernetes: KubernetesView{Pods: []PodStatus{}, Deployments: []DeploymentStatus{}, Events: []KubernetesEvent{}},
	}
	step := time.Duration(win.StepS) * time.Second
	for _, m := range v.Metrics {
		s := MetricSeries{Name: m.Name, Service: m.Service, Endpoint: m.Endpoint, Status: m.Status, CallSlot: m.CallSlot,
			QueueSlot: m.QueueSlot, DatastoreSlot: m.DatastoreSlot, Kind: m.DatastoreKind, Op: m.Op, Outcome: m.Outcome,
			Reason: m.Reason, Attempt: m.Attempt, LE: m.BucketLE, Samples: make([]Sample, 0, len(m.Samples))}
		for i, smp := range m.Samples {
			// gaps are allowed and stay gaps; every sample must sit on the grid
			if i > 0 && (m.Samples[i].At.Sub(m.Samples[i-1].At)%step != 0 || !m.Samples[i].At.After(m.Samples[i-1].At)) {
				return Episode{}, fmt.Errorf("%w: series %s", ErrStepIrregular, m.Name)
			}
			s.Samples = append(s.Samples, Sample{TS: rel(smp.At), V: smp.Value})
		}
		ep.Metrics = append(ep.Metrics, s)
	}
	for _, r := range v.Logs {
		ep.Logs = append(ep.Logs, LogRecord{TS: rel(r.At), Event: r.Event, Service: r.Service, Role: r.Role, RequestID: r.RequestID,
			TraceID: r.TraceID, SpanID: r.SpanID, OrderID: r.OrderID, EventID: r.EventID, DecisionID: r.DecisionID,
			Endpoint: r.Endpoint, Status: r.Status, Degraded: r.Degraded, Outcome: r.Outcome, Required: r.Required,
			Attempt: r.Attempt, LatencyMS: r.LatencyMS, CallSlot: r.CallSlot, QueueSlot: r.QueueSlot,
			DatastoreSlot: r.DatastoreSlot, Kind: r.DatastoreKind, Op: r.Op})
	}
	for _, s := range v.Traces {
		ep.Spans = append(ep.Spans, Span{TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Service: s.Service,
			Name: s.Name, Kind: s.Kind, StartS: rel(s.Start), EndS: rel(s.End), Status: s.Status, HTTPMethod: s.HTTPMethod,
			HTTPRoute: s.HTTPRoute, HTTPStatusCode: s.HTTPStatusCode, DBOperation: s.DBOperation, CallSlot: s.CallSlot,
			QueueSlot: s.QueueSlot, DatastoreSlot: s.DatastoreSlot, EndpointIndex: s.EndpointIndex,
			ConsumerAttempt: s.ConsumerAttempt, MessageID: s.MessageID, CacheHit: s.CacheHit})
	}
	for _, p := range v.Kubernetes.Pods {
		ep.Kubernetes.Pods = append(ep.Kubernetes.Pods, PodStatus{ObservedS: rel(p.ObservedAt), Workload: p.Workload, Pod: p.Pod,
			Phase: p.Phase, Ready: p.Ready, Containers: append([]ContainerStatus{}, p.Containers...)})
	}
	for _, d := range v.Kubernetes.Deployments {
		ep.Kubernetes.Deployments = append(ep.Kubernetes.Deployments, DeploymentStatus{ObservedS: rel(d.ObservedAt),
			Workload: d.Workload, Revision: d.Revision, DesiredReplicas: d.DesiredReplicas, ReadyReplicas: d.ReadyReplicas,
			AvailableReplicas: d.AvailableReplicas, UpdatedReplicas: d.UpdatedReplicas, UnavailableReplicas: d.UnavailableReplicas,
			Available: d.Available, Progressing: d.Progressing, ProgressingReason: d.ProgressingReason})
	}
	for _, e := range v.Kubernetes.Events {
		ep.Kubernetes.Events = append(ep.Kubernetes.Events, KubernetesEvent{TS: rel(e.At), Type: e.Type, Reason: e.Reason,
			ObjectKind: e.ObjectKind, ObjectName: e.ObjectName, Count: e.Count})
	}
	for _, r := range v.Kubernetes.Rollouts {
		ep.Kubernetes.Rollouts = append(ep.Kubernetes.Rollouts, projectRollout(r, rel))
	}
	if err := Validate(ep); err != nil {
		return Episode{}, err
	}

	return ep, nil
}
