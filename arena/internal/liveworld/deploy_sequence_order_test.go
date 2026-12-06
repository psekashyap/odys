package liveworld

// DEF-032 (Day 8, DIAGNOSTIC/UNQUALIFIED, offline): the deploy sequence
// starts world traffic only after every non-traffic workload of the world
// is ready (baseline readiness), the traffic ingress is ready and every
// queue passed pre-traffic async qualification. The complete world is the
// baseline world plus the arena-traffic Deployment, so "complete-world
// readiness" can only be proven after the traffic manifest is applied:
// moving activation after it is impossible without changing the world's
// manifests. These tests pin the order and every pre-activation failure.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

type def032SequenceRecorder struct {
	events []string
	fail   map[string]bool
}

func (r *def032SequenceRecorder) add(event string) {
	if n := len(r.events); n > 0 && r.events[n-1] == event {
		return // readiness polls repeat the same check
	}
	r.events = append(r.events, event)
}

type def032SequenceBackend struct {
	rec      *def032SequenceRecorder
	prepared PreparedDeployment
}

func (b *def032SequenceBackend) Prepare(context.Context, []string) (PreparedDeployment, error) {
	b.rec.add("prepare")

	return clonePreparedDeployment(b.prepared), nil
}

func (b *def032SequenceBackend) ActivateTraffic(context.Context, PreparedDeployment) error {
	b.rec.add("activate-traffic")

	return nil
}

func (b *def032SequenceBackend) CleanupTraffic(context.Context, PreparedDeployment) error {
	b.rec.add("cleanup-traffic")

	return nil
}

type def032SequenceChecker struct{ rec *def032SequenceRecorder }

func (c *def032SequenceChecker) CheckWorld(_ context.Context, world DeployedWorld) (readiness.KubernetesStatus, error) {
	phase := "baseline"
	switch {
	case len(world.ExpectedWorkloads) > 1:
		phase = "complete"
	case len(world.EntryServices) == 1 && world.EntryServices[0] == "svc-000":
		phase = "ingress"
	}
	c.rec.add("ready:" + phase)
	status := readiness.KubernetesStatus{RoutesVerified: true, ExpectedWorkloads: len(world.ExpectedWorkloads)}
	if c.rec.fail["ready:"+phase] {
		status.FailedWorkloads = status.ExpectedWorkloads

		return status, nil
	}
	status.ReadyWorkloads = status.ExpectedWorkloads

	return status, nil
}

type def032SequenceVerifier struct {
	rec  *def032SequenceRecorder
	name string
}

func (v def032SequenceVerifier) Verify(context.Context, PreparedDeployment) error {
	v.rec.add(v.name)
	if v.rec.fail[v.name] {
		return errors.New(v.name + " refused")
	}

	return nil
}

func TestDEF032TrafficStartsOnlyAfterCompletePreTrafficReadiness(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: generates and deploys a world for each deploy-sequence case")
	}
	healthy := []string{
		"prepare",
		"ready:baseline", "semantic",
		"ready:ingress", "semantic",
		"async-qualification",
		"activate-traffic",
		"ready:complete", "semantic",
		"traffic-qualification",
	}
	cases := []struct {
		name    string
		fail    string
		want    []string
		success bool
	}{
		{"healthy", "", healthy, true},
		{"baseline readiness incomplete", "ready:baseline", []string{"prepare", "ready:baseline"}, false},
		{"traffic ingress readiness incomplete", "ready:ingress", []string{"prepare", "ready:baseline", "semantic", "ready:ingress"}, false},
		{"pre-traffic async qualification fails", "async-qualification", []string{
			"prepare", "ready:baseline", "semantic", "ready:ingress", "semantic", "async-qualification"}, false},
		{"complete-world readiness fails after activation", "ready:complete", []string{
			"prepare", "ready:baseline", "semantic", "ready:ingress", "semantic", "async-qualification",
			"activate-traffic", "ready:complete", "cleanup-traffic"}, false},
		{"post-activation traffic qualification fails", "traffic-qualification", append(append([]string(nil), healthy...), "cleanup-traffic"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &def032SequenceRecorder{fail: map[string]bool{c.fail: c.fail != ""}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				rec.add("semantic")
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			deps := Dependencies{
				DeployBackend:      &def032SequenceBackend{rec: rec, prepared: r6DBRabbitPrepared()},
				KubernetesChecker:  &def032SequenceChecker{rec: rec},
				ServiceURLResolver: day4ATrafficLifecycleResolver{baseURL: server.URL},
				HTTPClient:         server.Client(),
				AsyncVerifier:      def032SequenceVerifier{rec: rec, name: "async-qualification"},
				TrafficVerifier:    def032SequenceVerifier{rec: rec, name: "traffic-qualification"},
				ReadinessOptions: readiness.Options{
					// Injected failures come from the fake (FailedWorkloads / Verify), never
					// from this budget; it only bounds the real semantic HTTP probe, which
					// a 30 ms budget lost under CPU load (D9-004).
					Timeout: 5 * time.Second, PollInterval: time.Millisecond, ProbeTimeout: 500 * time.Millisecond,
				},
			}
			_, failure := deployWorld(context.Background(), []string{"--test-sentinel"}, deps, nil)
			if (failure == nil) != c.success {
				t.Fatalf("failure=%v success want %v; events=%v", failure, c.success, rec.events)
			}
			if !reflect.DeepEqual(rec.events, c.want) {
				t.Fatalf("events\n got %v\nwant %v", rec.events, c.want)
			}
		})
	}
}
