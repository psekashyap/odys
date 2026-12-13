// Package brainplane is the Brain-safe plane of ODYS. It reads only the
// brain/ partition of an ODYS bundle and serves /api/v1/brain/*.
//
// Every type here is a dedicated, explicitly named struct that mirrors the
// arena.brainview.v1 allowlist (arena/internal/brainview) field for field,
// with one deliberate projection: absolute instants are replaced by seconds
// relative to the observation window start, so run order cannot reveal an
// episode's arm. The package must never import evalplane (pinned by
// internal/boundary_test.go) and its DTOs carry no any, map or raw JSON.
package brainplane

// EpisodeSchema identifies one projected Brain episode in a bundle: the
// chunked layout of chunked.go.
const EpisodeSchema = "odys.brain.episode.v2"

// BrainViewSchema is the arena serialization the projection is taken from.
const BrainViewSchema = "arena.brainview.v1"

// Episode is everything the Brain may see for one observation window.
type Episode struct {
	Schema       string         `json:"schema"`
	EpisodeID    string         `json:"episode_id"`
	Origin       Origin         `json:"origin"`
	Window       Window         `json:"window"`
	Completeness Completeness   `json:"completeness"`
	Metrics      []MetricSeries `json:"metrics"`
	Logs         []LogRecord    `json:"logs"`
	Spans        []Span         `json:"spans"`
	Kubernetes   KubernetesView `json:"kubernetes"`
}

// Origin binds the projection to the BrainView it was taken from.
type Origin struct {
	// Kind is SEALED_ARCHIVE or SYNTHETIC_FIXTURE.
	Kind            string `json:"kind"`
	BrainViewSchema string `json:"brainview_schema"`
	BrainViewSHA256 string `json:"brainview_sha256"`
}

// Window is the observation window in relative seconds: [0, DurationS].
//
// Profile and MetricsFromS exist only for the dual-cadence BRAIN_5S
// projection (Profile "BRAIN_5S", StepS 5): MetricsFromS is the relative
// start of the view's bounded metric pre-roll (window.metrics_from, at most
// MaxMetricPreroll before 0), so metric samples may lie in
// [MetricsFromS, DurationS]; every other plane stays in [0, DurationS]. A
// 72427b7 projection has neither (Profile "" and MetricsFromS 0), so its
// bytes are unchanged.
type Window struct {
	DurationS    float64 `json:"duration_s"`
	StepS        float64 `json:"step_s"`
	Profile      string  `json:"profile,omitempty"`
	MetricsFromS float64 `json:"metrics_from_s,omitempty"`
}

// Projection profiles (arena brainview.Profile). The 72427b7 projection is
// the empty profile in a projected window.
const (
	ProfileFactory72427B7 = "FACTORY_72427B7"
	ProfileBrain5S        = "BRAIN_5S"
	// Step5S is the BRAIN_5S capture step.
	Step5S = 5.0
)

// Cadence names the window's profile for display ("" is FACTORY_72427B7).
func (w Window) Cadence() string {
	if w.Profile == "" {
		return ProfileFactory72427B7
	}

	return w.Profile
}

// PlaneStatus mirrors brainview.PlaneStatus.
type PlaneStatus string

const (
	PlaneComplete   PlaneStatus = "COMPLETE"
	PlaneIncomplete PlaneStatus = "INCOMPLETE"
	PlaneMissing    PlaneStatus = "MISSING"
)

// PlaneCompleteness mirrors brainview.PlaneCompleteness in relative time.
type PlaneCompleteness struct {
	Status  PlaneStatus `json:"status"`
	Covered *Range      `json:"covered,omitempty"`
}

// Range is a relative interval [FromS, ToS].
type Range struct {
	FromS float64 `json:"from_s"`
	ToS   float64 `json:"to_s"`
}

// Completeness mirrors brainview.Completeness.
type Completeness struct {
	Logs       PlaneCompleteness `json:"logs"`
	Metrics    PlaneCompleteness `json:"metrics"`
	Traces     PlaneCompleteness `json:"traces"`
	Kubernetes PlaneCompleteness `json:"kubernetes"`
}

// Sample is one metric sample at relative time TS.
type Sample struct {
	TS float64 `json:"t_s"`
	V  float64 `json:"v"`
}

// MetricSeries mirrors brainview.MetricSeries (metrics.go).
type MetricSeries struct {
	Name          string   `json:"name"`
	Service       string   `json:"service"`
	Endpoint      string   `json:"endpoint,omitempty"`
	Status        string   `json:"status,omitempty"`
	CallSlot      string   `json:"call_slot,omitempty"`
	QueueSlot     string   `json:"queue_slot,omitempty"`
	DatastoreSlot string   `json:"datastore_slot,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	Op            string   `json:"op,omitempty"`
	Outcome       string   `json:"outcome,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	Attempt       string   `json:"attempt,omitempty"` // BRAIN_5S projection only (RC-1)
	LE            string   `json:"le,omitempty"`
	Samples       []Sample `json:"samples"`
}

// LogRecord mirrors brainview.LogRecord (logs.go). DecisionID is a workload
// correlation id emitted by arena-node, never a Brain decision.
type LogRecord struct {
	TS            float64  `json:"t_s"`
	Event         string   `json:"event"`
	Service       string   `json:"service"`
	Role          string   `json:"role,omitempty"`
	RequestID     string   `json:"request_id,omitempty"`
	TraceID       string   `json:"trace_id,omitempty"`
	SpanID        string   `json:"span_id,omitempty"`
	OrderID       string   `json:"order_id,omitempty"`
	EventID       string   `json:"event_id,omitempty"`
	DecisionID    string   `json:"decision_id,omitempty"`
	Endpoint      string   `json:"endpoint,omitempty"`
	Status        *int     `json:"status,omitempty"`
	Degraded      *bool    `json:"degraded,omitempty"`
	Outcome       string   `json:"outcome,omitempty"`
	Required      *bool    `json:"required,omitempty"`
	Attempt       *int     `json:"attempt,omitempty"`
	LatencyMS     *float64 `json:"latency_ms,omitempty"`
	CallSlot      string   `json:"call_slot,omitempty"`
	QueueSlot     string   `json:"queue_slot,omitempty"`
	DatastoreSlot string   `json:"datastore_slot,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	Op            string   `json:"op,omitempty"`
}

// Span mirrors brainview.Span (traces.go): the topology plane.
type Span struct {
	TraceID         string  `json:"trace_id"`
	SpanID          string  `json:"span_id"`
	ParentSpanID    string  `json:"parent_span_id,omitempty"`
	Service         string  `json:"service"`
	Name            string  `json:"name"`
	Kind            string  `json:"kind"`
	StartS          float64 `json:"start_s"`
	EndS            float64 `json:"end_s"`
	Status          string  `json:"status"`
	HTTPMethod      string  `json:"http_method,omitempty"`
	HTTPRoute       string  `json:"http_route,omitempty"`
	HTTPStatusCode  *int    `json:"http_status_code,omitempty"`
	DBOperation     string  `json:"db_operation,omitempty"`
	CallSlot        string  `json:"call_slot,omitempty"`
	QueueSlot       string  `json:"queue_slot,omitempty"`
	DatastoreSlot   string  `json:"datastore_slot,omitempty"`
	EndpointIndex   *int    `json:"endpoint_index,omitempty"`
	ConsumerAttempt *int    `json:"consumer_attempt,omitempty"`
	MessageID       string  `json:"message_id,omitempty"`
	CacheHit        *bool   `json:"cache_hit,omitempty"`
}

// KubernetesView mirrors brainview.KubernetesView (kubernetes.go).
type KubernetesView struct {
	Pods        []PodStatus        `json:"pods"`
	Deployments []DeploymentStatus `json:"deployments"`
	Events      []KubernetesEvent  `json:"events"`
	Rollouts    []Rollout          `json:"rollouts,omitempty"`
}

// Rollout mirrors brainview.Rollout window-relative: one revision of one
// workload, its opaque per-episode image id (never an image name or digest)
// and when the rollout started and ended, in seconds since the window start
// (a rollout may have begun before the window opened).
type Rollout struct {
	Workload string   `json:"workload"`
	Revision int      `json:"revision"`
	ImageID  string   `json:"image_id,omitempty"`
	StartS   *float64 `json:"start_s,omitempty"`
	EndS     *float64 `json:"end_s,omitempty"`
}

// PodStatus mirrors brainview.PodStatus.
type PodStatus struct {
	ObservedS  float64           `json:"observed_s"`
	Workload   string            `json:"workload"`
	Pod        string            `json:"pod"`
	Phase      string            `json:"phase"`
	Ready      *bool             `json:"ready,omitempty"`
	Containers []ContainerStatus `json:"containers"`
}

// ContainerStatus mirrors brainview.ContainerStatus.
type ContainerStatus struct {
	Name                  string `json:"name"`
	Ready                 bool   `json:"ready"`
	RestartCount          int    `json:"restart_count"`
	State                 string `json:"state"`
	StateReason           string `json:"state_reason,omitempty"`
	LastTerminationReason string `json:"last_termination_reason,omitempty"`
	LastExitCode          *int   `json:"last_exit_code,omitempty"`
}

// DeploymentStatus mirrors brainview.DeploymentStatus. Available and
// Progressing are Kubernetes condition values ("True", "False", "Unknown").
type DeploymentStatus struct {
	ObservedS           float64 `json:"observed_s"`
	Workload            string  `json:"workload"`
	Revision            *int    `json:"revision,omitempty"`
	DesiredReplicas     *int    `json:"desired_replicas,omitempty"`
	ReadyReplicas       int     `json:"ready_replicas"`
	AvailableReplicas   int     `json:"available_replicas"`
	UpdatedReplicas     int     `json:"updated_replicas"`
	UnavailableReplicas int     `json:"unavailable_replicas"`
	Available           string  `json:"available,omitempty"`
	Progressing         string  `json:"progressing,omitempty"`
	ProgressingReason   string  `json:"progressing_reason,omitempty"`
}

// KubernetesEvent mirrors brainview.KubernetesEvent.
type KubernetesEvent struct {
	TS         float64 `json:"t_s"`
	Type       string  `json:"type"`
	Reason     string  `json:"reason"`
	ObjectKind string  `json:"object_kind"`
	ObjectName string  `json:"object_name"`
	Count      int     `json:"count"`
}
