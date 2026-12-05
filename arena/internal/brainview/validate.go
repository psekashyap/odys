package brainview

import (
	"fmt"
	"math"
	"regexp"
)

// Validate re-checks every value of a view against the projection
// vocabularies. Marshal refuses a view that fails, so a BrainView assembled
// by hand rather than by Build still cannot serialize a value the projectors
// would not have produced.
func (v BrainView) Validate() error {
	var errs []string
	bad := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if v.SchemaVersion != SchemaVersion {
		bad("schema_version %q", v.SchemaVersion)
	}
	if !v.Window.valid() {
		bad("window")
	}
	v.validatePlanes(bad, factoryRules, v.Window, len(v.Metrics))
	for i, s := range v.Metrics {
		validateSeries(bad, factoryRules, i, s.Name, s.labelValues(), s.Samples, v.Window)
	}
	v.validateTracesAndKubernetes(bad, factoryRules)

	if len(errs) > 0 {
		return fmt.Errorf("%w: %v", ErrInvalidView, errs)
	}

	return nil
}

// validatePlanes checks the completeness block and the log plane under a
// profile's rules. The metric and trace planes are checked by the callers,
// in the same order as before.
func (v BrainView) validatePlanes(bad func(string, ...any), rules projectionRules, w Window, metricRecords int) {
	c := v.Completeness
	for _, p := range []struct {
		name    string
		pc      PlaneCompleteness
		records int
	}{
		{"logs", c.Logs, len(v.Logs)},
		{"metrics", c.Metrics, metricRecords},
		{"traces", c.Traces, len(v.Traces)},
		{"kubernetes", c.Kubernetes, len(v.Kubernetes.Pods) + len(v.Kubernetes.Deployments) + len(v.Kubernetes.Events)},
	} {
		switch p.pc.Status {
		case PlaneComplete:
			if p.pc.Covered == nil || !p.pc.Covered.Start.Equal(w.Start) || !p.pc.Covered.End.Equal(w.End) {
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

	for i, r := range v.Logs {
		if !logEvents[r.Event] || !w.contains(r.At) {
			bad("logs[%d]: event/time", i)
		}
		checkPattern(bad, "logs.service", r.Service, serviceNamePattern, true)
		checkClosed(bad, "logs.role", r.Role, serviceRoles)
		checkPattern(bad, "logs.request_id", r.RequestID, requestIDPattern, false)
		checkPattern(bad, "logs.event_id", r.EventID, eventIDPattern, false)
		checkPattern(bad, "logs.order_id", r.OrderID, opaqueIDPattern, false)
		checkPattern(bad, "logs.decision_id", r.DecisionID, opaqueIDPattern, false)
		checkTraceIDs(bad, "logs", r.TraceID, r.SpanID, "")
		checkPattern(bad, "logs.endpoint", r.Endpoint, endpointPattern, false)
		checkClosed(bad, "logs.outcome", r.Outcome, outcomes)
		checkPattern(bad, "logs.call_slot", r.CallSlot, rules.callSlot, false)
		checkPattern(bad, "logs.queue_slot", r.QueueSlot, queueSlotPattern, false)
		checkPattern(bad, "logs.datastore_slot", r.DatastoreSlot, datastoreSlotPattern, false)
		checkClosed(bad, "logs.kind", r.DatastoreKind, datastoreKinds)
		checkClosed(bad, "logs.op", r.Op, datastoreOps)
		if r.LatencyMS != nil && (math.IsNaN(*r.LatencyMS) || math.IsInf(*r.LatencyMS, 0) || *r.LatencyMS < 0) {
			bad("logs[%d]: latency", i)
		}
	}
}

// validateTracesAndKubernetes checks the trace and Kubernetes planes.
func (v BrainView) validateTracesAndKubernetes(bad func(string, ...any), r projectionRules) {
	for i, s := range v.Traces {
		if s.TraceID == "" || s.SpanID == "" {
			bad("traces[%d]: ids", i)
		}
		checkTraceIDs(bad, "traces", s.TraceID, s.SpanID, s.ParentSpanID)
		checkPattern(bad, "traces.service", s.Service, serviceNamePattern, true)
		if projectSpanName(s.Name) != s.Name && s.Name != otherValue {
			bad("traces[%d]: name", i)
		}
		checkClosed(bad, "traces.kind", s.Kind, spanKinds)
		checkClosed(bad, "traces.status", s.Status, spanStatuses)
		checkClosed(bad, "traces.http_method", s.HTTPMethod, httpMethods)
		checkPattern(bad, "traces.http_route", s.HTTPRoute, endpointPattern, false)
		checkClosed(bad, "traces.db_operation", s.DBOperation, datastoreOps)
		checkPattern(bad, "traces.call_slot", s.CallSlot, r.callSlot, false)
		checkPattern(bad, "traces.queue_slot", s.QueueSlot, queueSlotPattern, false)
		checkPattern(bad, "traces.datastore_slot", s.DatastoreSlot, datastoreSlotPattern, false)
		checkPattern(bad, "traces.message_id", s.MessageID, eventIDPattern, false)
	}

	k := v.Kubernetes
	for _, p := range k.Pods {
		checkPattern(bad, "pods.workload", p.Workload, serviceNamePattern, true)
		checkPattern(bad, "pods.pod", p.Pod, objectNamePattern, true)
		checkClosed(bad, "pods.phase", p.Phase, podPhases)
		for _, c := range p.Containers {
			checkPattern(bad, "pods.container", c.Name, containerPattern, true)
			if c.State != "running" && c.State != "waiting" && c.State != "terminated" && c.State != "unknown" {
				bad("pods.container.state %q", c.State)
			}
			checkClosed(bad, "pods.container.reason", c.StateReason, containerReasons)
			checkClosed(bad, "pods.container.last_reason", c.LastTerminationReason, containerReasons)
		}
	}
	for _, d := range k.Deployments {
		checkPattern(bad, "deployments.workload", d.Workload, serviceNamePattern, true)
		checkClosed(bad, "deployments.available", d.Available, conditionValues)
		checkClosed(bad, "deployments.progressing", d.Progressing, conditionValues)
		checkClosed(bad, "deployments.progressing_reason", d.ProgressingReason, progressingReasons)
	}
	validateRollouts(bad, k.Rollouts)
	for _, e := range k.Events {
		checkClosed(bad, "events.type", e.Type, eventTypes)
		checkClosed(bad, "events.reason", e.Reason, eventReasons)
		if !eventObjectKinds[e.ObjectKind] {
			bad("events.object_kind %q", e.ObjectKind)
		}
		checkPattern(bad, "events.object_name", e.ObjectName, objectNamePattern, true)
	}

}

// labelValues is the series' named labels by Prometheus label name.
func (s MetricSeries) labelValues() map[string]string {
	return map[string]string{
		"service": s.Service, "endpoint": s.Endpoint, "status": s.Status,
		"call_slot": s.CallSlot, "queue_slot": s.QueueSlot, "datastore_slot": s.DatastoreSlot,
		"kind": s.DatastoreKind, "op": s.Op, "outcome": s.Outcome, "reason": s.Reason, "le": s.BucketLE,
	}
}

// validateSeries checks one metric series against a profile's catalogue:
// its name, exactly its schema's labels with projectable values, and every
// sample inside the metric window w.
func validateSeries(bad func(string, ...any), r projectionRules, i int, name string, values map[string]string, samples []Sample, w Window) {
	labels, ok := r.metricSchema(name)
	if !ok {
		bad("metrics[%d]: name %q", i, name)

		return
	}
	allowed := map[string]bool{}
	for _, l := range labels {
		allowed[l] = true
	}
	for key, value := range values {
		if value == "" {
			if allowed[key] {
				bad("metrics[%d]: missing label %s", i, key)
			}

			continue
		}
		if !allowed[key] {
			bad("metrics[%d]: label %s not in schema", i, key)

			continue
		}
		if got, ok := r.projectLabel(key, value); !ok || got != value {
			bad("metrics[%d]: label %s value", i, key)
		}
	}
	for _, smp := range samples {
		if !w.contains(smp.At) || math.IsNaN(smp.Value) || math.IsInf(smp.Value, 0) {
			bad("metrics[%d]: sample", i)
		}
	}
}

func checkPattern(bad func(string, ...any), what, v string, p *regexp.Regexp, required bool) {
	if v == "" {
		if required {
			bad("%s: required", what)
		}

		return
	}
	if !p.MatchString(v) {
		bad("%s: value rejected", what)
	}
}

func checkClosed(bad func(string, ...any), what, v string, allowed map[string]bool) {
	if v != "" && v != otherValue && !allowed[v] {
		bad("%s: value rejected", what)
	}
}

func checkTraceIDs(bad func(string, ...any), what, traceID, spanID, parent string) {
	if traceID != "" && validTraceID(traceID) == "" {
		bad("%s: trace_id", what)
	}
	for _, id := range []string{spanID, parent} {
		if id != "" && validSpanID(id) == "" {
			bad("%s: span id", what)
		}
	}
}
