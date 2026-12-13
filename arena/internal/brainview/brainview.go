// Package brainview defines what the future detection/decision Brain may
// observe about an episode, and the only way to build it.
//
// BrainView is a constructive allowlist projection. It is never produced by
// taking a privileged or raw structure and deleting forbidden fields: every
// BrainView type is a dedicated struct whose fields are explicitly named,
// strongly typed and value-validated, and each projector copies only those
// named fields out of the raw plane input. A raw field that is not named here
// has no destination, so unknown or future fields are invisible by default.
//
// The package imports the standard library only. It cannot name an episode
// plan, fault spec, control-state record, provider handle or evaluator type,
// so none of them can flow into a BrainView (pinned by tests).
//
// Four-plane contract:
//   - Logs: symptoms and request correlation only; opaque local slots, never
//     callee/queue/datastore identity or URLs.
//   - Metrics: quantitative samples with service identity, opaque local
//     slots c<N>/q<N>/d<N> and datastore kind; no cross-actor target identity.
//   - Traces: the topology plane; the emitting service of every span and the
//     parent/child span structure carry real dependency identity.
//   - Kubernetes: a typed runtime/status projection of arena-owned Pods and
//     Deployments plus Event reasons and Rollouts (revision, start, end and
//     an opaque per-episode image id); no spec, image name or digest, env,
//     volume, ConfigMap, Secret, annotation (except the rollout revision) or
//     event message text.
package brainview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

// SchemaVersion identifies the BrainView serialization.
const SchemaVersion = "arena.brainview.v1"

// BrainView is everything the Brain may see for one observation window.
type BrainView struct {
	SchemaVersion string         `json:"schema_version"`
	Window        Window         `json:"window"`
	Completeness  Completeness   `json:"completeness"`
	Logs          []LogRecord    `json:"logs"`
	Metrics       []MetricSeries `json:"metrics"`
	Traces        []Span         `json:"traces"`
	Kubernetes    KubernetesView `json:"kubernetes"`
}

// Window is the observation window the view covers, in UTC.
type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func (w Window) valid() bool { return !w.Start.IsZero() && w.End.After(w.Start) }

func (w Window) contains(t time.Time) bool { return !t.Before(w.Start) && !t.After(w.End) }

// Input is the raw, collector-side material for one window. Nothing in Input
// is ever copied wholesale; each plane projector reads only the fields it
// names.
type Input struct {
	Window     Window
	Logs       LogInput
	Metrics    MetricInput
	Traces     TraceInput
	Kubernetes KubernetesInput
}

var (
	ErrInvalidInput = errors.New("brainview: invalid input")
	ErrInvalidView  = errors.New("brainview: invalid view")
)

// Build constructs the BrainView for one window. It is deterministic: the
// same semantic input produces the same view and the same Marshal bytes
// regardless of input order.
func Build(in Input) (BrainView, error) {
	if !in.Window.valid() {
		return BrainView{}, fmt.Errorf("%w: window must have start < end", ErrInvalidInput)
	}
	w := Window{Start: in.Window.Start.UTC(), End: in.Window.End.UTC()}

	logs, err := planeCompleteness("logs", in.Logs.Capture, w, len(in.Logs.Lines))
	if err != nil {
		return BrainView{}, err
	}
	metrics, err := planeCompleteness("metrics", in.Metrics.Capture, w, len(in.Metrics.Series))
	if err != nil {
		return BrainView{}, err
	}
	traces, err := planeCompleteness("traces", in.Traces.Capture, w, len(in.Traces.Spans))
	if err != nil {
		return BrainView{}, err
	}
	kube, err := planeCompleteness("kubernetes", in.Kubernetes.Capture, w, len(in.Kubernetes.Objects))
	if err != nil {
		return BrainView{}, err
	}

	v := BrainView{
		SchemaVersion: SchemaVersion,
		Window:        w,
		Completeness: Completeness{
			Logs:       logs,
			Metrics:    metrics,
			Traces:     traces,
			Kubernetes: kube,
		},
		Logs:       projectLogs(in.Logs.Lines, w),
		Metrics:    projectMetrics(in.Metrics.Series, w),
		Traces:     projectSpans(in.Traces.Spans, w),
		Kubernetes: projectKubernetes(in.Kubernetes, w),
	}

	return v, nil
}

// Marshal is the canonical BrainView serialization. It re-sorts every
// collection, so bytes depend only on content, and it refuses a view that
// fails Validate.
func Marshal(v BrainView) ([]byte, error) {
	if err := v.Validate(); err != nil {
		return nil, err
	}
	v = v.canonical()

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (v BrainView) canonical() BrainView {
	out := v
	out.Logs = append([]LogRecord{}, v.Logs...)
	out.Metrics = make([]MetricSeries, 0, len(v.Metrics))
	for _, s := range v.Metrics {
		s.Samples = append([]Sample{}, s.Samples...)
		sortSamples(s.Samples)
		out.Metrics = append(out.Metrics, s)
	}
	out.Traces = append([]Span{}, v.Traces...)
	out.Kubernetes = v.Kubernetes.canonical()

	sortLogs(out.Logs)
	sortSeries(out.Metrics)
	sortSpans(out.Traces)

	return out
}

// sortedByKey sorts xs by the canonical JSON encoding of each element, used
// as the final tie-break so that equal primary keys still order totally.
func sortedByKey[T any](xs []T, less func(a, b T) int) {
	sort.SliceStable(xs, func(i, j int) bool {
		if c := less(xs[i], xs[j]); c != 0 {
			return c < 0
		}

		return bytes.Compare(encodeKey(xs[i]), encodeKey(xs[j])) < 0
	})
}

func encodeKey(x any) []byte {
	b, _ := json.Marshal(x)

	return b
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

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func intPtr(v int) *int { return &v }

func boolPtr(v bool) *bool { return &v }
