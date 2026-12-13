package factory

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ResourceUsageSchema versions the episode CPU/memory record.
const ResourceUsageSchema = "arena.factory.resource-usage.v1"

// Per-workload resource signals: cpu_usage/<workload> (a counter) and
// memory_working_set/<workload> (a gauge), one pair for every world
// workload, all applicable and all required.
const (
	SignalCPUUsage         = "cpu_usage"
	SignalMemoryWorkingSet = "memory_working_set"
)

// Workload roles: the world's own workloads. Everything else in the episode
// namespace (the traffic generator, the OTel collector, the trace sink) is
// arena infrastructure and is excluded by name.
const (
	WorkloadRoleService     = "service"
	WorkloadRoleDatastore   = "datastore"
	WorkloadRoleAsyncBroker = "async_broker"
)

// infrastructureWorkloads are the arena infrastructure Deployments of an
// episode namespace: they run beside the world but are not the system
// under observation.
var infrastructureWorkloads = map[string]string{
	"arena-traffic":        "load generator (drives the world's traffic; not a world workload)",
	"otel-collector":       "telemetry infrastructure (OTel collector)",
	worldgen.TraceSinkName: "telemetry infrastructure (episode trace sink)",
}

// MaxResourceFetchFailureFraction is the largest share of a workload's
// poll rounds inside the window whose node read may fail before its
// collection counts as failed (COLLECTION_FAILED rather than a gap).
const MaxResourceFetchFailureFraction = 0.10

// Collection failure classes.
const (
	ResourceFailureNoNodes         = "KUBELET_NODE_LIST_FAILED"
	ResourceFailureFetch           = "KUBELET_RESOURCE_FETCH_FAILED"
	ResourceFailureWindowUncovered = "RESOURCE_SAMPLER_DID_NOT_COVER_WINDOW"
	ResourceFailurePods            = "POD_RESOURCE_READ_FAILED"
)

// Evidence notes of the resource derivation.
const (
	NoteResourceSource = "cpu_usage and memory_working_set are the kubelet's own cAdvisor readings (container_cpu_usage_seconds_total, container_memory_working_set_bytes) " +
		"from /metrics/resource, polled from the operator side for the episode namespace only; pause/sandbox containers are never reported by that endpoint, " +
		"and the traffic generator, OTel collector and trace sink are excluded as arena infrastructure"
	NoteResourceStep = "resource completeness expects one kubelet reading per 20 s (cAdvisor's 10 s housekeeping with up to 100% jitter, measured 10.0-19.9 s), " +
		"not the 15 s Prometheus step"
	NoteCPUDerivation = "cpu mean cores = reset-safe counter increase over the window's observed span; a decrease is a counter reset and the new value is the increase " +
		"since it (never negative); cpu peak cores = the largest increase rate between consecutive readings"
	NoteResourceRatios = "request utilization and limit saturation exist only where the container declares a positive request/limit; an absent or zero " +
		"denominator is NOT_APPLICABLE, never divided; observed_cpu_pressure / observed_memory_pressure are the worst limit saturation, NOT_APPLICABLE " +
		"(null) when no world workload declares that limit"
	NoteNoResourceEvidence = "no CPU/memory sampler ran for this episode: every cpu_usage and memory_working_set signal is MISSING, never zero"
)

// EvidenceValue is one derived value with its explicit evidence state.
// Value is set exactly when the state is OBSERVED_VALUE (non-zero) or
// OBSERVED_ZERO (zero); MISSING, NOT_APPLICABLE and COLLECTION_FAILED carry
// no value, and the last two always say why.
type EvidenceValue struct {
	State  SignalState `json:"state"`
	Value  *float64    `json:"value"`
	Reason string      `json:"reason,omitempty"`
}

func observedValue(v float64) EvidenceValue {
	if v == 0 {
		return EvidenceValue{State: SignalObservedZero, Value: &v}
	}

	return EvidenceValue{State: SignalObservedValue, Value: &v}
}

func missingValue(reason string) EvidenceValue {
	return EvidenceValue{State: SignalMissing, Reason: reason}
}

func notApplicableValue(reason string) EvidenceValue {
	return EvidenceValue{State: SignalNotApplicable, Reason: reason}
}

func failedValue(reason string) EvidenceValue {
	return EvidenceValue{State: SignalCollectionFailed, Reason: reason}
}

// observed reports whether the value is an observation (zero or not).
func (v EvidenceValue) observed() bool {
	return v.State == SignalObservedValue || v.State == SignalObservedZero
}

func (v EvidenceValue) validate() error {
	switch v.State {
	case SignalObservedValue:
		if v.Value == nil || *v.Value == 0 || math.IsNaN(*v.Value) || math.IsInf(*v.Value, 0) || *v.Value < 0 || v.Reason != "" {
			return fmt.Errorf("OBSERVED_VALUE needs a finite positive value and no reason")
		}
	case SignalObservedZero:
		if v.Value == nil || *v.Value != 0 || v.Reason != "" {
			return fmt.Errorf("OBSERVED_ZERO needs the value 0 and no reason")
		}
	case SignalMissing:
		if v.Value != nil {
			return fmt.Errorf("MISSING with a value")
		}
	case SignalNotApplicable, SignalCollectionFailed:
		if v.Value != nil || v.Reason == "" {
			return fmt.Errorf("%s needs a reason and no value", v.State)
		}
	default:
		return fmt.Errorf("unknown state %q", v.State)
	}

	return nil
}

// propagate is the state a value derived from inputs takes when an input is
// not observed: a failure dominates, then a missing input.
func propagate(inputs ...EvidenceValue) (EvidenceValue, bool) {
	for _, in := range inputs {
		if in.State == SignalCollectionFailed {
			return failedValue(in.Reason), false
		}
	}
	for _, in := range inputs {
		if in.State == SignalMissing {
			return missingValue(in.Reason), false
		}
	}
	for _, in := range inputs {
		if in.State == SignalNotApplicable {
			return notApplicableValue(in.Reason), false
		}
	}

	return EvidenceValue{}, true
}

// ratio divides an observed numerator by a declared denominator. An absent
// or zero denominator is NOT_APPLICABLE: nothing is ever divided by zero and
// no saturation is invented.
func ratio(num, den EvidenceValue, what string) EvidenceValue {
	if den.State == SignalNotApplicable {
		return notApplicableValue("no " + what + " declared")
	}
	if den.State == SignalObservedZero {
		return notApplicableValue(what + " is zero: no ratio")
	}
	if v, ok := propagate(den, num); !ok {
		return v
	}

	return observedValue(*num.Value / *den.Value)
}

// WorkloadResourceUsage is one world workload's CPU/memory evidence.
type WorkloadResourceUsage struct {
	Workload     string   `json:"workload"`
	Role         string   `json:"role"`
	Node         string   `json:"node,omitempty"`
	Pods         []string `json:"pods"`
	CPUSignal    string   `json:"cpu_signal"`
	MemorySignal string   `json:"memory_signal"`

	CPUMeanCores          EvidenceValue `json:"cpu_mean_cores"`
	CPUPeakCores          EvidenceValue `json:"cpu_peak_cores"`
	CPUCounterResets      *int          `json:"cpu_counter_resets"`
	MemoryMeanBytes       EvidenceValue `json:"memory_working_set_mean_bytes"`
	MemoryPeakBytes       EvidenceValue `json:"memory_working_set_peak_bytes"`
	CPURequestCores       EvidenceValue `json:"cpu_request_cores"`
	CPULimitCores         EvidenceValue `json:"cpu_limit_cores"`
	MemoryRequestBytes    EvidenceValue `json:"memory_request_bytes"`
	MemoryLimitBytes      EvidenceValue `json:"memory_limit_bytes"`
	CPURequestUtil        EvidenceValue `json:"cpu_request_utilization"`
	CPULimitSaturation    EvidenceValue `json:"cpu_limit_saturation"`
	MemoryRequestUtil     EvidenceValue `json:"memory_request_utilization"`
	MemoryLimitSaturation EvidenceValue `json:"memory_limit_saturation"`
}

func (w WorkloadResourceUsage) values() map[string]EvidenceValue {
	return map[string]EvidenceValue{
		"cpu_mean_cores": w.CPUMeanCores, "cpu_peak_cores": w.CPUPeakCores,
		"memory_working_set_mean_bytes": w.MemoryMeanBytes, "memory_working_set_peak_bytes": w.MemoryPeakBytes,
		"cpu_request_cores": w.CPURequestCores, "cpu_limit_cores": w.CPULimitCores,
		"memory_request_bytes": w.MemoryRequestBytes, "memory_limit_bytes": w.MemoryLimitBytes,
		"cpu_request_utilization": w.CPURequestUtil, "cpu_limit_saturation": w.CPULimitSaturation,
		"memory_request_utilization": w.MemoryRequestUtil, "memory_limit_saturation": w.MemoryLimitSaturation,
	}
}

// ExcludedWorkload is a workload seen in the episode namespace that is not
// part of the world.
type ExcludedWorkload struct {
	Workload string `json:"workload"`
	Reason   string `json:"reason"`
}

// ResourceUsageRecord is the episode's CPU/memory evidence: how it was
// collected and, per world workload, what it shows.
type ResourceUsageRecord struct {
	Schema       string             `json:"resource_usage_schema"`
	Source       string             `json:"source"`
	CPUMetric    string             `json:"cpu_metric"`
	MemoryMetric string             `json:"memory_metric"`
	Namespace    string             `json:"namespace"`
	Window       CompletenessWindow `json:"window"`
	// SourceStepSeconds is the reading cadence the completeness
	// expectation uses.
	SourceStepSeconds float64 `json:"source_step_seconds"`
	// PollIntervalSeconds is null when no sampler ran.
	PollIntervalSeconds *float64 `json:"poll_interval_seconds"`
	Nodes               []string `json:"nodes"`
	RoundsInWindow      int      `json:"rounds_in_window"`
	FetchesInWindow     int      `json:"fetches_in_window"`
	FailedFetches       int      `json:"failed_fetches_in_window"`
	// CollectionError is the sampler-level failure, if any.
	CollectionError   string                  `json:"collection_error,omitempty"`
	PodsError         string                  `json:"pods_error,omitempty"`
	IgnoredSamples    int                     `json:"ignored_samples"`
	ExcludedWorkloads []ExcludedWorkload      `json:"excluded_workloads"`
	Workloads         []WorkloadResourceUsage `json:"workloads"`
	// World totals: observed only when every workload's input is.
	TotalCPUMeanCores    EvidenceValue `json:"total_cpu_mean_cores"`
	TotalMemoryMeanBytes EvidenceValue `json:"total_memory_working_set_mean_bytes"`
	// CPUPressure / MemoryPressure are the worst limit saturation over the
	// workloads that declare that limit; NOT_APPLICABLE when none does.
	CPUPressure    EvidenceValue `json:"cpu_pressure"`
	MemoryPressure EvidenceValue `json:"memory_pressure"`
}

// Validate checks the record's internal consistency.
func (r ResourceUsageRecord) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: resource usage: %s", ErrInvalidDQSidecar, fmt.Sprintf(format, args...))
	}
	if r.Schema != ResourceUsageSchema || r.CPUMetric != resourceusage.CPUMetric || r.MemoryMetric != resourceusage.MemoryMetric {
		return bad("schema %q metrics %q/%q", r.Schema, r.CPUMetric, r.MemoryMetric)
	}
	if r.Namespace == "" || !r.Window.End.After(r.Window.Start) || r.SourceStepSeconds <= 0 {
		return bad("namespace, window and source step are required")
	}
	if r.FailedFetches > r.FetchesInWindow || r.RoundsInWindow < 0 || r.IgnoredSamples < 0 {
		return bad("fetch counts")
	}
	if r.ExcludedWorkloads == nil || r.Workloads == nil || len(r.Workloads) == 0 {
		return bad("workload lists are required")
	}
	for i, w := range r.Workloads {
		if i > 0 && r.Workloads[i-1].Workload >= w.Workload {
			return bad("workloads must be sorted and unique")
		}
		if w.CPUSignal != SignalCPUUsage+"/"+w.Workload || w.MemorySignal != SignalMemoryWorkingSet+"/"+w.Workload || w.Pods == nil {
			return bad("workload %s signals/pods", w.Workload)
		}
		for name, v := range w.values() {
			if err := v.validate(); err != nil {
				return bad("workload %s %s: %v", w.Workload, name, err)
			}
		}
		if w.CPUCounterResets != nil && *w.CPUCounterResets < 0 {
			return bad("workload %s negative reset count", w.Workload)
		}
	}
	for name, v := range map[string]EvidenceValue{"total_cpu_mean_cores": r.TotalCPUMeanCores, "total_memory_working_set_mean_bytes": r.TotalMemoryMeanBytes,
		"cpu_pressure": r.CPUPressure, "memory_pressure": r.MemoryPressure} {
		if err := v.validate(); err != nil {
			return bad("%s: %v", name, err)
		}
	}

	return nil
}

// resourceWorkload is one expected world workload.
type resourceWorkload struct{ name, role string }

// expectedResourceWorkloads are the world's own workloads, each one
// Deployment of the materialized world: every service, every datastore and
// the dedicated async broker (RabbitMQ / Kafka; Redis Streams rides on a
// datastore).
func expectedResourceWorkloads(w worldgen.WorldSpec) []resourceWorkload {
	var out []resourceWorkload
	for _, s := range w.Services {
		out = append(out, resourceWorkload{s.Name, WorkloadRoleService})
	}
	for _, d := range w.Datastores {
		out = append(out, resourceWorkload{d.Name, WorkloadRoleDatastore})
	}
	if t := w.AsyncTransport; t != nil && (t.Provider == "rabbitmq" || t.Provider == "kafka") && t.ResourceName != "" {
		out = append(out, resourceWorkload{t.ResourceName, WorkloadRoleAsyncBroker})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })

	return out
}

// resourceSeriesKey identifies one container's readings of one metric.
type resourceSeriesKey struct{ pod, container string }

// derivedResources is the resource part of a live episode's evidence.
type derivedResources struct {
	expectations []SignalExpectation
	collections  map[string]SignalCollection
	// resets overrides the counter reset count of a cpu signal: its
	// completeness samples are the reset-free cumulative increase, so the
	// true per-container resets are counted here.
	resets map[string]int
	record ResourceUsageRecord
	notes  []string
}

// deriveResources classifies and derives the world workloads' CPU/memory
// over the observation window from the sampler's evidence (nil when none
// ran). Only readings of the episode's own namespace, inside the window, of
// world workloads count.
func deriveResources(episodeID string, world worldgen.WorldSpec, ev *resourceusage.Evidence, start, end time.Time) (derivedResources, error) {
	namespace, err := materialize.EpisodeNamespace(episodeID)
	if err != nil {
		return derivedResources{}, fmt.Errorf("%w: episode namespace: %v", ErrInvalidLiveEvidence, err)
	}
	if ev != nil && ev.Namespace != namespace {
		return derivedResources{}, fmt.Errorf("%w: resource evidence of namespace %q is not episode %s's namespace %q", ErrInvalidLiveEvidence, ev.Namespace, episodeID, namespace)
	}
	step := resourceusage.SourceStep
	out := derivedResources{
		collections: map[string]SignalCollection{},
		resets:      map[string]int{},
		record: ResourceUsageRecord{
			Schema: ResourceUsageSchema, Source: resourceusage.Source,
			CPUMetric: resourceusage.CPUMetric, MemoryMetric: resourceusage.MemoryMetric,
			Namespace: namespace, Window: CompletenessWindow{Start: start.UTC(), End: end.UTC()},
			SourceStepSeconds: step.Seconds(), Nodes: []string{},
			ExcludedWorkloads: []ExcludedWorkload{}, Workloads: []WorkloadResourceUsage{},
		},
		notes: []string{NoteResourceSource, NoteResourceStep, NoteCPUDerivation, NoteResourceRatios},
	}
	rec := &out.record
	expected := expectedResourceWorkloads(world)
	isExpected := map[string]bool{}
	for _, w := range expected {
		isExpected[w.name] = true
	}
	inWindow := func(t time.Time) bool { return !t.Before(start) && !t.After(end) }

	// Pod -> workload and node, from the pod read.
	podWorkload, podNode := map[string]string{}, map[string]string{}
	workloadPods := map[string][]resourceusage.Pod{}
	samples := map[string]map[string]map[resourceSeriesKey][]Sample{} // metric -> workload -> series
	failedRoundsByNode, rounds := map[string]int{}, 0
	anyFailedRounds := 0
	excluded := map[string]string{}
	collectionError := ""
	if ev == nil {
		out.notes = append(out.notes, NoteNoResourceEvidence)
	} else {
		poll := ev.PollInterval.Seconds()
		rec.PollIntervalSeconds = &poll
		rec.Nodes = append(rec.Nodes, ev.Nodes...)
		rec.PodsError = ev.PodsError
		for _, p := range ev.Pods {
			w := p.Workload
			if w == "" {
				w = resourceusage.WorkloadOfPodName(p.Name)
			}
			podWorkload[p.Name], podNode[p.Name] = w, p.Node
			workloadPods[w] = append(workloadPods[w], p)
		}
		workloadOf := func(pod string) string {
			if w, ok := podWorkload[pod]; ok {
				return w
			}

			return resourceusage.WorkloadOfPodName(pod)
		}
		switch {
		case ev.NodesError != "":
			collectionError = ResourceFailureNoNodes + ": " + ev.NodesError
		default:
			for _, r := range ev.Rounds {
				if !inWindow(r.At) {
					continue
				}
				rounds++
				roundFailed := false
				for _, f := range r.Fetches {
					rec.FetchesInWindow++
					if f.Error != "" {
						rec.FailedFetches++
						failedRoundsByNode[f.Node]++
						roundFailed = true
					}
				}
				if roundFailed {
					anyFailedRounds++
				}
			}
			// Readings: dedupe by (series, reading instant) across rounds.
			seen := map[string]bool{}
			for _, r := range ev.Rounds {
				for _, f := range r.Fetches {
					for _, s := range f.Samples {
						switch {
						case s.Namespace != namespace:
							rec.IgnoredSamples++ // another namespace never counts

							continue
						case s.Container == "" || s.Container == "POD":
							rec.IgnoredSamples++ // pause/sandbox container

							continue
						case !inWindow(s.At):
							continue
						}
						w := workloadOf(s.Pod)
						if !isExpected[w] {
							reason, ok := infrastructureWorkloads[w]
							if !ok {
								reason = "not a workload of the generated world"
							}
							excluded[w] = reason

							continue
						}
						id := fmt.Sprintf("%s|%s|%s|%d", s.Metric, s.Pod, s.Container, s.At.UnixNano())
						if seen[id] {
							continue
						}
						seen[id] = true
						if samples[s.Metric] == nil {
							samples[s.Metric] = map[string]map[resourceSeriesKey][]Sample{}
						}
						if samples[s.Metric][w] == nil {
							samples[s.Metric][w] = map[resourceSeriesKey][]Sample{}
						}
						k := resourceSeriesKey{s.Pod, s.Container}
						samples[s.Metric][w][k] = append(samples[s.Metric][w][k], Sample{At: s.At.UTC(), Value: s.Value})
					}
				}
			}
			if rounds == 0 {
				collectionError = ResourceFailureWindowUncovered
			}
		}
	}
	rec.RoundsInWindow = rounds
	rec.CollectionError = collectionError
	for w, reason := range excluded {
		rec.ExcludedWorkloads = append(rec.ExcludedWorkloads, ExcludedWorkload{Workload: w, Reason: reason})
	}
	sort.Slice(rec.ExcludedWorkloads, func(i, j int) bool { return rec.ExcludedWorkloads[i].Workload < rec.ExcludedWorkloads[j].Workload })

	for _, w := range expected {
		u := WorkloadResourceUsage{Workload: w.name, Role: w.role, Pods: []string{},
			CPUSignal: SignalCPUUsage + "/" + w.name, MemorySignal: SignalMemoryWorkingSet + "/" + w.name}
		pods := workloadPods[w.name]
		podSet := map[string]bool{}
		for _, p := range pods {
			podSet[p.Name] = true
			if u.Node == "" {
				u.Node = p.Node
			}
		}
		for _, m := range []string{resourceusage.CPUMetric, resourceusage.MemoryMetric} {
			for k := range samples[m][w.name] {
				podSet[k.pod] = true
			}
		}
		for p := range podSet {
			u.Pods = append(u.Pods, p)
		}
		sort.Strings(u.Pods)

		// Collection failure: no sampler-level evidence, or too many of
		// the window's reads of this workload's node failed.
		failure := ""
		switch {
		case ev == nil:
		case collectionError != "":
			failure = collectionError
		default:
			failedRounds := anyFailedRounds
			if u.Node != "" {
				failedRounds = failedRoundsByNode[u.Node]
			}
			if float64(failedRounds) > MaxResourceFetchFailureFraction*float64(rounds) {
				failure = fmt.Sprintf("%s: %d of %d in-window rounds failed for node %q", ResourceFailureFetch, failedRounds, rounds, u.Node)
			}
		}

		cpuSignal := SignalExpectation{Signal: u.CPUSignal, Kind: SignalCounter, Applicable: true, WindowStart: start, WindowEnd: end, Step: step}
		memSignal := SignalExpectation{Signal: u.MemorySignal, Kind: SignalGauge, Applicable: true, WindowStart: start, WindowEnd: end, Step: step}
		out.expectations = append(out.expectations, cpuSignal, memSignal)

		cpu := deriveCPU(samples[resourceusage.CPUMetric][w.name])
		mem := deriveMemory(samples[resourceusage.MemoryMetric][w.name])
		if ev != nil {
			out.collections[u.CPUSignal] = SignalCollection{Samples: cpu.cumulative, Failed: failure != "", FailureClass: failure}
			out.collections[u.MemorySignal] = SignalCollection{Samples: mem.samples, Failed: failure != "", FailureClass: failure}
			out.resets[u.CPUSignal] = cpu.resets
		}

		switch {
		case failure != "":
			u.CPUMeanCores, u.CPUPeakCores = failedValue(failure), failedValue(failure)
			u.MemoryMeanBytes, u.MemoryPeakBytes = failedValue(failure), failedValue(failure)
		default:
			u.CPUMeanCores, u.CPUPeakCores = cpu.mean, cpu.peak
			u.MemoryMeanBytes, u.MemoryPeakBytes = mem.mean, mem.peak
			if len(cpu.cumulative) > 0 {
				r := cpu.resets
				u.CPUCounterResets = &r
			}
		}

		u.CPURequestCores, u.CPULimitCores, u.MemoryRequestBytes, u.MemoryLimitBytes = declaredResources(ev, pods)
		u.CPURequestUtil = ratio(u.CPUMeanCores, u.CPURequestCores, "CPU request")
		u.CPULimitSaturation = ratio(u.CPUPeakCores, u.CPULimitCores, "CPU limit")
		u.MemoryRequestUtil = ratio(u.MemoryPeakBytes, u.MemoryRequestBytes, "memory request")
		u.MemoryLimitSaturation = ratio(u.MemoryPeakBytes, u.MemoryLimitBytes, "memory limit")
		rec.Workloads = append(rec.Workloads, u)
	}

	rec.TotalCPUMeanCores = total(rec.Workloads, func(w WorkloadResourceUsage) EvidenceValue { return w.CPUMeanCores })
	rec.TotalMemoryMeanBytes = total(rec.Workloads, func(w WorkloadResourceUsage) EvidenceValue { return w.MemoryMeanBytes })
	rec.CPUPressure = pressure(rec.Workloads, "CPU",
		func(w WorkloadResourceUsage) EvidenceValue { return w.CPULimitCores },
		func(w WorkloadResourceUsage) EvidenceValue { return w.CPULimitSaturation })
	rec.MemoryPressure = pressure(rec.Workloads, "memory",
		func(w WorkloadResourceUsage) EvidenceValue { return w.MemoryLimitBytes },
		func(w WorkloadResourceUsage) EvidenceValue { return w.MemoryLimitSaturation })

	return out, rec.Validate()
}

// cpuDerivation is one workload's CPU evidence.
type cpuDerivation struct {
	// cumulative is the workload's reset-safe cumulative CPU seconds since
	// its first in-window reading, one sample per reading instant.
	cumulative []Sample
	resets     int
	mean, peak EvidenceValue
}

// deriveCPU derives a workload's CPU usage from its containers' counters.
// Each container's counter is read on its own: a decrease is a reset (the
// container restarted) and the new value is the increase since it, so the
// usage is never negative. A container's first in-window reading only
// anchors it.
func deriveCPU(series map[resourceSeriesKey][]Sample) cpuDerivation {
	out := cpuDerivation{mean: missingValue("no kubelet CPU reading of the workload in the window"), peak: missingValue("no kubelet CPU reading of the workload in the window")}
	type event struct {
		at  time.Time
		inc float64
	}
	var events []event
	peak, peakOK := 0.0, false
	keys := make([]resourceSeriesKey, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].pod < keys[j].pod || keys[i].pod == keys[j].pod && keys[i].container < keys[j].container
	})
	for _, k := range keys {
		s := append([]Sample(nil), series[k]...)
		sort.Slice(s, func(i, j int) bool { return s[i].At.Before(s[j].At) })
		events = append(events, event{s[0].At, 0})
		for i := 1; i < len(s); i++ {
			d := s[i].Value - s[i-1].Value
			if d < 0 {
				out.resets++
				d = s[i].Value
			}
			events = append(events, event{s[i].At, d})
			if dt := s[i].At.Sub(s[i-1].At).Seconds(); dt > 0 {
				peak, peakOK = math.Max(peak, d/dt), true
			}
		}
	}
	if len(events) == 0 {
		return out
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	cum := 0.0
	for _, e := range events {
		cum += e.inc
		if n := len(out.cumulative); n > 0 && out.cumulative[n-1].At.Equal(e.at) {
			out.cumulative[n-1].Value = cum

			continue
		}
		out.cumulative = append(out.cumulative, Sample{At: e.at, Value: cum})
	}
	span := events[len(events)-1].at.Sub(events[0].at).Seconds()
	if span <= 0 || !peakOK {
		reason := "fewer than two kubelet CPU readings of the workload in the window: no rate"
		out.mean, out.peak = missingValue(reason), missingValue(reason)

		return out
	}
	out.mean, out.peak = observedValue(cum/span), observedValue(peak)

	return out
}

// memoryDerivation is one workload's working-set evidence.
type memoryDerivation struct {
	samples    []Sample
	mean, peak EvidenceValue
}

// deriveMemory reads a workload's working set. Workload pods run one
// container; were several running, each reading is its own sample.
func deriveMemory(series map[resourceSeriesKey][]Sample) memoryDerivation {
	out := memoryDerivation{mean: missingValue("no kubelet working-set reading of the workload in the window"), peak: missingValue("no kubelet working-set reading of the workload in the window")}
	for _, s := range series {
		out.samples = append(out.samples, s...)
	}
	if len(out.samples) == 0 {
		return out
	}
	sort.SliceStable(out.samples, func(i, j int) bool { return out.samples[i].At.Before(out.samples[j].At) })
	sum, peak := 0.0, 0.0
	for _, s := range out.samples {
		sum += s.Value
		peak = math.Max(peak, s.Value)
	}
	out.mean, out.peak = observedValue(sum/float64(len(out.samples))), observedValue(peak)

	return out
}

// declaredResources is a workload's declared CPU/memory requests and limits
// (CPU in cores, memory in bytes), from its pod. A pod request is the sum of
// its containers' declared requests (NOT_APPLICABLE when none declares
// one); a pod limit exists only when every container declares it.
func declaredResources(ev *resourceusage.Evidence, pods []resourceusage.Pod) (cpuReq, cpuLim, memReq, memLim EvidenceValue) {
	switch {
	case ev == nil:
		m := missingValue("no pod resource read")

		return m, m, m, m
	case ev.PodsError != "":
		f := failedValue(ResourceFailurePods)

		return f, f, f, f
	case len(pods) == 0:
		m := missingValue("the workload's pod was not in the namespace's pod read")

		return m, m, m, m
	}
	pod := pods[0]
	for _, p := range pods[1:] {
		if p.Name < pod.Name {
			pod = p
		}
	}
	sum := func(get func(resourceusage.Container) *int64, scale float64, every bool, what string) EvidenceValue {
		total, declared := int64(0), 0
		for _, c := range pod.Containers {
			if v := get(c); v != nil {
				total += *v
				declared++
			}
		}
		switch {
		case declared == 0:
			return notApplicableValue("no container declares a " + what)
		case every && declared != len(pod.Containers):
			return notApplicableValue("not every container declares a " + what)
		}

		return observedValue(float64(total) / scale)
	}

	return sum(func(c resourceusage.Container) *int64 { return c.CPURequestMilli }, 1000, false, "CPU request"),
		sum(func(c resourceusage.Container) *int64 { return c.CPULimitMilli }, 1000, true, "CPU limit"),
		sum(func(c resourceusage.Container) *int64 { return c.MemoryRequestBytes }, 1, false, "memory request"),
		sum(func(c resourceusage.Container) *int64 { return c.MemoryLimitBytes }, 1, true, "memory limit")
}

// total sums a per-workload value; any unobserved input makes the total
// unobserved with that input's state.
func total(ws []WorkloadResourceUsage, get func(WorkloadResourceUsage) EvidenceValue) EvidenceValue {
	inputs := make([]EvidenceValue, 0, len(ws))
	sum := 0.0
	for _, w := range ws {
		v := get(w)
		inputs = append(inputs, v)
		if v.observed() {
			sum += *v.Value
		}
	}
	if v, ok := propagate(inputs...); !ok {
		if v.State == SignalNotApplicable {
			return missingValue(v.Reason)
		}

		return v
	}

	return observedValue(sum)
}

// pressure is the worst limit saturation over the workloads that declare
// the limit. No declared limit anywhere is NOT_APPLICABLE; an unknown
// limit or saturation makes it unknown.
func pressure(ws []WorkloadResourceUsage, what string, limit, saturation func(WorkloadResourceUsage) EvidenceValue) EvidenceValue {
	var limited []EvidenceValue
	for _, w := range ws {
		l := limit(w)
		switch l.State {
		case SignalNotApplicable:
			continue
		case SignalObservedZero:
			continue // a zero limit is no denominator
		case SignalMissing, SignalCollectionFailed:
			return EvidenceValue{State: l.State, Reason: "the " + what + " limit of " + w.Workload + " is unknown: " + l.Reason}
		}
		limited = append(limited, saturation(w))
	}
	if len(limited) == 0 {
		return notApplicableValue("no world workload declares a positive " + what + " limit: no saturation exists")
	}
	if v, ok := propagate(limited...); !ok {
		return v
	}
	worst := 0.0
	for _, v := range limited {
		worst = math.Max(worst, *v.Value)
	}

	return observedValue(worst)
}

// checkResourceRecordAgainst verifies a record covers exactly the world's
// workloads and that every one of their signals is in the completeness
// report.
func checkResourceRecordAgainst(r ResourceUsageRecord, world worldgen.WorldSpec, t *TelemetryCompletenessReport) error {
	expected := expectedResourceWorkloads(world)
	if len(expected) != len(r.Workloads) {
		return fmt.Errorf("resource record covers %d workloads, the world has %d", len(r.Workloads), len(expected))
	}
	for i, w := range expected {
		if r.Workloads[i].Workload != w.name || r.Workloads[i].Role != w.role {
			return fmt.Errorf("resource record workload %q (%s) is not the world's %q (%s)", r.Workloads[i].Workload, r.Workloads[i].Role, w.name, w.role)
		}
	}
	if t == nil {
		return nil
	}
	have := map[string]bool{}
	for _, s := range t.Signals {
		have[s.Signal] = true
	}
	for _, w := range r.Workloads {
		if !have[w.CPUSignal] || !have[w.MemorySignal] {
			return errors.New("telemetry completeness lacks the resource signals of workload " + w.Workload)
		}
	}

	return nil
}
