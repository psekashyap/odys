package liveenv

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// TestMaterializeLateBindsTheProviderSeamToTheWorld: the binder runs once
// the world exists, with the episode namespace and the private slot mapping,
// and a binding failure fails materialization so no fault can ever run
// against an unbound target.
func TestMaterializeLateBindsTheProviderSeamToTheWorld(t *testing.T) {
	t.Parallel()

	s := healthySession()
	var gotNS string
	var gotWorld episodeharness.World
	env, err := New(Options{Session: s, Resolver: stubResolver{}, Clock: fastClock{},
		BindWorld: func(ns string, w episodeharness.World) error {
			calls := s.Calls()
			if len(calls) == 0 || calls[0] != "materialize" {
				t.Errorf("bound before the world was materialized: %v", calls)
			}
			for _, c := range calls {
				if c == "deploy" {
					t.Errorf("bound only after deploy: %v", calls)
				}
			}
			gotNS, gotWorld = ns, w

			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Materialize(context.Background()); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if gotNS != "arena-ep-1" || gotWorld.Slots["svc-001"].Calls["c0"] != "svc-002" {
		t.Fatalf("binder got %q %+v", gotNS, gotWorld.Slots)
	}
	if !gotWorld.ContentionReachable["orders-db"] || gotWorld.DatastoreAddresses["orders-db"] != "10.96.0.9" {
		t.Fatalf("binder got eligibility %v addresses %v", gotWorld.ContentionReachable, gotWorld.DatastoreAddresses)
	}

	failing, err := New(Options{Session: healthySession(), Resolver: stubResolver{}, Clock: fastClock{},
		BindWorld: func(string, episodeharness.World) error { return errors.New("already bound") }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failing.Materialize(context.Background()); err == nil {
		t.Fatal("a binding failure did not fail materialization")
	}

	if _, err := NewProduction(liveworld.EpisodeSpec{}, stubResolver{}, fastClock{}, nil); err == nil {
		t.Fatal("a production environment was built without a world binder")
	}
}

// recordingClock is a clock whose sleeps jump straight to their target, so
// the instant each stage runs at is observable.
type recordingClock struct{ now time.Time }

func (c *recordingClock) Now() time.Time { return c.now }

func (c *recordingClock) SleepUntil(ctx context.Context, at time.Time) error {
	if at.After(c.now) {
		c.now = at
	}

	return ctx.Err()
}

// TestKubernetesSnapshotIsTakenInsideTheWindow: the one Kubernetes read of an
// episode happens before the window closes, so its pods and deployments are
// inside the window the BrainView describes; a read after it closed would
// project nothing.
func TestKubernetesSnapshotIsTakenInsideTheWindow(t *testing.T) {
	t.Parallel()

	clock := &recordingClock{now: base}
	s := healthySession()
	s.now = clock.Now
	env, err := New(Options{Session: s, Resolver: stubResolver{}, Clock: clock, Warm: time.Millisecond, MetricStep: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Materialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := fault.ObservationWindow{Start: base, End: base.Add(12 * time.Minute)}
	profile := trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}
	if err := env.DriveTraffic(context.Background(), profile, w); err != nil {
		t.Fatalf("drive: %v", err)
	}
	clock.now = w.End.Add(3 * time.Second) // collection runs after the window closed

	in, err := env.Collect(context.Background(), brainview.Window{Start: w.Start, End: w.End})
	if err != nil {
		t.Fatal(err)
	}
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Kubernetes.Pods) == 0 || len(view.Kubernetes.Deployments) == 0 {
		t.Fatalf("the Kubernetes projection is empty: %+v", view.Kubernetes)
	}
	for _, p := range view.Kubernetes.Pods {
		if p.ObservedAt.After(w.End) || p.ObservedAt.Before(w.End.Add(-DefaultKubernetesSnapshotLead)) {
			t.Fatalf("snapshot at %s is not at the close of [%s, %s]", p.ObservedAt, w.Start, w.End)
		}
	}
	reads := 0
	for _, c := range s.Calls() {
		if c == "collect-kubernetes" {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("%d Kubernetes reads; the in-window snapshot must be reused, not re-read", reads)
	}
}

// TestEmptyRequiredPlanesNeverArchive (required test 7 end to end): a
// Prometheus that answers but has no series for the episode namespace makes
// the metric plane COMPLETE-but-empty; under the Gate-B policy the episode is
// FAILED and nothing is archived.
func TestEmptyRequiredPlanesNeverArchive(t *testing.T) {
	s := liveSessionForEpisode()
	s.metricsEmpty = true
	runner, _ := liveRunner(t, s)

	scenario, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	result, err := runner.Run(context.Background(), scenario, episodeharness.RunInput{EpisodeID: "ep-liveenv-empty", EpisodeSeed: 3})
	if !errors.Is(err, episodeharness.ErrRequiredTelemetry) || !strings.Contains(err.Error(), "metrics:") {
		t.Fatalf("err %v; want ErrRequiredTelemetry naming metrics", err)
	}
	if result.State != episode.EpisodeFailed || result.Finalized() || result.Sealed.ID() != "" {
		t.Fatalf("state %s finalized %v", result.State, result.Finalized())
	}
}

// TestNewRuntimeControlFactsNeverReachTheBrainView (required test 9): the
// world's runtime-control variable and a fault's target-side journal
// annotation (which names the crashed pod) live on the Deployment the
// Kubernetes plane reads; neither is ever projected.
func TestNewRuntimeControlFactsNeverReachTheBrainView(t *testing.T) {
	t.Parallel()

	const (
		journalKey   = "arena.internal/h-0123456789abcdef"
		crashedPod   = "svc-001-crash-target-7f"
		controlValue = "ARENA_RUNTIME_CONTROL"
	)
	at := base.Add(11 * time.Minute)
	labels := `"labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}`
	s := healthySession()
	s.objects = []liveworld.EpisodeKubernetesObject{
		{ObservedAt: at, JSON: []byte(`{"kind":"Deployment","metadata":{"name":"svc-001",` + labels + `,` +
			`"annotations":{"deployment.kubernetes.io/revision":"2","` + journalKey + `":"{\"o\":\"kubernetes.pod_crash\",\"p\":\"` + crashedPod + `\"}"}},` +
			`"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"arena-node","env":[{"name":"` + controlValue + `","value":"enabled"}]}]}}},` +
			`"status":{"readyReplicas":1,"availableReplicas":1,"updatedReplicas":1}}`)},
		{ObservedAt: at, JSON: []byte(`{"kind":"Pod","metadata":{"name":"svc-001-abc",` + labels + `},` +
			`"spec":{"containers":[{"name":"arena-node","env":[{"name":"` + controlValue + `","value":"enabled"}],"ports":[{"containerPort":17071}]}]},` +
			`"status":{"phase":"Running"}}`)},
	}
	env := newEnv(t, s)
	if _, err := env.Materialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	in, err := env.Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Kubernetes.Deployments) != 1 {
		t.Fatalf("the deployment was not projected: %+v", view.Kubernetes)
	}
	raw, err := brainview.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{journalKey, crashedPod, controlValue, "17071", "pod_crash", "enabled"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("the BrainView carries %q:\n%s", forbidden, raw)
		}
	}
}

// TestDatastoreConnectionAndF4TargetNeverReachTheBrainView (F4 tests 15,
// 16): the world's DSN (with its credentials), the datastore's name and the
// F4 target identity appear on the Deployment and in hostile raw log fields;
// only the generic "update" operation and the opaque slot are projected.
func TestDatastoreConnectionAndF4TargetNeverReachTheBrainView(t *testing.T) {
	t.Parallel()

	const (
		dsn       = "postgres://arena:arena@ds-001:5432/arena?sslmode=disable"
		datastore = "ds-001"
		fault     = "F-PG-LOCK-CONTENTION"
	)
	at := base.Add(11 * time.Minute)
	labels := `"labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}`
	s := healthySession()
	s.objects = []liveworld.EpisodeKubernetesObject{
		{ObservedAt: at, JSON: []byte(`{"kind":"Deployment","metadata":{"name":"svc-001",` + labels + `},` +
			`"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"arena-node","env":[{"name":"ARENA_DS_001_DSN","value":"` + dsn + `"}]}]}}},` +
			`"status":{"readyReplicas":1,"availableReplicas":1,"updatedReplicas":1}}`)},
	}
	s.logs = liveworld.EpisodeLogs{Complete: true, Lines: []string{
		`{"event":"datastore_op","service":"svc-001","time":"` + base.Add(time.Minute).Format(time.RFC3339Nano) + `",` +
			`"datastore_slot":"d0","kind":"postgres","op":"update","outcome":"ok","latency_ms":900,` +
			`"datastore":"` + datastore + `","dsn":"` + dsn + `","fault_id":"` + fault + `","row_id":1}`,
	}}
	env := newEnv(t, s)
	if _, err := env.Materialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	in, err := env.Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}
	view, err := brainview.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Logs) != 1 || view.Logs[0].Op != "update" || view.Logs[0].DatastoreSlot != "d0" {
		t.Fatalf("the ordinary update was not projected as a symptom: %+v", view.Logs)
	}
	raw, err := brainview.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"arena:arena", "postgres://", "sslmode", datastore, "DSN", fault, "row_id"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("the BrainView carries %q:\n%s", forbidden, raw)
		}
	}
}
