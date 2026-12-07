package episodeharness_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
)

// CP9-GATE-B-SOURCE-REPAIR: required-plane validation. An episode whose
// required observation planes are missing, empty, partial or malformed is
// never a dataset: it ends FAILED with ErrRequiredTelemetry and nothing is
// archived, whatever its fault outcomes.

func requireNotArchived(t *testing.T, r *rig, res episodeharness.Result, err error, wantPlane string) {
	t.Helper()
	if !errors.Is(err, episodeharness.ErrRequiredTelemetry) {
		t.Fatalf("err %v; want ErrRequiredTelemetry", err)
	}
	if !strings.Contains(err.Error(), wantPlane+":") {
		t.Fatalf("error does not name the %s plane: %v", wantPlane, err)
	}
	if res.State != episode.EpisodeFailed || res.Finalized() || res.Sealed.ID() != "" {
		t.Fatalf("state %s finalized=%v sealed=%q", res.State, res.Finalized(), res.Sealed.ID())
	}
	if dirs := r.episodeDirs(); len(dirs) != 0 {
		t.Fatalf("an unusable episode was archived: %v", dirs)
	}
	for _, rec := range r.journalRecords() {
		if !rec.State.Terminal() {
			t.Fatalf("a fault was left %s", rec.State)
		}
	}
}

// TestRequiredPlaneUnavailableNeverArchives (required test 6, and the same
// rule for every Gate-B plane): E1 with any one required plane UNAVAILABLE,
// and E2 with metrics UNAVAILABLE even though its fault outcome is clean.
func TestRequiredPlaneUnavailableNeverArchives(t *testing.T) {
	for _, p := range []harnesstest.Plane{harnesstest.PlaneMetrics, harnesstest.PlaneLogs, harnesstest.PlaneTraces, harnesstest.PlaneKubernetes} {
		p := p
		t.Run(string(p), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.env.Unavailable = map[harnesstest.Plane]bool{p: true}
			sc, err := episodeharness.NewE1()
			if err != nil {
				t.Fatal(err)
			}
			res, err := r.run(sc, "ep-0tu-"+string(p))
			requireNotArchived(t, r, res, err, string(p))
		})
	}

	r := newRig(t, f5)
	r.env.Unavailable = map[harnesstest.Plane]bool{harnesstest.PlaneMetrics: true}
	res, err := r.run(e2(t, f5), "ep-0tu-e2")
	requireNotArchived(t, r, res, err, "metrics")
	if len(res.Faults) != 1 || res.Faults[0].Outcome.Recovery != episode.RecoveryRecovered {
		t.Fatalf("the fault itself should have run cleanly: %+v", res.Faults)
	}
}

// TestRequiredPlanePartialNeverArchives: a metric plane covering only the
// first five minutes of the twelve-minute window does not cover it.
func TestRequiredPlanePartialNeverArchives(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.env.Incomplete = map[harnesstest.Plane]time.Duration{harnesstest.PlaneMetrics: 5 * time.Minute}
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.run(sc, "ep-0tp1")
	requireNotArchived(t, r, res, err, "metrics")
}

// TestOptionalPlaneFollowsPolicy (required test 8): the same UNAVAILABLE
// metric plane is fatal under the Gate-B policy and harmless under a policy
// that does not require it, where the Brain is told it is MISSING.
func TestOptionalPlaneFollowsPolicy(t *testing.T) {
	t.Parallel()
	policy := episodeharness.GateBTelemetry()
	policy.Required = []episodeharness.Plane{episodeharness.PlaneKubernetes, episodeharness.PlaneLogs, episodeharness.PlaneTraces}
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	optional, err := sc.WithTelemetry(policy)
	if err != nil {
		t.Fatal(err)
	}
	if optional.Plan.ID == sc.Plan.ID {
		t.Fatal("the telemetry policy is not part of the scenario identity")
	}

	r := newRig(t)
	r.env.Unavailable = map[harnesstest.Plane]bool{harnesstest.PlaneMetrics: true}
	res, err := r.run(optional, "ep-0to1")
	archived(t, r, optional, res, err)
	b, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if c := b.BrainView().Completeness; c.Metrics.Status != brainview.PlaneMissing {
		t.Fatalf("an optional unavailable plane is reported %s", c.Metrics.Status)
	}
}

// TestBuiltInScenariosRequireEveryGateBPlane pins the Gate-B policy on every
// built-in scenario, and that a policy cannot be malformed.
func TestBuiltInScenariosRequireEveryGateBPlane(t *testing.T) {
	t.Parallel()
	want := fmt.Sprint([]episodeharness.Plane{episodeharness.PlaneKubernetes, episodeharness.PlaneLogs, episodeharness.PlaneMetrics, episodeharness.PlaneTraces})
	for _, sc := range allScenarios(t) {
		if got := fmt.Sprint(sc.Telemetry.Required); got != want {
			t.Errorf("%s requires %s, want %s", sc.ID, got, want)
		}
	}

	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]episodeharness.TelemetryPolicy{
		"unknown plane":   {Required: []episodeharness.Plane{"profiles"}, EdgeTolerance: time.Minute, SnapshotMaxAge: time.Minute},
		"duplicate":       {Required: []episodeharness.Plane{episodeharness.PlaneLogs, episodeharness.PlaneLogs}, EdgeTolerance: time.Minute},
		"unsorted":        {Required: []episodeharness.Plane{episodeharness.PlaneTraces, episodeharness.PlaneLogs}, EdgeTolerance: time.Minute},
		"no tolerance":    {Required: []episodeharness.Plane{episodeharness.PlaneMetrics}},
		"huge tolerance":  {Required: []episodeharness.Plane{episodeharness.PlaneMetrics}, EdgeTolerance: episodeharness.ObservationWindow / 2},
		"no snapshot age": {Required: []episodeharness.Plane{episodeharness.PlaneKubernetes}},
	} {
		if _, err := sc.WithTelemetry(p); !errors.Is(err, episodeharness.ErrInvalidScenario) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}

// planeInput is well-formed collector material for window w: every plane
// populated across the whole window, the Kubernetes snapshot 30s before it
// closes.
func planeInput(w brainview.Window) brainview.Input {
	in := brainview.Input{
		Window:     w,
		Metrics:    brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}},
		Logs:       brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}},
		Traces:     brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}},
		Kubernetes: brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureIncomplete}},
	}
	series := brainview.RawSeries{Labels: map[string]string{"__name__": "http_requests_total", "service": "svc-001", "endpoint": "/e0", "status": "200"}}
	for i, at := 0, w.Start.Add(time.Second); at.Before(w.End); i, at = i+1, at.Add(15*time.Second) {
		series.Samples = append(series.Samples, brainview.RawSample{At: at, Value: fmt.Sprint(i)})
		in.Logs.Lines = append(in.Logs.Lines, []byte(fmt.Sprintf(
			`{"event":"request_complete","service":"svc-001","time":%q,"endpoint":"/e0","status":200}`, at.Format(time.RFC3339Nano))))
		in.Traces.Spans = append(in.Traces.Spans, brainview.RawSpan{
			TraceID: fmt.Sprintf("%032x", i+1), SpanID: fmt.Sprintf("%016x", i+1), Name: "http GET /e0", Kind: "SPAN_KIND_SERVER",
			Start: at, End: at.Add(time.Millisecond), StatusCode: "STATUS_CODE_OK", Resource: map[string]string{"service.name": "svc-001"},
		})
	}
	in.Metrics.Series = []brainview.RawSeries{series}
	snap := w.End.Add(-30 * time.Second)
	in.Kubernetes.Capture.CoveredFrom, in.Kubernetes.Capture.CoveredTo = snap, w.End
	labels := `"labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}`
	in.Kubernetes.Objects = []brainview.RawKubernetesObject{
		{ObservedAt: snap, JSON: []byte(`{"kind":"Pod","metadata":{"name":"svc-001-a",` + labels + `},"status":{"phase":"Running"}}`)},
		{ObservedAt: snap, JSON: []byte(`{"kind":"Deployment","metadata":{"name":"svc-001",` + labels + `},"status":{"readyReplicas":1}}`)},
	}

	return in
}

func checkPolicy(t *testing.T, in brainview.Input) error {
	t.Helper()
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	return episodeharness.GateBTelemetry().Check(in, view)
}

// TestTelemetryPolicyIsHostileToEveryUnusablePlane (required test 7 and its
// siblings): an empty COMPLETE metric plane (Prometheus answered but scraped
// nothing), a plane that stops early or starts late, a stale or pods-only
// Kubernetes snapshot and malformed records are all refused, each by name.
func TestTelemetryPolicyIsHostileToEveryUnusablePlane(t *testing.T) {
	t.Parallel()
	w := brainview.Window{Start: time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)}
	w.End = w.Start.Add(12 * time.Minute)

	if err := checkPolicy(t, planeInput(w)); err != nil {
		t.Fatalf("a complete input is refused: %v", err)
	}

	for name, tc := range map[string]struct {
		mutate func(*brainview.Input)
		plane  string
	}{
		"metrics empty but COMPLETE": {func(in *brainview.Input) { in.Metrics.Series = nil }, "metrics"},
		"metrics stop early": {func(in *brainview.Input) {
			s := in.Metrics.Series[0]
			s.Samples = s.Samples[:len(s.Samples)/2]
			in.Metrics.Series[0] = s
		}, "metrics"},
		"metrics series without samples": {func(in *brainview.Input) { in.Metrics.Series[0].Samples = nil }, "metrics"},
		"logs start late":                {func(in *brainview.Input) { in.Logs.Lines = in.Logs.Lines[10:] }, "logs"},
		"logs all malformed": {func(in *brainview.Input) {
			for i := range in.Logs.Lines {
				in.Logs.Lines[i] = []byte("not json")
			}
		}, "logs"},
		"traces empty": {func(in *brainview.Input) { in.Traces.Spans = nil }, "traces"},
		"kubernetes missing": {func(in *brainview.Input) {
			in.Kubernetes = brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
		}, "kubernetes"},
		"kubernetes pods only": {func(in *brainview.Input) { in.Kubernetes.Objects = in.Kubernetes.Objects[:1] }, "kubernetes"},
		"kubernetes stale snapshot": {func(in *brainview.Input) {
			old := w.Start.Add(time.Minute)
			in.Kubernetes.Capture.CoveredFrom = old
			for i := range in.Kubernetes.Objects {
				in.Kubernetes.Objects[i].ObservedAt = old
			}
		}, "kubernetes"},
		"kubernetes read after the window": {func(in *brainview.Input) {
			late := w.End.Add(time.Minute)
			in.Kubernetes.Capture = brainview.Capture{Status: brainview.CaptureIncomplete}
			for i := range in.Kubernetes.Objects {
				in.Kubernetes.Objects[i].ObservedAt = late
			}
		}, "kubernetes"},
	} {
		in := planeInput(w)
		tc.mutate(&in)
		err := checkPolicy(t, in)
		if !errors.Is(err, episodeharness.ErrRequiredTelemetry) || !strings.Contains(err.Error(), tc.plane+":") {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A policy that requires nothing accepts even an empty window.
	empty := brainview.Input{Window: w}
	view, err := brainview.Build(empty)
	if err != nil {
		t.Fatal(err)
	}
	if err := (episodeharness.TelemetryPolicy{}).Check(empty, view); err != nil {
		t.Fatalf("an empty policy refused: %v", err)
	}
}
