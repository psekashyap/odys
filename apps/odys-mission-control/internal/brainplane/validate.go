package brainplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// ErrInvalidEpisode reports a Brain episode that fails the allowlist. The
// plane refuses the whole bundle on any such episode: fail closed.
var ErrInvalidEpisode = errors.New("brainplane: invalid episode")

// The vocabularies below mirror arena/internal/brainview/vocab.go and
// metrics.go exactly; TestVocabularyParity pins them against that source.
var (
	EpisodeIDPattern     = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	serviceNamePattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	objectNamePattern    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?$`)
	containerPattern     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	callSlotPattern      = regexp.MustCompile(`^c[0-9]{1,4}$`)
	queueSlotPattern     = regexp.MustCompile(`^q[0-9]{1,4}$`)
	datastoreSlotPattern = regexp.MustCompile(`^d[0-9]{1,4}$`)
	traceIDPattern       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDPattern        = regexp.MustCompile(`^[0-9a-f]{16}$`)
	requestIDPattern     = regexp.MustCompile(`^req-[0-9a-f]{1,16}-[0-9a-f]{1,16}$`)
	eventIDPattern       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	opaqueIDPattern      = regexp.MustCompile(`^[0-9a-f]{8}(-?[0-9a-f]{4,32}){0,7}$`)
	endpointPattern      = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,127}$`)
	httpStatusPattern    = regexp.MustCompile(`^[1-5][0-9]{2}$`)
	bucketBoundPattern   = regexp.MustCompile(`^(\+Inf|[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?)$`)
	sha256Pattern        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const otherValue = "other"

var (
	logEvents      = set("request_complete", "downstream_call", "datastore_op", "queue_publish", "queue_consume")
	serviceRoles   = set("entry", "mid", "leaf", "worker", "front_door")
	outcomes       = set("ok", "timeout", "cancelled", "degraded", "shed", "error", "success", "failure", "datastore_error")
	queueReasons   = set("invalid_event_id", "event_id_message_id_mismatch", "handler_error", "handler_panic")
	datastoreKinds = set("postgres", "redis", "minio")
	datastoreOps   = set("query", "insert", "update", "get", "set")
	httpMethods    = set("GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS")
	spanKinds      = set("SERVER", "CLIENT", "PRODUCER", "CONSUMER", "INTERNAL")
	spanStatuses   = set("UNSET", "OK", "ERROR")
	planeStatuses  = set(string(PlaneComplete), string(PlaneIncomplete), string(PlaneMissing))
	originKinds    = set("SEALED_ARCHIVE", "SYNTHETIC_FIXTURE")
)

// metricFamily is one frozen family with its label set.
type metricFamily struct {
	labels    []string
	histogram bool
}

// metricFamilies is the frozen 15-family catalogue with label sets
// (brainview/metrics.go metricFamilies).
var metricFamilies = map[string]metricFamily{
	"http_requests_total":            {[]string{"service", "endpoint", "status"}, false},
	"http_request_duration_seconds":  {[]string{"service", "endpoint"}, true},
	"downstream_calls_total":         {[]string{"service", "call_slot", "outcome"}, false},
	"downstream_duration_seconds":    {[]string{"service", "call_slot"}, true},
	"queue_depth":                    {[]string{"service", "queue_slot"}, false},
	"queue_depth_known":              {[]string{"service", "queue_slot"}, false},
	"queue_consume_duration_seconds": {[]string{"service", "queue_slot"}, true},
	"queue_poison_total":             {[]string{"service", "queue_slot", "reason"}, false},
	"queue_retry_total":              {[]string{"service", "queue_slot", "reason"}, false},
	"queue_dlq_publish_total":        {[]string{"service", "queue_slot", "outcome"}, false},
	"datastore_ops_total":            {[]string{"service", "datastore_slot", "kind", "op", "outcome"}, false},
	"datastore_duration_seconds":     {[]string{"service", "datastore_slot", "kind", "op"}, true},
	"datastore_object_size_bytes":    {[]string{"service", "datastore_slot", "kind", "op"}, true},
	"inflight_requests":              {[]string{"service"}, false},
	"shed_requests_total":            {[]string{"service", "endpoint"}, false},
}

// MetricFamilies maps each family name to whether it is a histogram.
var MetricFamilies = func() map[string]bool {
	m := map[string]bool{}
	for k, v := range metricFamilies {
		m[k] = v.histogram
	}

	return m
}()

// metricLabels mirrors brainview.metricSchema: plain families by name,
// histograms by _bucket (+le), _sum and _count.
func metricLabels(name string) ([]string, bool) {
	if f, ok := metricFamilies[name]; ok && !f.histogram {
		return f.labels, true
	}
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(name, suf); ok {
			f, ok := metricFamilies[base]
			if !ok || !f.histogram {
				return nil, false
			}
			if suf == "_bucket" {
				return append(append([]string(nil), f.labels...), "le"), true
			}

			return f.labels, true
		}
	}

	return nil, false
}

// Span names arena-node emits (brainview/traces.go spanNamePatterns).
var spanNamePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^http (GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) /[A-Za-z0-9._~/-]{0,127}$`),
	regexp.MustCompile(`^http client$`),
	regexp.MustCompile(`^datastore (query|insert|get|set)$`),
	regexp.MustCompile(`^queue (publish|consume)$`),
}

func validSpanName(n string) bool {
	if n == otherValue {
		return true
	}
	for _, p := range spanNamePatterns {
		if p.MatchString(n) {
			return true
		}
	}

	return false
}

// Kubernetes closed sets (brainview/kubernetes.go).
var (
	podPhases          = set("Pending", "Running", "Succeeded", "Failed", "Unknown")
	conditionValues    = set("True", "False", "Unknown")
	eventTypes         = set("Normal", "Warning")
	eventObjectKinds   = set("Pod", "Deployment", "ReplicaSet")
	containerStates    = set("running", "waiting", "terminated", "unknown")
	containerReasons   = set("ContainerCreating", "PodInitializing", "CrashLoopBackOff", "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "RunContainerError", "StartError", "OOMKilled", "Error", "Completed", "ContainerCannotRun", "DeadlineExceeded")
	eventReasons       = set("Scheduled", "FailedScheduling", "Pulling", "Pulled", "Failed", "BackOff", "Created", "Started", "Killing", "Unhealthy", "ProbeWarning", "SuccessfulCreate", "SuccessfulDelete", "ScalingReplicaSet", "OOMKilling", "Evicted")
	progressingReasons = set("MinimumReplicasAvailable", "MinimumReplicasUnavailable", "NewReplicaSetAvailable", "NewReplicaSetCreated", "FoundNewReplicaSet", "ReplicaSetUpdated", "ProgressDeadlineExceeded")
)

func set(values ...string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}

	return out
}

// seriesFamily resolves a series name to its family: plain families by
// name, histograms only by their _bucket/_sum/_count components.
func seriesFamily(name string) (string, bool) {
	if hist, ok := MetricFamilies[name]; ok && !hist {
		return name, true
	}
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(name, suf); ok {
			if hist, ok := MetricFamilies[base]; ok && hist {
				return base, true
			}
		}
	}

	return "", false
}

// Decode strictly decodes and validates one projected Brain episode.
// Unknown fields, unknown vocabulary and out-of-window instants are refused.
func Decode(raw []byte) (Episode, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var ep Episode
	if err := dec.Decode(&ep); err != nil {
		return Episode{}, fmt.Errorf("%w: %v", ErrInvalidEpisode, err)
	}
	if dec.More() {
		return Episode{}, fmt.Errorf("%w: trailing data", ErrInvalidEpisode)
	}
	if err := Validate(ep); err != nil {
		return Episode{}, err
	}

	return ep, nil
}

// Validate re-checks every value of ep against the allowlist.
func Validate(ep Episode) error {
	v := newEpisodeValidator(ep.Window)
	v.header(ep.Schema, ep.EpisodeID, ep.Origin)
	for i, m := range ep.Metrics {
		v.metric(i, m)
	}
	for i, l := range ep.Logs {
		v.log(i, l)
	}
	for i, s := range ep.Spans {
		v.span(i, s)
	}
	for i, p := range ep.Kubernetes.Pods {
		v.pod(i, p)
	}
	for i, d := range ep.Kubernetes.Deployments {
		v.deployment(i, d)
	}
	for i, e := range ep.Kubernetes.Events {
		v.event(i, e)
	}
	for i, r := range ep.Kubernetes.Rollouts {
		v.rollout(i, r)
	}
	v.completeness(ep.Completeness, len(ep.Logs), len(ep.Metrics), len(ep.Spans),
		len(ep.Kubernetes.Pods)+len(ep.Kubernetes.Deployments)+len(ep.Kubernetes.Events))

	return v.err()
}

// episodeValidator holds Validate's rules per record, so a whole in-memory
// episode, the chunk writer and the chunked store apply the same rules.
type episodeValidator struct {
	w Window
	// rc: a BRAIN_5S projection (the release-candidate label and family
	// rules, the 5 s step and the bounded metric pre-roll)
	rc       bool
	problems []string
	n        int
}

func newEpisodeValidator(w Window) *episodeValidator {
	v := &episodeValidator{w: w, rc: w.Profile == ProfileBrain5S}
	if !(w.DurationS > 0) || !(w.StepS > 0) || math.IsInf(w.DurationS, 0) || w.StepS > w.DurationS {
		v.bad("window")
	}
	switch w.Profile {
	case "":
		if w.MetricsFromS != 0 {
			v.bad("window: a metric pre-roll needs the BRAIN_5S profile")
		}
	case ProfileBrain5S:
		if w.StepS != Step5S || math.IsNaN(w.MetricsFromS) || w.MetricsFromS > 0 || w.MetricsFromS < -MaxMetricPreroll.Seconds() {
			v.bad("window: BRAIN_5S step or metric pre-roll")
		}
	default:
		v.bad("window profile %q", w.Profile)
	}

	return v
}

// inMetric is in for a metric sample: [MetricsFromS, DurationS].
func (v *episodeValidator) inMetric(t float64) bool {
	return t >= v.w.MetricsFromS && t <= v.w.DurationS && !math.IsNaN(t)
}

func (v *episodeValidator) callSlot() *regexp.Regexp {
	if v.rc {
		return callSlotPatternRC
	}

	return callSlotPattern
}

func (v *episodeValidator) bad(format string, args ...any) {
	v.n++
	if len(v.problems) < 8 {
		v.problems = append(v.problems, fmt.Sprintf(format, args...))
	}
}

func (v *episodeValidator) in(t float64) bool { return t >= 0 && t <= v.w.DurationS && !math.IsNaN(t) }

func (v *episodeValidator) err() error {
	if v.n == 0 {
		return nil
	}
	p := v.problems
	if v.n > len(p) {
		p = append(append([]string{}, p...), fmt.Sprintf("... %d more", v.n-len(p)))
	}

	return fmt.Errorf("%w: %s", ErrInvalidEpisode, strings.Join(p, "; "))
}

func (v *episodeValidator) header(schema, id string, o Origin) {
	if schema != EpisodeSchema {
		v.bad("schema %q", schema)
	}
	if !EpisodeIDPattern.MatchString(id) {
		v.bad("episode_id")
	}
	if !originKinds[o.Kind] || o.BrainViewSchema != BrainViewSchema || !sha256Pattern.MatchString(o.BrainViewSHA256) {
		v.bad("origin")
	}
}

func (v *episodeValidator) completeness(c Completeness, logs, metrics, spans, k8s int) {
	for _, pl := range []struct {
		name    string
		pc      PlaneCompleteness
		records int
	}{{"logs", c.Logs, logs}, {"metrics", c.Metrics, metrics}, {"traces", c.Traces, spans}, {"kubernetes", c.Kubernetes, k8s}} {
		pc := pl.pc
		if !planeStatuses[string(pc.Status)] {
			v.bad("completeness.%s status", pl.name)
		}
		if pc.Covered != nil && (!v.in(pc.Covered.FromS) || !v.in(pc.Covered.ToS) || pc.Covered.ToS < pc.Covered.FromS) {
			v.bad("completeness.%s covered", pl.name)
		}
		switch pc.Status {
		case PlaneComplete:
			if pc.Covered == nil || pc.Covered.FromS != 0 || pc.Covered.ToS != v.w.DurationS {
				v.bad("completeness.%s: COMPLETE must cover the window", pl.name)
			}
		case PlaneMissing:
			if pl.records != 0 || pc.Covered != nil {
				v.bad("completeness.%s: MISSING plane carries data", pl.name)
			}
		}
	}
}

func (v *episodeValidator) metric(i int, m MetricSeries) {
	bad := v.bad
	labels, ok := metricLabelsShape(m.Name, v.rc)
	if !ok {
		bad("metrics[%d] name %q", i, m.Name)
		return
	}
	allowed := map[string]bool{}
	for _, l := range labels {
		allowed[l] = true
	}
	for _, kv := range [][2]string{{"service", m.Service}, {"endpoint", m.Endpoint}, {"status", m.Status}, {"call_slot", m.CallSlot},
		{"queue_slot", m.QueueSlot}, {"datastore_slot", m.DatastoreSlot}, {"kind", m.Kind}, {"op", m.Op}, {"outcome", m.Outcome},
		{"reason", m.Reason}, {"attempt", m.Attempt}, {"le", m.LE}} {
		if (kv[1] == "") == allowed[kv[0]] {
			bad("metrics[%d] label %s presence", i, kv[0])
		}
	}
	if m.Attempt != "" && !attemptsRC[m.Attempt] && m.Attempt != otherValue {
		bad("metrics[%d] attempt", i)
	}
	if !serviceNamePattern.MatchString(m.Service) {
		bad("metrics[%d] service", i)
	}
	optPattern(bad, "metrics", i, "endpoint", m.Endpoint, endpointPattern)
	optPattern(bad, "metrics", i, "status", m.Status, httpStatusPattern)
	optPattern(bad, "metrics", i, "call_slot", m.CallSlot, v.callSlot())
	optPattern(bad, "metrics", i, "queue_slot", m.QueueSlot, queueSlotPattern)
	optPattern(bad, "metrics", i, "datastore_slot", m.DatastoreSlot, datastoreSlotPattern)
	optPattern(bad, "metrics", i, "le", m.LE, bucketBoundPattern)
	optSet(bad, "metrics", i, "kind", m.Kind, datastoreKinds)
	optSet(bad, "metrics", i, "op", m.Op, datastoreOps)
	optSet(bad, "metrics", i, "outcome", m.Outcome, outcomes)
	optSet(bad, "metrics", i, "reason", m.Reason, queueReasons)
	for j, s := range m.Samples {
		if !v.inMetric(s.TS) || j > 0 && s.TS <= m.Samples[j-1].TS || math.IsNaN(s.V) || math.IsInf(s.V, 0) {
			bad("metrics[%d] sample", i)
			break
		}
	}
}

func (v *episodeValidator) log(i int, l LogRecord) {
	bad := v.bad
	if !v.in(l.TS) || !logEvents[l.Event] || !serviceNamePattern.MatchString(l.Service) {
		bad("logs[%d] core", i)
	}
	optSet(bad, "logs", i, "role", l.Role, serviceRoles)
	optPattern(bad, "logs", i, "request_id", l.RequestID, requestIDPattern)
	optPattern(bad, "logs", i, "trace_id", l.TraceID, traceIDPattern)
	optPattern(bad, "logs", i, "span_id", l.SpanID, spanIDPattern)
	optPattern(bad, "logs", i, "order_id", l.OrderID, opaqueIDPattern)
	optPattern(bad, "logs", i, "event_id", l.EventID, eventIDPattern)
	optPattern(bad, "logs", i, "decision_id", l.DecisionID, opaqueIDPattern)
	optPattern(bad, "logs", i, "endpoint", l.Endpoint, endpointPattern)
	optSet(bad, "logs", i, "outcome", l.Outcome, outcomes)
	optPattern(bad, "logs", i, "call_slot", l.CallSlot, v.callSlot())
	optPattern(bad, "logs", i, "queue_slot", l.QueueSlot, queueSlotPattern)
	optPattern(bad, "logs", i, "datastore_slot", l.DatastoreSlot, datastoreSlotPattern)
	optSet(bad, "logs", i, "kind", l.Kind, datastoreKinds)
	optSet(bad, "logs", i, "op", l.Op, datastoreOps)
	if l.LatencyMS != nil && (*l.LatencyMS < 0 || math.IsNaN(*l.LatencyMS) || math.IsInf(*l.LatencyMS, 0)) {
		bad("logs[%d] latency_ms", i)
	}
}

func (v *episodeValidator) span(i int, s Span) {
	bad := v.bad
	if !traceIDPattern.MatchString(s.TraceID) || !spanIDPattern.MatchString(s.SpanID) || !serviceNamePattern.MatchString(s.Service) {
		bad("spans[%d] identity", i)
	}
	optPattern(bad, "spans", i, "parent_span_id", s.ParentSpanID, spanIDPattern)
	if !spanKinds[s.Kind] && s.Kind != otherValue || !spanStatuses[s.Status] && s.Status != otherValue || !validSpanName(s.Name) {
		bad("spans[%d] kind/status/name", i)
	}
	// arena keeps a span whose start is in the window; its end may run past it
	if !v.in(s.StartS) || math.IsNaN(s.EndS) || math.IsInf(s.EndS, 0) || s.EndS < s.StartS {
		bad("spans[%d] interval", i)
	}
	optSet(bad, "spans", i, "http_method", s.HTTPMethod, httpMethods)
	optPattern(bad, "spans", i, "http_route", s.HTTPRoute, endpointPattern)
	optSet(bad, "spans", i, "db_operation", s.DBOperation, datastoreOps)
	optPattern(bad, "spans", i, "call_slot", s.CallSlot, v.callSlot())
	optPattern(bad, "spans", i, "queue_slot", s.QueueSlot, queueSlotPattern)
	optPattern(bad, "spans", i, "datastore_slot", s.DatastoreSlot, datastoreSlotPattern)
	optPattern(bad, "spans", i, "message_id", s.MessageID, eventIDPattern)
}

func (v *episodeValidator) pod(i int, p PodStatus) {
	bad := v.bad
	if !v.in(p.ObservedS) || !serviceNamePattern.MatchString(p.Workload) || !objectNamePattern.MatchString(p.Pod) {
		bad("kubernetes.pods[%d]", i)
	}
	optSet(bad, "kubernetes.pods", i, "phase", p.Phase, podPhases)
	for _, c := range p.Containers {
		if !containerPattern.MatchString(c.Name) || c.RestartCount < 0 || !containerStates[c.State] {
			bad("kubernetes.pods[%d] container", i)
		}
		optSet(bad, "kubernetes.pods.container", i, "state_reason", c.StateReason, containerReasons)
		optSet(bad, "kubernetes.pods.container", i, "last_termination_reason", c.LastTerminationReason, containerReasons)
	}
}

func (v *episodeValidator) deployment(i int, d DeploymentStatus) {
	bad := v.bad
	if !v.in(d.ObservedS) || !serviceNamePattern.MatchString(d.Workload) {
		bad("kubernetes.deployments[%d]", i)
	}
	optSet(bad, "kubernetes.deployments", i, "available", d.Available, conditionValues)
	optSet(bad, "kubernetes.deployments", i, "progressing", d.Progressing, conditionValues)
	optSet(bad, "kubernetes.deployments", i, "progressing_reason", d.ProgressingReason, progressingReasons)
}

func (v *episodeValidator) event(i int, e KubernetesEvent) {
	bad := v.bad
	if !v.in(e.TS) || !objectNamePattern.MatchString(e.ObjectName) || !eventObjectKinds[e.ObjectKind] || e.Count < 0 {
		bad("kubernetes.events[%d]", i)
	}
	// arena always emits a type and reason (closedOr), never empty
	if e.Type == "" || e.Reason == "" {
		bad("kubernetes.events[%d] type/reason", i)
	}
	optSet(bad, "kubernetes.events", i, "type", e.Type, eventTypes)
	optSet(bad, "kubernetes.events", i, "reason", e.Reason, eventReasons)
}

func (v *episodeValidator) rollout(i int, r Rollout) {
	finite := func(x *float64) bool { return x == nil || (!math.IsNaN(*x) && !math.IsInf(*x, 0)) }
	if !serviceNamePattern.MatchString(r.Workload) || r.Revision < 0 || !finite(r.StartS) || !finite(r.EndS) {
		v.bad("kubernetes.rollouts[%d]", i)
	}
	if r.StartS != nil && r.EndS != nil && *r.EndS < *r.StartS {
		v.bad("kubernetes.rollouts[%d] ends before it starts", i)
	}
	optPattern(v.bad, "kubernetes.rollouts", i, "image_id", r.ImageID, imageIDPattern)
}

func optPattern(bad func(string, ...any), plane string, i int, field, v string, p *regexp.Regexp) {
	if v != "" && !p.MatchString(v) {
		bad("%s[%d] %s", plane, i, field)
	}
}

func optSet(bad func(string, ...any), plane string, i int, field, v string, allowed map[string]bool) {
	if v != "" && v != otherValue && !allowed[v] {
		bad("%s[%d] %s", plane, i, field)
	}
}
