package brainview_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// TestBrainViewPackageImportsStandardLibraryOnly pins the constructive
// boundary: non-test brainview code cannot name EpisodePlan, FaultSpec,
// ControlState records, provider handles, EvaluatorTruth or EvaluatorOutcome,
// so no such value can be projected into a BrainView.
func TestBrainViewPackageImportsStandardLibraryOnly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			first := strings.SplitN(path, "/", 2)[0]
			if strings.Contains(first, ".") {
				t.Errorf("%s imports non-standard package %q", f, path)
			}
			if path == "reflect" || path == "unsafe" {
				t.Errorf("%s imports %q; projection must be explicit", f, path)
			}
		}
		checked++
	}
	if checked < 5 {
		t.Fatalf("checked %d files; expected the brainview sources", checked)
	}
	if _, err := os.Stat("brainview.go"); err != nil {
		t.Fatal(err)
	}
}

// walkBrainViewTypes visits every type reachable from BrainView.
func walkBrainViewTypes(t *testing.T, visit func(path string, typ reflect.Type, field *reflect.StructField)) {
	t.Helper()
	seen := map[reflect.Type]bool{}
	var walk func(path string, typ reflect.Type, field *reflect.StructField)
	walk = func(path string, typ reflect.Type, field *reflect.StructField) {
		visit(path, typ, field)
		if seen[typ] {
			return
		}
		seen[typ] = true
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(path+"[]", typ.Elem(), nil)
		case reflect.Map:
			walk(path+"{key}", typ.Key(), nil)
			walk(path+"{}", typ.Elem(), nil)
		case reflect.Struct:
			if typ == reflect.TypeOf(time.Time{}) {
				return
			}
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				walk(path+"."+f.Name, f.Type, &f)
			}
		}
	}
	walk("BrainView", reflect.TypeOf(brainview.BrainView{}), nil)
}

// TestBrainViewTypesHaveNoGenericEscapeHatch structurally forbids any
// container that could carry arbitrary privileged data: maps, interfaces
// (any), raw bytes / json.RawMessage, embedded structs, unexported fields,
// and any named type from outside the brainview package except time.Time.
func TestBrainViewTypesHaveNoGenericEscapeHatch(t *testing.T) {
	pkg := reflect.TypeOf(brainview.BrainView{}).PkgPath()
	walkBrainViewTypes(t, func(path string, typ reflect.Type, field *reflect.StructField) {
		switch typ.Kind() {
		case reflect.Map, reflect.Interface, reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Uintptr, reflect.Complex64, reflect.Complex128:
			t.Errorf("%s: fail-open kind %s", path, typ.Kind())
		case reflect.Slice, reflect.Array:
			if typ.Elem().Kind() == reflect.Uint8 {
				t.Errorf("%s: raw byte payload", path)
			}
		}
		if typ.Name() != "" && typ.PkgPath() != "" && typ.PkgPath() != pkg && typ != reflect.TypeOf(time.Time{}) {
			t.Errorf("%s: foreign named type %s.%s", path, typ.PkgPath(), typ.Name())
		}
		if field != nil {
			if field.Anonymous {
				t.Errorf("%s: embedded field", path)
			}
			if !field.IsExported() {
				t.Errorf("%s: unexported field", path)
			}
			tag := field.Tag.Get("json")
			if tag == "" || tag == "-" || strings.Contains(tag, "string") || strings.Contains(tag, "inline") {
				t.Errorf("%s: json tag %q must name the field explicitly", path, tag)
			}
		}
	})
}

// TestBrainViewFieldSetIsPinned freezes the Brain-visible schema. Adding a
// field anywhere in BrainView fails here and forces an explicit review of
// what the Brain may see.
//
// The walker expands each struct type once, so a type reached by several
// paths (PlaneCompleteness, Window) is listed under its first path only.
func TestBrainViewFieldSetIsPinned(t *testing.T) {
	var got []string
	walkBrainViewTypes(t, func(path string, typ reflect.Type, field *reflect.StructField) {
		if field != nil {
			got = append(got, path+" "+strings.Split(field.Tag.Get("json"), ",")[0])
		}
	})
	sort.Strings(got)
	got = uniq(got)

	want := []string{
		"BrainView.Completeness completeness",
		"BrainView.Completeness.Kubernetes kubernetes",
		"BrainView.Completeness.Logs logs",
		"BrainView.Completeness.Logs.Covered covered",
		"BrainView.Completeness.Logs.Status status",
		"BrainView.Completeness.Metrics metrics",
		"BrainView.Completeness.Traces traces",
		"BrainView.Kubernetes kubernetes",
		"BrainView.Kubernetes.Deployments deployments",
		"BrainView.Kubernetes.Deployments[].Available available",
		"BrainView.Kubernetes.Deployments[].AvailableReplicas available_replicas",
		"BrainView.Kubernetes.Deployments[].DesiredReplicas desired_replicas",
		"BrainView.Kubernetes.Deployments[].ObservedAt observed_at",
		"BrainView.Kubernetes.Deployments[].Progressing progressing",
		"BrainView.Kubernetes.Deployments[].ProgressingReason progressing_reason",
		"BrainView.Kubernetes.Deployments[].ReadyReplicas ready_replicas",
		"BrainView.Kubernetes.Deployments[].Revision revision",
		"BrainView.Kubernetes.Deployments[].UnavailableReplicas unavailable_replicas",
		"BrainView.Kubernetes.Deployments[].UpdatedReplicas updated_replicas",
		"BrainView.Kubernetes.Deployments[].Workload workload",
		"BrainView.Kubernetes.Events events",
		"BrainView.Kubernetes.Events[].At at",
		"BrainView.Kubernetes.Events[].Count count",
		"BrainView.Kubernetes.Events[].ObjectKind object_kind",
		"BrainView.Kubernetes.Events[].ObjectName object_name",
		"BrainView.Kubernetes.Events[].Reason reason",
		"BrainView.Kubernetes.Events[].Type type",
		"BrainView.Kubernetes.Pods pods",
		"BrainView.Kubernetes.Pods[].Containers containers",
		"BrainView.Kubernetes.Pods[].Containers[].LastExitCode last_exit_code",
		"BrainView.Kubernetes.Pods[].Containers[].LastTerminationReason last_termination_reason",
		"BrainView.Kubernetes.Pods[].Containers[].Name name",
		"BrainView.Kubernetes.Pods[].Containers[].Ready ready",
		"BrainView.Kubernetes.Pods[].Containers[].RestartCount restart_count",
		"BrainView.Kubernetes.Pods[].Containers[].State state",
		"BrainView.Kubernetes.Pods[].Containers[].StateReason state_reason",
		"BrainView.Kubernetes.Pods[].ObservedAt observed_at",
		"BrainView.Kubernetes.Pods[].Phase phase",
		"BrainView.Kubernetes.Pods[].Pod pod",
		"BrainView.Kubernetes.Pods[].Ready ready",
		"BrainView.Kubernetes.Pods[].Workload workload",
		"BrainView.Kubernetes.Rollouts rollouts",
		"BrainView.Kubernetes.Rollouts[].End end",
		"BrainView.Kubernetes.Rollouts[].ImageID image_id",
		"BrainView.Kubernetes.Rollouts[].Revision revision",
		"BrainView.Kubernetes.Rollouts[].Start start",
		"BrainView.Kubernetes.Rollouts[].Workload workload",
		"BrainView.Logs logs",
		"BrainView.Logs[].At at",
		"BrainView.Logs[].Attempt attempt",
		"BrainView.Logs[].CallSlot call_slot",
		"BrainView.Logs[].DatastoreKind kind",
		"BrainView.Logs[].DatastoreSlot datastore_slot",
		"BrainView.Logs[].DecisionID decision_id",
		"BrainView.Logs[].Degraded degraded",
		"BrainView.Logs[].Endpoint endpoint",
		"BrainView.Logs[].Event event",
		"BrainView.Logs[].EventID event_id",
		"BrainView.Logs[].LatencyMS latency_ms",
		"BrainView.Logs[].Op op",
		"BrainView.Logs[].OrderID order_id",
		"BrainView.Logs[].Outcome outcome",
		"BrainView.Logs[].QueueSlot queue_slot",
		"BrainView.Logs[].RequestID request_id",
		"BrainView.Logs[].Required required",
		"BrainView.Logs[].Role role",
		"BrainView.Logs[].Service service",
		"BrainView.Logs[].SpanID span_id",
		"BrainView.Logs[].Status status",
		"BrainView.Logs[].TraceID trace_id",
		"BrainView.Metrics metrics",
		"BrainView.Metrics[].BucketLE le",
		"BrainView.Metrics[].CallSlot call_slot",
		"BrainView.Metrics[].DatastoreKind kind",
		"BrainView.Metrics[].DatastoreSlot datastore_slot",
		"BrainView.Metrics[].Endpoint endpoint",
		"BrainView.Metrics[].Name name",
		"BrainView.Metrics[].Op op",
		"BrainView.Metrics[].Outcome outcome",
		"BrainView.Metrics[].QueueSlot queue_slot",
		"BrainView.Metrics[].Reason reason",
		"BrainView.Metrics[].Samples samples",
		"BrainView.Metrics[].Samples[].At at",
		"BrainView.Metrics[].Samples[].Value value",
		"BrainView.Metrics[].Service service",
		"BrainView.Metrics[].Status status",
		"BrainView.SchemaVersion schema_version",
		"BrainView.Traces traces",
		"BrainView.Traces[].CacheHit cache_hit",
		"BrainView.Traces[].CallSlot call_slot",
		"BrainView.Traces[].ConsumerAttempt consumer_attempt",
		"BrainView.Traces[].DBOperation db_operation",
		"BrainView.Traces[].DatastoreSlot datastore_slot",
		"BrainView.Traces[].End end",
		"BrainView.Traces[].EndpointIndex endpoint_index",
		"BrainView.Traces[].HTTPMethod http_method",
		"BrainView.Traces[].HTTPRoute http_route",
		"BrainView.Traces[].HTTPStatusCode http_status_code",
		"BrainView.Traces[].Kind kind",
		"BrainView.Traces[].MessageID message_id",
		"BrainView.Traces[].Name name",
		"BrainView.Traces[].ParentSpanID parent_span_id",
		"BrainView.Traces[].QueueSlot queue_slot",
		"BrainView.Traces[].Service service",
		"BrainView.Traces[].SpanID span_id",
		"BrainView.Traces[].Start start",
		"BrainView.Traces[].Status status",
		"BrainView.Traces[].TraceID trace_id",
		"BrainView.Window window",
		"BrainView.Window.End end",
		"BrainView.Window.Start start",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("BrainView schema changed; review Brain visibility and update the pin.\n got:\n%s", strings.Join(got, "\n"))
	}
}

func uniq(xs []string) []string {
	var out []string
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}

	return out
}

// TestBrainViewCannotHoldEvaluatorOrControlPlaneTypes proves by
// assignability that no BrainView field can hold EvaluatorTruth,
// EvaluatorOutcome, SealedTruth, TruthSeal, EpisodePlan, FaultSpec,
// FaultHandle, a ControlState record or a Verdict — and that none of those
// types appears anywhere in the BrainView type graph.
func TestBrainViewCannotHoldEvaluatorOrControlPlaneTypes(t *testing.T) {
	privilegedTypes := []reflect.Type{
		reflect.TypeOf(evaluator.EvaluatorTruth{}),
		reflect.TypeOf(evaluator.EvaluatorOutcome{}),
		reflect.TypeOf(evaluator.SealedTruth{}),
		reflect.TypeOf(evaluator.TruthSeal{}),
		reflect.TypeOf(evaluator.FaultTruth{}),
		reflect.TypeOf(evaluator.SlotBinding{}),
		reflect.TypeOf(episode.EpisodePlan{}),
		reflect.TypeOf(episode.FaultSchedule{}),
		reflect.TypeOf(episode.Verdict{}),
		reflect.TypeOf(episode.EpisodeArm("")),
		reflect.TypeOf(fault.FaultSpec{}),
		reflect.TypeOf(fault.FaultHandle{}),
		reflect.TypeOf(controlstate.Record{}),
		reflect.TypeOf(provider.Ref("")),
		reflect.TypeOf(map[string]any{}),
		reflect.TypeOf([]byte(nil)),
	}
	fields := 0
	walkBrainViewTypes(t, func(path string, typ reflect.Type, field *reflect.StructField) {
		for _, p := range privilegedTypes {
			if typ == p {
				t.Errorf("%s has privileged type %s", path, p)
			}
			if field != nil && p.AssignableTo(field.Type) {
				t.Errorf("%s (%s) can be assigned a %s", path, field.Type, p)
			}
		}
		if field != nil {
			fields++
		}
	})
	if fields < 50 {
		t.Fatalf("walked %d fields; walker is broken", fields)
	}
}
