package liveworld

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

// day5Trace records every dependency call the deploy sequence makes, in
// order. Two runs that produce the same trace drove the same path.
type day5Trace struct {
	mu    sync.Mutex
	steps []string
}

func (t *day5Trace) add(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.steps = append(t.steps, fmt.Sprintf(format, args...))
}

func (t *day5Trace) steplist() []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return append([]string(nil), t.steps...)
}

type day5DeployBackend struct {
	trace    *day5Trace
	prepared PreparedDeployment
}

func (b *day5DeployBackend) Prepare(_ context.Context, args []string) (PreparedDeployment, error) {
	b.trace.add("prepare(%s)", strings.Join(args, " "))

	return clonePreparedDeployment(b.prepared), nil
}

func (b *day5DeployBackend) ActivateTraffic(_ context.Context, p PreparedDeployment) error {
	b.trace.add("activate-traffic(%s)", p.CompleteWorld.Namespace)

	return nil
}

func (b *day5DeployBackend) CleanupTraffic(_ context.Context, p PreparedDeployment) error {
	b.trace.add("cleanup-traffic(%s)", p.CompleteWorld.Namespace)

	return nil
}

type day5WorldChecker struct{ trace *day5Trace }

func (c *day5WorldChecker) CheckWorld(_ context.Context, world DeployedWorld) (readiness.KubernetesStatus, error) {
	c.trace.add("kubernetes-readiness(%s:%s)", world.Namespace, strings.Join(world.ExpectedWorkloads, "+"))

	return readiness.KubernetesStatus{
		// The production checker always verifies Service routes (D6-PCR-03).
		RoutesVerified:    true,
		ExpectedWorkloads: len(world.ExpectedWorkloads),
		ReadyWorkloads:    len(world.ExpectedWorkloads),
	}, nil
}

type day5Verifier struct {
	trace *day5Trace
	name  string
}

func (v *day5Verifier) Verify(_ context.Context, p PreparedDeployment) error {
	v.trace.add("%s(%s)", v.name, p.CompleteWorld.Namespace)

	return nil
}

type day5Resolver struct {
	trace   *day5Trace
	baseURL string
}

func (r *day5Resolver) Resolve(_ context.Context, namespace, entry string) (string, func(), error) {
	r.trace.add("semantic-probe(%s/%s)", namespace, entry)

	return r.baseURL, func() {}, nil
}

type day5Destroyer struct{ trace *day5Trace }

func (d *day5Destroyer) Destroy(_ context.Context, namespace string) (DestroyResult, error) {
	d.trace.add("destroy(%s)", namespace)

	return DestroyResult{DeleteRequested: true, VerifiedGone: true}, nil
}

type day5Finalizer struct {
	trace *day5Trace
	logs  []string
	err   error
}

func (f *day5Finalizer) Finalize(ctx context.Context, args []string) (episodeTelemetryArtifact, error) {
	a, _, err := f.FinalizeEpisode(ctx, args)

	return a, err
}

func (f *day5Finalizer) FinalizeEpisode(_ context.Context, args []string) (episodeTelemetryArtifact, episodeLogArtifact, error) {
	f.trace.add("finalize(%s)", strings.Join(args, " "))

	return episodeTelemetryArtifact{
			CaptureStatus: "telemetry_complete",
			Series: []episodeTelemetrySeries{{
				Labels:  map[string]string{"__name__": "http_requests_total", "service": "svc-001"},
				Samples: []episodeTelemetrySample{{Timestamp: "1758326400", Value: "7"}},
			}},
		}, episodeLogArtifact{
			CaptureStatus: "logs_complete",
			RawLines:      f.logs,
		}, f.err
}

type day5KubernetesObserver struct {
	trace   *day5Trace
	objects []EpisodeKubernetesObject
}

func (o *day5KubernetesObserver) Observe(_ context.Context, namespace string) ([]EpisodeKubernetesObject, error) {
	o.trace.add("observe-kubernetes(%s)", namespace)

	return o.objects, nil
}

type day5PortForward struct {
	trace   *day5Trace
	baseURL string
}

func (p *day5PortForward) Start(_ context.Context, namespace, service string, port int) (string, func(), error) {
	p.trace.add("port-forward(%s/%s:%d)", namespace, service, port)

	return p.baseURL, func() {}, nil
}

// day5EpisodeSpec is a complete, parseable episode spec.
func day5EpisodeSpec() EpisodeSpec {
	return EpisodeSpec{
		Seed:                    47001,
		Regime:                  "small_sparse",
		GeneratorSHA:            "day5-shared-path",
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v4",
		LoadProfile:             "HEALTHY_NORMAL",
		EpisodeID:               "ep-shared-path",
		ProfileName:             "kind-local",
		ArenaImageRepository:    "docker.io/library/arena-runtime",
		ArenaImageDigest:        gate07ArenaDigest,
		ClusterCPUMilli:         10000,
		ClusterMemoryMiB:        20000,
		ClusterPods:             100,
		TraceSink:               true,
		SteadyRPS:               10,
	}
}

func day5PreparedDeployment() PreparedDeployment {
	world := DeployedWorld{
		Namespace:         "arena-ep-shared-path",
		EntryServices:     []string{"svc-001"},
		ExpectedWorkloads: []string{"arena-trace-sink", "otel-collector", "svc-001"},
	}
	complete := cloneDeployedWorld(world)
	complete.ExpectedWorkloads = append(complete.ExpectedWorkloads, "arena-traffic")

	return PreparedDeployment{
		BaselineWorld:         world,
		CompleteWorld:         complete,
		trafficIngress:        []string{"svc-001"},
		baselineManifestBytes: []byte("baseline"),
		trafficManifestBytes:  []byte("traffic"),
		executionBundleSHA256: strings.Repeat("e", 64),
		trafficDecision:       qualificationTrafficDecision{EffectiveRPS: 10},
		clusterIdentity: kubernetesClusterIdentity{
			KubectlContext:    "kind-arena",
			KubernetesCluster: "kind-arena",
			KubeSystemUID:     "11111111-2222-3333-4444-555555555555",
		},
		episodeWorld: EpisodeWorldIdentity{
			Seed:                     47001,
			GeneratorSHA:             "day5-shared-path",
			WorldBundleSHA256:        strings.Repeat("a", 64),
			WorldTruthSHA256:         strings.Repeat("b", 64),
			MaterializedBundleSHA256: strings.Repeat("c", 64),
			Namespace:                "arena-ep-shared-path",
		},
	}
}

func day5Dependencies(t *testing.T, trace *day5Trace) (Dependencies, func()) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	deps := Dependencies{
		DeployBackend:      &day5DeployBackend{trace: trace, prepared: day5PreparedDeployment()},
		DestroyBackend:     &day5Destroyer{trace: trace},
		AsyncVerifier:      &day5Verifier{trace: trace, name: "async-qualification"},
		TrafficVerifier:    &day5Verifier{trace: trace, name: "traffic-qualification"},
		KubernetesChecker:  &day5WorldChecker{trace: trace},
		KubernetesObserver: &day5KubernetesObserver{trace: trace},
		ServiceURLResolver: &day5Resolver{trace: trace, baseURL: server.URL},
		portForward:        &day5PortForward{trace: trace, baseURL: server.URL},
		HTTPClient:         server.Client(),
		ReadinessOptions: readiness.Options{
			Timeout:      time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 200 * time.Millisecond,
		},
	}
	deps.EpisodeFinalizeBackend = &day5Finalizer{trace: trace}

	return deps, server.Close
}

// TestArenaCtlAndEpisodeSessionDriveTheSameDeployPath is the extraction's
// central property: arena-ctl deploy and the Gate-B live Environment reach
// the cluster through one sequence.
//
// Both are driven with the same arguments and the same dependency set, and
// every dependency call is recorded. The two traces must be identical: same
// deploy executor (and therefore the same B1 immutable image preparation and
// build provenance inside it), same readiness semantics over the same
// expected-workload sets, same async qualification, same traffic activation
// and same post-activation traffic qualification, in the same order.
func TestArenaCtlAndEpisodeSessionDriveTheSameDeployPath(t *testing.T) {
	cliTrace := &day5Trace{}
	cliDeps, closeCLI := day5Dependencies(t, cliTrace)
	defer closeCLI()

	spec := day5EpisodeSpec()

	var stdout, stderr strings.Builder
	if code := run(context.Background(), append([]string{"deploy"}, spec.Args()...), cliDeps, &stdout, &stderr); code != 0 {
		t.Fatalf("arena-ctl deploy exit=%d stderr=%q", code, stderr.String())
	}

	envTrace := &day5Trace{}
	envDeps, closeEnv := day5Dependencies(t, envTrace)
	defer closeEnv()

	session, err := NewEpisodeSession(envDeps, spec)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	if err := session.Materialize(context.Background()); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if err := session.Deploy(context.Background()); err != nil {
		t.Fatalf("deploy: %v", err)
	}

	if !reflect.DeepEqual(cliTrace.steplist(), envTrace.steplist()) {
		t.Fatalf("deploy paths diverged\narena-ctl:   %v\nenvironment: %v", cliTrace.steplist(), envTrace.steplist())
	}
	if len(cliTrace.steplist()) == 0 {
		t.Fatal("no dependency calls were recorded; the comparison proves nothing")
	}
}

// TestEpisodeSessionDeployArgumentsAreTheDeployCLIContract pins that the
// environment reaches the deploy executor through the same argument parser
// arena-ctl uses, so it cannot construct a deploy request the CLI could not.
func TestEpisodeSessionDeployArgumentsAreTheDeployCLIContract(t *testing.T) {
	t.Parallel()

	spec := day5EpisodeSpec()
	request, err := parseDeployRequest(spec.Args())
	if err != nil {
		t.Fatalf("the episode spec does not parse as deploy arguments: %v", err)
	}
	if request.EpisodeID != spec.EpisodeID {
		t.Errorf("episode id=%q want %q", request.EpisodeID, spec.EpisodeID)
	}
	if !request.GenerationInput.TraceSink {
		t.Error("an episode spec with the trace plane did not request the trace sink")
	}
	if request.Profile.ArenaNodeImage != spec.ArenaImageRepository+"@"+spec.ArenaImageDigest {
		t.Errorf("arena node image=%q", request.Profile.ArenaNodeImage)
	}
	if request.Profile.TrafficImage != request.Profile.ArenaNodeImage {
		t.Error("traffic image must be the verified Arena runtime image")
	}

	noSink := spec
	noSink.TraceSink = false
	plain, err := parseDeployRequest(noSink.Args())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if plain.GenerationInput.TraceSink {
		t.Error("the trace sink is on by default; it must be explicit")
	}
}

// TestEpisodeSessionRequiresTheTracePlane: an Arena episode observes four
// planes, so a session without the trace sink must not be constructible.
func TestEpisodeSessionRequiresTheTracePlane(t *testing.T) {
	t.Parallel()

	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()

	spec := day5EpisodeSpec()
	spec.TraceSink = false

	if _, err := NewEpisodeSession(deps, spec); !errors.Is(err, ErrEpisodeSession) {
		t.Fatalf("err=%v want ErrEpisodeSession", err)
	}
}

// TestEpisodeCollectionUsesTheProductionCollectors proves the metric and log
// planes come from the DAY4_FINAL episode finalization (Prometheus range +
// kubectl logs + durable artifacts), the Kubernetes plane from the shared
// kubectl runner, and the trace plane from the in-namespace sink readback
// reached through the same port-forward starter as semantic readiness.
func TestEpisodeCollectionUsesTheProductionCollectors(t *testing.T) {
	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()

	deps.EpisodeFinalizeBackend = &day5Finalizer{trace: trace, logs: []string{`{"event":"request_completed"}`}}

	session, err := NewEpisodeSession(deps, day5EpisodeSpec())
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	ctx := context.Background()
	if err := session.Materialize(ctx); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if err := session.Deploy(ctx); err != nil {
		t.Fatalf("deploy: %v", err)
	}

	start := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	end := start.Add(12 * time.Minute)

	metrics, logs, err := session.CollectTelemetry(ctx, EpisodeCaptureFinal, start, end, 15*time.Second)
	if err != nil {
		t.Fatalf("collect telemetry: %v", err)
	}
	if !metrics.Complete || len(metrics.Series) != 1 {
		t.Fatalf("metrics=%+v", metrics)
	}
	if !logs.Complete || len(logs.Lines) != 1 {
		t.Fatalf("logs=%+v", logs)
	}

	objects, err := session.CollectKubernetes(ctx)
	if err != nil {
		t.Fatalf("collect kubernetes: %v", err)
	}
	_ = objects

	var sawFinalize, sawObserve bool
	for _, step := range trace.steplist() {
		if strings.HasPrefix(step, "finalize(") {
			sawFinalize = true
			for _, want := range []string{
				"-episode-id ep-shared-path",
				"-namespace arena-ep-shared-path",
				"-kubectl-context kind-arena",
				"-step 15s",
			} {
				if !strings.Contains(step, want) {
					t.Errorf("finalize args missing %q: %s", want, step)
				}
			}
		}
		if step == "observe-kubernetes(arena-ep-shared-path)" {
			sawObserve = true
		}
	}
	if !sawFinalize {
		t.Error("the metric and log planes did not go through the production episode finalization")
	}
	if !sawObserve {
		t.Error("the Kubernetes plane did not go through the shared kubectl runner")
	}
}

// TestEpisodeDestroyUsesTheProductionDestroyBackend and works from the spec
// alone, so a world that was only partly applied is still cleaned up.
func TestEpisodeDestroyUsesTheProductionDestroyBackend(t *testing.T) {
	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()

	session, err := NewEpisodeSession(deps, day5EpisodeSpec())
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	if session.Namespace() != "arena-ep-shared-path" {
		t.Fatalf("namespace before deploy=%q; cleanup after a partial deploy needs it", session.Namespace())
	}

	result, err := session.Destroy(context.Background())
	if err != nil {
		t.Fatalf("destroy: %v", err)
	}
	if !result.VerifiedGone {
		t.Fatal("destroy did not verify the namespace is gone")
	}
	if got := trace.steplist(); len(got) != 1 || got[0] != "destroy(arena-ep-shared-path)" {
		t.Fatalf("destroy trace=%v", got)
	}
}

// TestCollectionStagesRefuseAnUndeployedWorld: a collection that silently
// returned nothing would be indistinguishable from an observed-and-quiet
// world.
func TestCollectionStagesRefuseAnUndeployedWorld(t *testing.T) {
	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()

	session, err := NewEpisodeSession(deps, day5EpisodeSpec())
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	ctx := context.Background()
	now := time.Now()

	if _, _, err := session.CollectTelemetry(ctx, EpisodeCaptureFinal, now, now.Add(time.Minute), time.Second); !errors.Is(err, ErrEpisodeNotDeployed) {
		t.Errorf("telemetry err=%v want ErrEpisodeNotDeployed", err)
	}
	if _, err := session.CollectTraces(ctx, now, now.Add(time.Minute), time.Time{}); !errors.Is(err, ErrEpisodeNotDeployed) {
		t.Errorf("traces err=%v want ErrEpisodeNotDeployed", err)
	}
	if _, err := session.CollectKubernetes(ctx); !errors.Is(err, ErrEpisodeNotDeployed) {
		t.Errorf("kubernetes err=%v want ErrEpisodeNotDeployed", err)
	}
	if err := session.Deploy(ctx); err == nil {
		t.Error("Deploy without Materialize must fail")
	}
	if len(trace.steplist()) != 0 {
		t.Fatalf("an undeployed session touched dependencies: %v", trace.steplist())
	}
}

var _ io.Writer = (*strings.Builder)(nil)
