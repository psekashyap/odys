package brainplane

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func fixture() Episode {
	cover := &Range{FromS: 0, ToS: 60}
	full := PlaneCompleteness{Status: PlaneComplete, Covered: cover}

	return Episode{Schema: EpisodeSchema, EpisodeID: "ep-0123456789abcdef0123",
		Origin:       Origin{Kind: "SYNTHETIC_FIXTURE", BrainViewSchema: BrainViewSchema, BrainViewSHA256: strings.Repeat("a", 64)},
		Window:       Window{DurationS: 60, StepS: 15},
		Completeness: Completeness{Logs: full, Metrics: full, Traces: full, Kubernetes: full},
		Metrics: []MetricSeries{
			{Name: "http_requests_total", Service: "svc-a", Endpoint: "/", Status: "200", Samples: []Sample{{0, 100}, {15, 250}, {30, 400}, {45, 10}, {60, 160}}},
			{Name: "http_requests_total", Service: "svc-a", Endpoint: "/", Status: "503", Samples: []Sample{{0, 0}, {15, 0}, {30, 150}, {45, 150}, {60, 150}}},
			{Name: "http_request_duration_seconds_bucket", Service: "svc-a", Endpoint: "/", LE: "0.1", Samples: []Sample{{0, 0}, {15, 100}, {30, 200}}},
			{Name: "http_request_duration_seconds_bucket", Service: "svc-a", Endpoint: "/", LE: "+Inf", Samples: []Sample{{0, 0}, {15, 150}, {30, 300}}},
		},
		Logs: []LogRecord{{TS: 5, Event: "request_complete", Service: "svc-a", Role: "entry"}},
		Spans: []Span{
			{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("a", 16), Service: "svc-a", Name: "http GET /", Kind: "SERVER", StartS: 1, EndS: 1.2, Status: "OK"},
			{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("b", 16), ParentSpanID: strings.Repeat("a", 16), Service: "svc-a", Name: "http client", Kind: "CLIENT", StartS: 1.01, EndS: 1.1, Status: "ERROR", CallSlot: "c0"},
			{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("c", 16), ParentSpanID: strings.Repeat("b", 16), Service: "svc-b", Name: "http GET /x", Kind: "SERVER", StartS: 16, EndS: 16.05, Status: "ERROR"},
		},
		Kubernetes: KubernetesView{Pods: []PodStatus{}, Deployments: []DeploymentStatus{}, Events: []KubernetesEvent{}},
	}
}

func TestDeriveHealthByHand(t *testing.T) {
	h := DeriveHealth(fixture())
	if len(h.Services) != 1 || h.Services[0].Service != "svc-a" {
		t.Fatalf("services %+v", h.Services)
	}
	s := h.Services[0]
	if s.RPS[0] != nil || s.ErrorRatio[0] != nil {
		t.Fatal("first step has no prior sample: must be undefined, not zero")
	}
	want := []float64{0, 150.0 / 15, 300.0 / 15, 10.0 / 15, 150.0 / 15} // 45 s: counter reset counts the new value
	for i := 1; i < 5; i++ {
		if s.RPS[i] == nil || math.Abs(*s.RPS[i]-want[i]) > 1e-9 {
			t.Fatalf("rps[%d] = %v want %v", i, s.RPS[i], want[i])
		}
	}
	if r := *s.ErrorRatio[2]; math.Abs(r-0.5) > 1e-9 {
		t.Fatalf("error ratio at 30 s = %v, want 0.5", r)
	}
	// 15 s: 150 observations, 100 <= 0.1 s; rank 142.5 lies in (0.1, +Inf] -> highest finite bound 0.1
	if p := s.P95MS[1]; p == nil || math.Abs(*p-100) > 1e-9 {
		t.Fatalf("p95 at 15 s = %v", p)
	}
	if s.P95MS[3] != nil {
		t.Fatal("p95 without histogram samples must be undefined")
	}
}

func TestDeriveTopologyByHand(t *testing.T) {
	topo := DeriveTopology(fixture())
	if len(topo.Edges) != 1 || topo.Edges[0].From != "svc-a" || topo.Edges[0].To != "svc-b" || topo.Edges[0].ErrorSpans != 1 || topo.Edges[0].BinErrors[1] != 1 {
		t.Fatalf("edges %+v", topo.Edges)
	}
	if topo.Nodes[0].Role != "entry" || len(topo.Nodes[0].CallSlots) != 1 {
		t.Fatalf("nodes %+v", topo.Nodes)
	}
}

func TestDeriveQuality(t *testing.T) {
	q := DeriveQuality(fixture())
	if q.ExpectedSamples != 5 || q.Series != 4 || q.SeriesComplete != 2 || q.SeriesWithGaps != 2 || q.Traces != 1 || q.OrphanSpans != 0 {
		t.Fatalf("quality %+v", q)
	}
}

func TestValidateFailsClosed(t *testing.T) {
	cases := map[string]func(*Episode){
		"schema":           func(e *Episode) { e.Schema = "x" },
		"episode-id":       func(e *Episode) { e.EpisodeID = "ep-XYZ" },
		"unknown-metric":   func(e *Episode) { e.Metrics[0].Name = "arena_fault_active" },
		"histogram-base":   func(e *Episode) { e.Metrics[0].Name = "http_request_duration_seconds" },
		"slot-identity":    func(e *Episode) { e.Metrics[0].CallSlot = "svc-b" },
		"out-of-window":    func(e *Episode) { e.Spans[0].StartS, e.Spans[0].EndS = 61, 62 },
		"span-end-first":   func(e *Episode) { e.Spans[0].EndS = 0.5 },
		"negative-time":    func(e *Episode) { e.Logs[0].TS = -1 },
		"unordered-sample": func(e *Episode) { e.Metrics[0].Samples[1].TS = 0 },
		"log-event":        func(e *Episode) { e.Logs[0].Event = "fault_injected" },
		"span-kind":        func(e *Episode) { e.Spans[0].Kind = "FAULT" },
		"nan":              func(e *Episode) { e.Metrics[0].Samples[1].V = math.NaN() },
		"origin":           func(e *Episode) { e.Origin.BrainViewSchema = "arena.brainview.v2" },
		// per-family label schema (brainview.metricSchema)
		"label-missing":       func(e *Episode) { e.Metrics[0].Endpoint = "" },
		"label-foreign":       func(e *Episode) { e.Metrics[0].Op = "get" },
		"label-le-on-counter": func(e *Episode) { e.Metrics[0].LE = "0.1" },
		"bucket-without-le":   func(e *Episode) { e.Metrics[2].LE = "" },
		"sum-with-le":         func(e *Episode) { e.Metrics[2].Name = "http_request_duration_seconds_sum" },
		"counter-suffix":      func(e *Episode) { e.Metrics[0].Name = "http_requests_total_bucket" },
		// span names arena-node never emits
		"span-name-bare":  func(e *Episode) { e.Spans[0].Name = "GET /" },
		"span-name-verb":  func(e *Episode) { e.Spans[0].Name = "http FETCH /" },
		"span-name-free":  func(e *Episode) { e.Spans[1].Name = "downstream c0" },
		"span-name-route": func(e *Episode) { e.Spans[0].Name = "http GET /a b" },
		"span-name-ds-op": func(e *Episode) { e.Spans[1].Name = "datastore drop" },
		"span-name-queue": func(e *Episode) { e.Spans[1].Name = "queue purge" },
		"span-name-empty": func(e *Episode) { e.Spans[0].Name = "" },
		"span-status":     func(e *Episode) { e.Spans[0].Status = "FAILED" },
		// malformed Kubernetes conditions and closed sets
		"deploy-available-bool": func(e *Episode) { e.Kubernetes.Deployments[0].Available = "true" },
		"deploy-progressing":    func(e *Episode) { e.Kubernetes.Deployments[0].Progressing = "Yes" },
		"deploy-prog-reason":    func(e *Episode) { e.Kubernetes.Deployments[0].ProgressingReason = "FaultInjected" },
		"pod-phase":             func(e *Episode) { e.Kubernetes.Pods[0].Phase = "Crashing" },
		"container-state":       func(e *Episode) { e.Kubernetes.Pods[0].Containers[0].State = "Running" },
		"container-reason":      func(e *Episode) { e.Kubernetes.Pods[0].Containers[0].StateReason = "ChaosKilled" },
		"event-type":            func(e *Episode) { e.Kubernetes.Events[0].Type = "Critical" },
		"event-type-empty":      func(e *Episode) { e.Kubernetes.Events[0].Type = "" },
		"event-reason":          func(e *Episode) { e.Kubernetes.Events[0].Reason = "FaultInjected" },
		"event-kind":            func(e *Episode) { e.Kubernetes.Events[0].ObjectKind = "Namespace" },
		// completeness semantics
		"complete-partial":  func(e *Episode) { e.Completeness.Logs.Covered = &Range{FromS: 0, ToS: 30} },
		"complete-no-cover": func(e *Episode) { e.Completeness.Metrics.Covered = nil },
		"missing-with-data": func(e *Episode) { e.Completeness.Logs = PlaneCompleteness{Status: PlaneMissing} },
		"missing-covered": func(e *Episode) {
			e.Completeness.Kubernetes = PlaneCompleteness{Status: PlaneMissing, Covered: &Range{FromS: 0, ToS: 60}}
		},
	}
	for name, mutate := range cases {
		e := withKubernetes(fixture())
		mutate(&e)
		if err := Validate(e); !errors.Is(err, ErrInvalidEpisode) {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := Validate(fixture()); err != nil {
		t.Fatalf("fixture rejected: %v", err)
	}
	if err := Validate(withKubernetes(fixture())); err != nil {
		t.Fatalf("kubernetes fixture rejected: %v", err)
	}
}

// withKubernetes adds one arena-valid record of each Kubernetes kind.
func withKubernetes(e Episode) Episode {
	one := 1
	e.Kubernetes = KubernetesView{
		Pods: []PodStatus{{ObservedS: 0, Workload: "svc-a", Pod: "svc-a-7c9d5b6f4-bfhpd", Phase: "Running",
			Containers: []ContainerStatus{{Name: "arena-node", Ready: true, State: "waiting", StateReason: "CrashLoopBackOff"}}}},
		Deployments: []DeploymentStatus{{ObservedS: 0, Workload: "svc-a", Revision: &one, DesiredReplicas: &one, ReadyReplicas: 1,
			AvailableReplicas: 1, UpdatedReplicas: 1, Available: "True", Progressing: "True", ProgressingReason: "NewReplicaSetAvailable"}},
		Events: []KubernetesEvent{{TS: 3, Type: "Warning", Reason: "BackOff", ObjectKind: "Pod", ObjectName: "svc-a-7c9d5b6f4-bfhpd", Count: 2}},
	}

	return e
}

// TestValidateAcceptsArenaOther: arena projects any value outside a closed
// set to "other"; that projection must stay valid.
func TestValidateAcceptsArenaOther(t *testing.T) {
	e := withKubernetes(fixture())
	e.Spans[1].Name, e.Spans[1].Kind = otherValue, otherValue
	e.Kubernetes.Pods[0].Phase = otherValue
	e.Kubernetes.Deployments[0].Available, e.Kubernetes.Deployments[0].ProgressingReason = otherValue, otherValue
	e.Kubernetes.Events[0].Reason = otherValue
	if err := Validate(e); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRejectsUnknownFields(t *testing.T) {
	b, _ := json.Marshal(fixture())
	if _, err := Decode(b); err != nil {
		t.Fatal(err)
	}
	poisoned := strings.Replace(string(b), `"window":`, `"fault_family":"F03","window":`, 1)
	if _, err := Decode([]byte(poisoned)); !errors.Is(err, ErrInvalidEpisode) {
		t.Fatal("unknown field accepted")
	}
}

// TestVocabularyParity pins the ODYS allowlist to arena's own source
// (read-only): any vocabulary change in arena fails this test.
func TestVocabularyParity(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "arena", "internal", "brainview")
	vocab, err := os.ReadFile(filepath.Join(root, "vocab.go"))
	if err != nil {
		t.Fatal(err)
	}
	sets := regexp.MustCompile(`(?m)^\s*(\w+)\s*=\s*set\(([^)]*)\)`).FindAllSubmatch(vocab, -1)
	ours := map[string]map[string]bool{"logEvents": logEvents, "serviceRoles": serviceRoles, "outcomes": outcomes,
		"queueReasons": queueReasons, "datastoreKinds": datastoreKinds, "datastoreOps": datastoreOps, "httpMethods": httpMethods}
	if len(sets) < len(ours) {
		t.Fatalf("found %d vocabulary sets in arena", len(sets))
	}
	for _, s := range sets {
		mine, ok := ours[string(s[1])]
		if !ok {
			continue
		}
		var theirs []string
		for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(s[2], -1) {
			theirs = append(theirs, string(m[1]))
		}
		var mineList []string
		for k := range mine {
			mineList = append(mineList, k)
		}
		sort.Strings(theirs)
		sort.Strings(mineList)
		if strings.Join(theirs, ",") != strings.Join(mineList, ",") {
			t.Errorf("%s: arena %v, ODYS %v", s[1], theirs, mineList)
		}
	}
	pats := regexp.MustCompile("(?m)^\\s*(\\w+Pattern)\\s*=\\s*regexp\\.MustCompile\\(`([^`]+)`\\)").FindAllSubmatch(vocab, -1)
	ourPats := map[string]*regexp.Regexp{"serviceNamePattern": serviceNamePattern, "objectNamePattern": objectNamePattern, "containerPattern": containerPattern,
		"callSlotPattern": callSlotPattern, "queueSlotPattern": queueSlotPattern, "datastoreSlotPattern": datastoreSlotPattern,
		"traceIDPattern": traceIDPattern, "spanIDPattern": spanIDPattern, "requestIDPattern": requestIDPattern, "eventIDPattern": eventIDPattern,
		"opaqueIDPattern": opaqueIDPattern, "endpointPattern": endpointPattern, "httpStatusPattern": httpStatusPattern, "bucketBoundPattern": bucketBoundPattern}
	matched := 0
	for _, p := range pats {
		if mine, ok := ourPats[string(p[1])]; ok {
			matched++
			if mine.String() != string(p[2]) {
				t.Errorf("%s: arena %s, ODYS %s", p[1], p[2], mine)
			}
		}
	}
	if matched != len(ourPats) {
		t.Errorf("matched %d of %d arena patterns", matched, len(ourPats))
	}
	metrics, err := os.ReadFile(filepath.Join(root, "metrics.go"))
	if err != nil {
		t.Fatal(err)
	}
	fams := regexp.MustCompile(`(?m)^\s*"([a-z_]+)":\s*\{labels: \[\]string\{[^}]*\}(, histogram: true)?\},?$`).FindAllSubmatch(metrics, -1)
	if len(fams) != len(MetricFamilies) {
		t.Fatalf("arena has %d metric families, ODYS %d", len(fams), len(MetricFamilies))
	}
	for _, f := range fams {
		hist, ok := MetricFamilies[string(f[1])]
		if !ok || hist != (len(f[2]) > 0) {
			t.Errorf("metric family %s: histogram=%v in arena", f[1], len(f[2]) > 0)
		}
		theirs := quoted(regexp.MustCompile(`labels: \[\]string\{([^}]*)\}`).FindSubmatch(f[0])[1])
		if strings.Join(theirs, ",") != strings.Join(metricFamilies[string(f[1])].labels, ",") {
			t.Errorf("metric family %s labels: arena %v, ODYS %v", f[1], theirs, metricFamilies[string(f[1])].labels)
		}
	}
	traces, err := os.ReadFile(filepath.Join(root, "traces.go"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile("(?s)spanNamePatterns = \\[\\]\\*regexp\\.Regexp\\{(.*?)\\n\\}").FindSubmatch(traces)
	if block == nil {
		t.Fatal("arena spanNamePatterns not found")
	}
	var theirPats []string
	for _, m := range regexp.MustCompile("MustCompile\\(`([^`]+)`\\)").FindAllSubmatch(block[1], -1) {
		theirPats = append(theirPats, string(m[1]))
	}
	var ourSpanPats []string
	for _, p := range spanNamePatterns {
		ourSpanPats = append(ourSpanPats, p.String())
	}
	if strings.Join(theirPats, "\n") != strings.Join(ourSpanPats, "\n") {
		t.Errorf("span name patterns: arena %q, ODYS %q", theirPats, ourSpanPats)
	}
	k8s, err := os.ReadFile(filepath.Join(root, "kubernetes.go"))
	if err != nil {
		t.Fatal(err)
	}
	k8sSets := map[string]map[string]bool{"podPhases": podPhases, "conditionValues": conditionValues, "eventTypes": eventTypes,
		"eventObjectKinds": eventObjectKinds, "containerReasons": containerReasons, "eventReasons": eventReasons, "progressingReasons": progressingReasons}
	found := 0
	for _, m := range regexp.MustCompile(`(?s)(\w+)\s*=\s*set\(([^)]*)\)`).FindAllSubmatch(k8s, -1) {
		mine, ok := k8sSets[string(m[1])]
		if !ok {
			continue
		}
		found++
		theirs := quoted(m[2])
		sort.Strings(theirs)
		var mineList []string
		for k := range mine {
			mineList = append(mineList, k)
		}
		sort.Strings(mineList)
		if strings.Join(theirs, ",") != strings.Join(mineList, ",") {
			t.Errorf("%s: arena %v, ODYS %v", m[1], theirs, mineList)
		}
	}
	if found != len(k8sSets) {
		t.Errorf("matched %d of %d arena Kubernetes sets", found, len(k8sSets))
	}
	for _, st := range []string{"running", "waiting", "terminated", "unknown"} {
		if !strings.Contains(string(k8s), `return "`+st+`"`) || !containerStates[st] {
			t.Errorf("container state %s not mirrored", st)
		}
	}
}

func quoted(b []byte) []string {
	var out []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(b, -1) {
		out = append(out, string(m[1]))
	}

	return out
}
