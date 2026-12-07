// Package liveenv is the production episodeharness.Environment: one Arena
// episode against a real Kubernetes world.
//
// It implements no capability of its own. Every stage is the DAY4_FINAL
// live-world control plane (internal/liveworld), driven through the same
// entry points arena-ctl drives:
//
//	Materialize      liveworld EpisodeSession.Materialize  (worldgen -> materialize -> B1
//	                 Kind runtime image -> build provenance -> cluster identity ->
//	                 capacity -> MinIO credentials -> world artifact -> kubectl apply)
//	Deploy           liveworld EpisodeSession.Deploy       (semantic readiness, traffic
//	                 ingress, async qualification, traffic activation, complete-world
//	                 readiness, post-activation traffic qualification)
//	Warm             the in-cluster arena-traffic generator activated by Deploy
//	CaptureBaseline  a readback of every plane before OBSERVING
//	DriveTraffic     the same generator, across exactly the observation window
//	Collect          liveworld telemetry finalization (Prometheus + kubectl logs),
//	                 the episode trace sink readback and the kubectl Kubernetes read
//	                 (taken inside the window, just before it closes)
//	BindWorld        late-binds the provider seam's episode-scoped targets to the
//	                 materialized world (namespace and private call slots)
//	Destroy          liveworld DestroyBackend (internal/destroy)
//
// Resolver is the live provider seam (internal/fault/live), the same
// resolver the registered actuators were built with.
//
// The package never hands a raw privileged object to Brain construction: it
// returns collector material as brainview.Input and the runner projects it
// with brainview.Build. It imports no Kubernetes client, kubectl wrapper,
// Prometheus client or HTTP deploy path of its own.
package liveenv

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// ErrEnvironment reports a live environment failure.
var ErrEnvironment = errors.New("liveenv")

// ErrTrafficUnrealizable reports a plan traffic profile the deployed world
// does not drive. The live world's traffic is an in-cluster generator
// configured when the world was generated, so the environment can only
// verify the profile, never impose it: a mismatch fails closed rather than
// running an episode whose real traffic differs from its plan.
var ErrTrafficUnrealizable = fmt.Errorf("%w: the deployed world does not drive the plan's traffic profile", ErrEnvironment)

// ErrBaselineAdmission reports a baseline that is not a usable baseline: a
// required observation plane that does not answer for the baseline window,
// or a world that is not actually carrying the episode's traffic. Either
// way the episode ends here rather than spending its whole observation
// window producing a dataset that cannot be archived (DB5-013).
//
// It wraps episodeharness.ErrBaselineNotAdmitted, so the adaptive baseline
// retries it until its hard timeout and then fails closed with it.
var ErrBaselineAdmission = fmt.Errorf("%w: %w", ErrEnvironment, episodeharness.ErrBaselineNotAdmitted)

// MinObservedBaselineFraction is how much of the effective arrival rate the
// world's own entry-service counters must show across the baseline window
// for the baseline to be usable. The generator is open-loop, so a world
// delivering materially less than it is being offered is already degraded
// before the fault, and an incident measured against such a baseline is not
// interpretable (DB5-009).
const MinObservedBaselineFraction = 0.5

// session is the liveworld seam, narrowed to what the environment uses.
// Tests substitute it; production always passes a *liveworld.EpisodeSession.
type session interface {
	Materialize(ctx context.Context) error
	Deploy(ctx context.Context) error
	World() (liveworld.EpisodeWorldIdentity, error)
	Namespace() string
	EffectiveRequestsPerSecond() int
	EffectiveMilliRPS() int64
	CollectTelemetry(ctx context.Context, phase liveworld.EpisodeCapturePhase, start, end time.Time, step time.Duration) (liveworld.EpisodeMetrics, liveworld.EpisodeLogs, error)
	CollectTraces(ctx context.Context, start, end, asOf time.Time) (tracesinkDocument, error)
	CollectKubernetes(ctx context.Context) ([]liveworld.EpisodeKubernetesObject, error)
	StartLogCapture(ctx context.Context, now func() time.Time) (liveworld.EpisodeLogCapturer, error)
	Traffic() liveworld.EpisodeTraffic
	DatastoreAddresses(ctx context.Context, datastores []string) map[string]string
	Destroy(ctx context.Context) (liveworld.DestroyResult, error)
}

// Options configure one episode environment.
type Options struct {
	// Session is the liveworld episode session. Required.
	Session session
	// Resolver is the live provider seam the fault controller injects
	// through. Required, and it must be the resolver the registered
	// actuators were built with.
	Resolver provider.Resolver
	// Clock is the run's time source. Required, and it must be the clock the
	// runner and the actuators use.
	Clock episodeharness.Clock
	// Warm is how long traffic flows before the baseline is captured.
	Warm time.Duration
	// MetricStep is the Prometheus range resolution.
	MetricStep time.Duration
	// BrainMetricStep (DUAL-CADENCE CANDIDATE) is the Brain-plane capture
	// step of the observation window. Zero or negative (the zero value, so
	// every caller that does not ask for it) disables the Brain plane: the
	// 72427b7 capture exactly. Positive enables it at that step; production
	// enables it only through EnableBrainPlane5s (R2 M3: default OFF). It
	// never changes MetricStep or the Factory plane (dual_cadence.go).
	BrainMetricStep time.Duration
	// BrainMetricPreroll is the Brain plane's metric pre-roll: zero takes
	// DefaultBrainMetricPreroll, negative none; at most
	// brainview.MaxMetricPreroll.
	BrainMetricPreroll time.Duration
	// BindWorld, when set, late-binds the provider seam to the world once it
	// exists: it receives the episode namespace and the evaluator-class
	// world (including the private slot mapping) right after
	// materialization, before any fault can be resolved. A binding failure
	// fails materialization, so no fault ever runs against an unbound
	// target.
	BindWorld func(namespace string, world episodeharness.World) error
	// KubernetesSnapshotLead is how long before the observation window
	// closes the Kubernetes plane is read, so that its one snapshot lies
	// inside the window it describes.
	KubernetesSnapshotLead time.Duration
	// TraceSettle is how far past a window's end the trace sink's capture
	// horizon must have advanced before the window's trace plane can be
	// COMPLETE (tracesink.Assess). Collection waits it out first.
	TraceSettle time.Duration
	// TraceHorizonTimeout bounds how much longer collection waits for the
	// horizon to pass once the settle has elapsed. A horizon still short
	// after it is reported, truthfully, as an INCOMPLETE trace plane.
	TraceHorizonTimeout time.Duration
}

// DefaultWarm, DefaultMetricStep and DefaultKubernetesSnapshotLead are the
// live defaults.
const (
	DefaultWarm                   = 2 * time.Minute
	DefaultMetricStep             = 15 * time.Second
	DefaultKubernetesSnapshotLead = 30 * time.Second
	DefaultTraceSettle            = tracesink.DefaultHorizonSettle
	DefaultTraceHorizonTimeout    = 60 * time.Second
)

// traceHorizonProbeStep is the interval between capture-horizon probes.
const traceHorizonProbeStep = 5 * time.Second

// Environment is one episode's live environment.
type Environment struct {
	opts Options

	// destroyed guards Destroy so a namespace is deleted at most once per
	// environment; RunEnvelope cleanup owns the retry.
	destroyed bool

	// snapshot is the Kubernetes plane read inside the observation window
	// by DriveTraffic, for the Collect of that same window.
	mu       sync.Mutex
	snapshot *kubernetesSnapshot
	// liveKube is the Kubernetes read the live lane took just before a live
	// view's window end (PrimeLiveKubernetes): its objects lie inside that
	// window, so the causal view keeps them.
	liveKube *liveKubernetesRead
	// observedBaselineRPS is the arrival rate the world's traffic ingress
	// counters showed across the baseline window.
	observedBaselineRPS float64
	// windowPods are the runtime pod UIDs the Kubernetes snapshots of the
	// current capture showed (the baseline snapshot, then the in-window
	// one); podsUnknown is set when a snapshot could not name them. A log
	// capture is COMPLETE only if it read every one of them (F1-07).
	windowPods  map[string]bool
	podsUnknown bool
	// podsUnknownReason says why (D6-LOG-01 diagnostics only).
	podsUnknownReason string
	// logDiagnostics is the last finished capture's record.
	logDiagnostics *liveworld.EpisodeLogCaptureDiagnostics
	// logCapture is the episode's continuous log capture, started once the
	// baseline is admitted (before the observation window opens) and
	// finished by the observation window's Collect (NEW-FS1-01).
	logCapture liveworld.EpisodeLogCapturer

	// resourceSampling enables the Factory-v4 episode CPU/memory sampler.
	// It runs on the log capture's lifecycle (from the admitted baseline
	// to the observation window's Collect) and is evaluator-only evidence:
	// it never reaches a plane, the BrainView or the scientific verdict.
	resourceSampling bool
	resourceSampler  liveworld.EpisodeResourceSampler
	resourceEvidence *resourceusage.Evidence

	// traceCaptures is the evaluator-side record of every trace readback's
	// completeness decision (DBLV-002). It never reaches a plane.
	traceCaptures []TraceCaptureReport

	// brainPlane is the last observation-window capture's BRAIN_5S metric
	// plane (DUAL-CADENCE CANDIDATE), nil when none was read.
	brainPlane *brainPlane

	// imageSalt keys the opaque image ids of this episode's Brain views
	// (brainview.Rollout). It is drawn once per environment, which is one
	// episode, and is never written anywhere: the ids are stable within the
	// episode and unrelated across episodes.
	imageSalt []byte
}

// imageSaltBytes is the size of the per-episode image salt.
const imageSaltBytes = 32

// TraceCaptureReport is why one window's trace plane was or was not
// COMPLETE, from the sink's own retention report (DBLV-002). DIAG-02 lost
// this: the episode failed with "traces: captured INCOMPLETE" and no cause.
type TraceCaptureReport struct {
	Phase          string
	WindowStart    time.Time
	WindowEnd      time.Time
	Complete       bool
	Reason         string
	Received       int
	Dropped        int
	Rejected       int
	EvictedThrough time.Time
	CollectError   string
}

func (r TraceCaptureReport) String() string {
	evicted := "none"
	if !r.EvictedThrough.IsZero() {
		evicted = r.EvictedThrough.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("trace_capture\tphase=%s\tcomplete=%t\treason=%s\treceived=%d\tdropped=%d\trejected=%d\tevicted_through=%s\twindow=%s/%s\tcollect_error=%s",
		r.Phase, r.Complete, r.Reason, r.Received, r.Dropped, r.Rejected, evicted,
		r.WindowStart.UTC().Format(time.RFC3339), r.WindowEnd.UTC().Format(time.RFC3339), r.CollectError)
}

// TraceCaptures returns every trace readback's completeness record.
func (e *Environment) TraceCaptures() []TraceCaptureReport {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]TraceCaptureReport(nil), e.traceCaptures...)
}

// resourceSamplingSession is a session that can sample the episode's
// container CPU/memory. Optional: other sessions sample none.
type resourceSamplingSession interface {
	StartResourceSampling(ctx context.Context, now func() time.Time) (liveworld.EpisodeResourceSampler, error)
}

// EnableResourceSampling makes the episode sample its containers' CPU and
// memory across the observation window (Factory-v4 DQ evidence). Call it
// before the run starts.
func (e *Environment) EnableResourceSampling() { e.resourceSampling = true }

// ResourceEvidence is the CPU/memory evidence the observation window's
// sampler read, nil when sampling was not enabled or never finished.
func (e *Environment) ResourceEvidence() *resourceusage.Evidence {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.resourceEvidence == nil {
		return nil
	}
	ev := *e.resourceEvidence

	return &ev
}

// startResourceSampling (re)starts the sampler. A sampler that cannot start
// is recorded as failed collection evidence, never as an episode failure.
func (e *Environment) startResourceSampling(ctx context.Context) {
	if !e.resourceSampling {
		return
	}
	e.stopResourceSampling()
	namespace := e.opts.Session.Namespace()
	failed := func(reason string) {
		e.mu.Lock()
		e.resourceEvidence = &resourceusage.Evidence{Namespace: namespace, NodesError: reason,
			Started: e.opts.Clock.Now().UTC(), Finished: e.opts.Clock.Now().UTC(),
			Rounds: []resourceusage.Round{}, Pods: []resourceusage.Pod{}}
		e.mu.Unlock()
	}
	s, ok := e.opts.Session.(resourceSamplingSession)
	if !ok {
		failed("the session has no resource sampler")

		return
	}
	sampler, err := s.StartResourceSampling(ctx, e.opts.Clock.Now)
	if err != nil {
		failed("the resource sampler did not start: " + err.Error())

		return
	}
	e.mu.Lock()
	e.resourceSampler, e.resourceEvidence = sampler, nil
	e.mu.Unlock()
}

// stopResourceSampling ends a running sampler without a result.
func (e *Environment) stopResourceSampling() {
	e.mu.Lock()
	sampler := e.resourceSampler
	e.resourceSampler = nil
	e.mu.Unlock()
	if sampler != nil {
		sampler.Stop()
	}
}

// finishResourceSampling ends the sampler for the observation window and
// keeps its evidence.
func (e *Environment) finishResourceSampling(ctx context.Context) {
	e.mu.Lock()
	sampler := e.resourceSampler
	e.resourceSampler = nil
	e.mu.Unlock()
	if sampler == nil {
		return
	}
	ev := sampler.Finish(ctx)
	e.mu.Lock()
	e.resourceEvidence = &ev
	e.mu.Unlock()
}

// kubernetesSnapshot is one in-window read of the Kubernetes plane.
type kubernetesSnapshot struct {
	windowEnd time.Time
	objects   []liveworld.EpisodeKubernetesObject
	err       error
}

var _ episodeharness.Environment = (*Environment)(nil)

// New validates the options.
func New(opts Options) (*Environment, error) {
	if opts.Session == nil {
		return nil, fmt.Errorf("%w: session is required", ErrEnvironment)
	}
	if opts.Resolver == nil {
		return nil, fmt.Errorf("%w: provider resolver is required", ErrEnvironment)
	}
	if opts.Clock == nil {
		return nil, fmt.Errorf("%w: clock is required", ErrEnvironment)
	}
	if opts.Warm <= 0 {
		opts.Warm = DefaultWarm
	}
	if opts.MetricStep <= 0 {
		opts.MetricStep = DefaultMetricStep
	}
	if opts.KubernetesSnapshotLead <= 0 {
		opts.KubernetesSnapshotLead = DefaultKubernetesSnapshotLead
	}
	if opts.TraceSettle <= 0 {
		opts.TraceSettle = DefaultTraceSettle
	}
	if opts.TraceHorizonTimeout <= 0 {
		opts.TraceHorizonTimeout = DefaultTraceHorizonTimeout
	}

	salt := make([]byte, imageSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("%w: image salt: %v", ErrEnvironment, err)
	}

	return &Environment{opts: opts, imageSalt: salt}, nil
}

// Resolver is the live provider seam.
func (e *Environment) Resolver() provider.Resolver { return e.opts.Resolver }

// Materialize deploys the world and returns its evaluator-class identity:
// the seed, the bundle and private-truth digests, and the private
// per-service slot -> target mapping. None of it is Brain-visible.
func (e *Environment) Materialize(ctx context.Context) (episodeharness.World, error) {
	if err := e.opts.Session.Materialize(ctx); err != nil {
		return episodeharness.World{}, err
	}
	identity, err := e.opts.Session.World()
	if err != nil {
		return episodeharness.World{}, err
	}
	if !identity.Valid() {
		return episodeharness.World{}, fmt.Errorf("%w: materialized world identity is incomplete", ErrEnvironment)
	}

	world := episodeharness.World{
		Seed:                     identity.Seed,
		Namespace:                identity.Namespace,
		MaterializedBundleSHA256: identity.MaterializedBundleSHA256,
		Identity: evaluator.WorldIdentity{
			WorldBundleSHA256: identity.WorldBundleSHA256,
			WorldTruthSHA256:  identity.WorldTruthSHA256,
			GeneratorSHA:      identity.GeneratorSHA,
		},
		Slots:               identity.Slots,
		ContentionReachable: identity.ContentionReachable,
	}
	if e.opts.BindWorld != nil {
		names := make([]string, 0, len(world.ContentionReachable))
		for name := range world.ContentionReachable {
			names = append(names, name)
		}
		sort.Strings(names)
		world.DatastoreAddresses = e.opts.Session.DatastoreAddresses(ctx, names)

		namespace := e.opts.Session.Namespace()
		if namespace == "" {
			return episodeharness.World{}, fmt.Errorf("%w: the materialized world has no namespace to bind", ErrEnvironment)
		}
		if err := e.opts.BindWorld(namespace, world); err != nil {
			return episodeharness.World{}, fmt.Errorf("%w: bind the provider seam to the world: %w", ErrEnvironment, err)
		}
	}

	return world, nil
}

// Deploy returns once every workload of the complete world is ready, by the
// unchanged 4-minute semantic readiness budget.
func (e *Environment) Deploy(ctx context.Context) error {
	return e.opts.Session.Deploy(ctx)
}

// checkTraffic verifies the deployed world realizes the plan's traffic.
//
// The plan's rate is what the episode REQUESTS of the world: the world was
// deployed for this plan, so its generator drives a steady arrival process
// at that rate, clamped by the world's own serialized async-consumer
// capacity. A world whose capacity is below the planned rate is still a
// legitimate episode world -- what it may not do is be described as
// delivering a rate it never drives, so the realization is checked and
// reported instead of being required to equal the plan (DB5-003, DB5-009).
func (e *Environment) checkTraffic(p trafficprofile.Profile) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrTrafficUnrealizable, err)
	}
	if t := e.opts.Session.Traffic(); t.LoadProfile != "" {
		return e.checkLoadProfileTraffic(p, t)
	}
	switch p.Kind {
	case trafficprofile.Low, trafficprofile.Normal, trafficprofile.HighSafe:
	default:
		return fmt.Errorf(
			"%w: the in-cluster generator drives a steady arrival process; profile kind %s has no live realization",
			ErrTrafficUnrealizable, p.Kind,
		)
	}
	// The generator drives a whole number of requests per second, so a
	// fractional plan rate has no live realization.
	planned := int(p.BaseRPS)
	if float64(planned) != p.BaseRPS || planned < 1 {
		return fmt.Errorf(
			"%w: the generator drives whole requests per second; the plan declares %g",
			ErrTrafficUnrealizable, p.BaseRPS,
		)
	}

	t := e.opts.Session.Traffic()
	if t.PlannedRPS != planned {
		return fmt.Errorf(
			"%w: the world was deployed for a planned %d rps, the plan declares %d",
			ErrTrafficUnrealizable, t.PlannedRPS, planned,
		)
	}
	if t.Profile != liveworld.EpisodeTrafficSteadyProfile {
		return fmt.Errorf(
			"%w: the world's generator runs the %q arrival shape, not a steady one",
			ErrTrafficUnrealizable, t.Profile,
		)
	}
	// The clamp only ever lowers the planned rate, and the generator has a
	// floor of one request per second. Anything else is not this policy's
	// output and is refused rather than interpreted.
	effective := e.opts.Session.EffectiveRequestsPerSecond()
	if effective != t.EffectiveRPS || effective < 1 || effective > planned {
		return fmt.Errorf(
			"%w: the world drives %d rps for a planned %d",
			ErrTrafficUnrealizable, effective, planned,
		)
	}

	return nil
}

// checkLoadProfileTraffic verifies a Factory-v4 load-profile episode: the
// plan is exactly the traffic plan of the world's requested healthy load
// profile, and the deployed generator runs that profile unchanged -- its
// shape, rate and burst. The deploy policy refuses a profile the world
// cannot carry instead of clamping it, so any difference here is refused,
// never interpreted.
func (e *Environment) checkLoadProfileTraffic(p trafficprofile.Profile, t liveworld.EpisodeTraffic) error {
	want, req, err := t.LoadProfilePlan()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTrafficUnrealizable, err)
	}
	if p != want {
		return fmt.Errorf("%w: the world executes load profile %s (%+v), the plan declares %+v",
			ErrTrafficUnrealizable, t.LoadProfile, want, p)
	}
	// A load profile's rates are exact thousandths of a request per
	// second; the integer fields of its traffic stay 0.
	effective := e.opts.Session.EffectiveMilliRPS()
	if t.Profile != req.Shape || t.PlannedMilliRPS != req.TargetMilliRPS || t.EffectiveMilliRPS != req.TargetMilliRPS ||
		effective != req.TargetMilliRPS || t.EffectivePeakMilliRPS != req.TargetPeakMilliRPS ||
		t.PlannedRPS != 0 || t.EffectiveRPS != 0 || t.EffectiveBurstMultiplier != req.BurstMultiplier {
		return fmt.Errorf("%w: load profile %s requested %s %d..%d milli-rps x %g, the generator runs %s %d..%d milli-rps x %g",
			ErrTrafficUnrealizable, t.LoadProfile, req.Shape, req.TargetMilliRPS, req.TargetPeakMilliRPS, req.BurstMultiplier,
			t.Profile, effective, t.EffectivePeakMilliRPS, t.EffectiveBurstMultiplier)
	}

	return nil
}

// evaluatorWorldSource is a session that can return the world it deployed
// (*liveworld.EpisodeSession).
type evaluatorWorldSource interface {
	EvaluatorWorld() (liveworld.EvaluatorWorld, error)
}

// EvaluatorWorld is the deployed world -- its generated spec and its
// identity with the private slot truth -- for evaluator-side Factory-v4
// evidence. Evaluator-private.
func (e *Environment) EvaluatorWorld() (liveworld.EvaluatorWorld, error) {
	source, ok := e.opts.Session.(evaluatorWorldSource)
	if !ok {
		return liveworld.EvaluatorWorld{}, fmt.Errorf("%w: the session cannot report its deployed world", ErrEnvironment)
	}

	return source.EvaluatorWorld()
}

// MetricStep is the metric capture step of the episode's telemetry.
func (e *Environment) MetricStep() time.Duration { return e.opts.MetricStep }

// EpisodeTraffic is the session's full traffic record: planned, effective
// and the load profile the generator executes. Evaluator-private.
func (e *Environment) EpisodeTraffic() liveworld.EpisodeTraffic {
	return e.opts.Session.Traffic()
}

// Traffic reports what the world was asked to drive, what its generator is
// configured to drive, and what the world's own counters showed across the
// baseline window. It is operator/evaluator material.
func (e *Environment) Traffic() episodeharness.TrafficRealization {
	t := e.opts.Session.Traffic()

	e.mu.Lock()
	observed := e.observedBaselineRPS
	e.mu.Unlock()

	return episodeharness.TrafficRealization{
		PlannedRPS:          t.PlannedRPS,
		EffectiveRPS:        t.EffectiveRPS,
		PlannedMilliRPS:     t.PlannedMilliRPS,
		EffectiveMilliRPS:   t.EffectiveMilliRPS,
		Profile:             t.Profile,
		ObservedBaselineRPS: observed,
		WorldRequestedRPS:   t.WorldRequestedRPS,
		WorldProfile:        t.WorldProfile,
		LimitingQueue:       t.LimitingQueue,
		LimitingService:     t.LimitingService,
		Reason:              t.Reason,
		TargetedStreams:     t.TargetedStreams,
	}
}

// TargetedStreams reports the V2 targeted-load streams the deployed world's
// generator drives (its traffic.json targeted_streams), for the runner's
// fail-closed equality with the scenario (episodeharness.TargetedLoadReporter).
func (e *Environment) TargetedStreams() []liveworld.TargetedStream {
	return e.opts.Session.Traffic().TargetedStreams
}

// Warm lets the activated in-cluster traffic generator run for the warm
// interval. Traffic is not started here: it was activated during Deploy and
// has been flowing since, which is why readiness qualified against it.
func (e *Environment) Warm(ctx context.Context, traffic trafficprofile.Profile) error {
	if err := e.checkTraffic(traffic); err != nil {
		return err
	}

	return e.opts.Clock.SleepUntil(ctx, e.opts.Clock.Now().Add(e.opts.Warm))
}

// CaptureBaseline proves every observation plane the scenario requires
// actually answers, for a window of warm traffic, before OBSERVING opens.
//
// V6 collected the baseline and discarded what it said: a plane could be
// unavailable, empty, stale or structurally invalid and the episode still
// opened its observation window, only to fail the same policy sixteen
// minutes later with nothing archived. The baseline is now admitted against
// the scenario's own required-telemetry policy -- the same policy, the same
// projection, applied to the baseline window -- and against the world
// actually carrying the episode's traffic (DB5-013, DB5-009).
func (e *Environment) CaptureBaseline(ctx context.Context, policy episodeharness.TelemetryPolicy) error {
	// The Kubernetes plane is one instantaneous read, so it is taken first
	// and the baseline window is closed after it: a snapshot taken a moment
	// after its own window closed describes nothing, exactly as it would
	// for the observation window.
	objects, kubeErr := e.opts.Session.CollectKubernetes(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	now := e.opts.Clock.Now()
	window := brainview.Window{Start: now.Add(-e.opts.Warm), End: now}
	e.mu.Lock()
	e.snapshot = &kubernetesSnapshot{windowEnd: window.End, objects: objects, err: kubeErr}
	// The pod set just before OBSERVING opens starts the tracked set anew.
	e.windowPods, e.podsUnknown, e.podsUnknownReason = map[string]bool{}, false, ""
	e.trackPodsLocked(objects, kubeErr)
	e.mu.Unlock()

	raw, err := e.collect(ctx, liveworld.EpisodeCaptureBaseline, window)
	if err != nil {
		return fmt.Errorf("%w: baseline capture: %w", ErrEnvironment, err)
	}

	view, err := brainview.Build(raw)
	if err != nil {
		return fmt.Errorf("%w: the baseline does not project: %w", ErrBaselineAdmission, err)
	}
	if err := policy.Check(raw, view); err != nil {
		return fmt.Errorf("%w: %w", ErrBaselineAdmission, err)
	}

	// The world's workload is read at its traffic ingress, and only once the
	// world graph proves the ingress receives no internal requests: an
	// ambiguous measurement is unreadable, never a rate (FC-P3-01).
	ingress := e.opts.Session.Traffic().IngressServices
	identity, worldErr := e.opts.Session.World()
	observed, ok := 0.0, false
	if worldErr == nil && externalOnlyIngress(ingress, identity.Slots) {
		observed, ok = observedIngressRate(raw, ingress, window)
	}
	e.mu.Lock()
	e.observedBaselineRPS = observed
	e.mu.Unlock()
	if !ok {
		return fmt.Errorf(
			"%w: the world's workload cannot be read: no traffic-ingress request counter on the baseline metric plane, or an ingress the world graph does not prove external-only",
			ErrBaselineAdmission,
		)
	}
	effective := float64(e.opts.Session.EffectiveMilliRPS()) / 1000
	if observed < MinObservedBaselineFraction*effective {
		return fmt.Errorf(
			"%w: the world served %.3f rps across the baseline while its generator drives %.3f rps",
			ErrBaselineAdmission, observed, effective,
		)
	}

	// The observation window opens after an admitted baseline, so the
	// continuous log capture starts now: before the window, for every
	// episode, whatever its scenario.
	e.stopLogCapture()
	capture, err := e.opts.Session.StartLogCapture(ctx, e.opts.Clock.Now)
	if err != nil {
		return fmt.Errorf("%w: the continuous log capture did not start: %w", ErrBaselineAdmission, err)
	}
	e.mu.Lock()
	e.logCapture = capture
	e.mu.Unlock()

	// The Factory-v4 CPU/memory sampler shares the capture's lifecycle.
	e.startResourceSampling(ctx)

	return nil
}

// stopLogCapture ends a running log capture without a result.
func (e *Environment) stopLogCapture() {
	e.mu.Lock()
	capture := e.logCapture
	e.logCapture = nil
	e.mu.Unlock()
	if capture != nil {
		capture.Stop()
	}
}

// finishLogCapture ends the continuous log capture for the observation
// window. With no capture running nothing can prove the window's logs.
func (e *Environment) finishLogCapture(window brainview.Window) liveworld.EpisodeLogs {
	e.mu.Lock()
	capture := e.logCapture
	e.logCapture = nil
	e.mu.Unlock()
	if capture == nil {
		return liveworld.EpisodeLogs{}
	}
	result := capture.Finish(window.Start, window.End)
	e.mu.Lock()
	e.logDiagnostics = result.Diagnostics
	e.mu.Unlock()

	return liveworld.EpisodeLogs{Complete: result.Complete, Lines: result.Lines, Pods: result.Pods}
}

// DriveTraffic holds the episode open across exactly the observation window
// while the in-cluster generator drives it. It never generates load from the
// operator's machine: doing so would be a second traffic implementation and
// would not be the traffic the world's own telemetry describes.
//
// Shortly before the window closes it reads the Kubernetes plane once. The
// plane is a single read, and the BrainView projection keeps only objects
// observed inside the window, so a read taken after the window closed would
// describe nothing.
func (e *Environment) DriveTraffic(ctx context.Context, traffic trafficprofile.Profile, window fault.ObservationWindow) error {
	if err := e.checkTraffic(traffic); err != nil {
		return err
	}

	if at := window.End.Add(-e.opts.KubernetesSnapshotLead); at.After(window.Start) {
		if err := e.opts.Clock.SleepUntil(ctx, at); err != nil {
			return err
		}
		objects, err := e.opts.Session.CollectKubernetes(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.mu.Lock()
		e.snapshot = &kubernetesSnapshot{windowEnd: window.End, objects: objects, err: err}
		e.trackPodsLocked(objects, err)
		e.mu.Unlock()
	}

	return e.opts.Clock.SleepUntil(ctx, window.End)
}

// trackPodsLocked adds one snapshot's runtime pods to the tracked set.
func (e *Environment) trackPodsLocked(objects []liveworld.EpisodeKubernetesObject, err error) {
	uids, ok := liveworld.RuntimePodUIDs(objects)
	if err != nil || !ok {
		e.podsUnknown = true
		if err != nil {
			e.podsUnknownReason = "kubernetes snapshot failed: " + err.Error()
		} else {
			e.podsUnknownReason = "runtime pods in the snapshot could not be identified"
		}

		return
	}
	if e.windowPods == nil {
		e.windowPods = map[string]bool{}
	}
	for _, uid := range uids {
		e.windowPods[uid] = true
	}
}

// logPodsCovered reports whether a log capture read every runtime pod the
// capture's snapshots showed. A pod that existed during the window and is
// missing from the read (deleted, replaced) took its in-window lines with
// it, and a pod set that could not be read proves nothing (F1-07).
func (e *Environment) logPodsCovered(read []string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.podsUnknown || e.windowPods == nil {
		return false
	}
	have := make(map[string]bool, len(read))
	for _, uid := range read {
		have[uid] = true
	}
	for uid := range e.windowPods {
		if !have[uid] {
			return false
		}
	}

	return true
}

// kubernetesFor returns the in-window snapshot taken for a window ending at
// end, if DriveTraffic took one.
func (e *Environment) kubernetesFor(end time.Time) (*kubernetesSnapshot, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.snapshot == nil || !e.snapshot.windowEnd.Equal(end) {
		return nil, false
	}

	return e.snapshot, true
}

// Collect reads the four planes for the window.
func (e *Environment) Collect(ctx context.Context, window brainview.Window) (brainview.Input, error) {
	return e.collect(ctx, liveworld.EpisodeCaptureFinal, window)
}

// Destroy deletes the episode namespace and verifies it is gone. The trace
// sink, the OTel collector and every world workload go with it.
func (e *Environment) Destroy(ctx context.Context) error {
	// Whatever path the episode took, its log capture and resource
	// sampler end with it.
	e.stopLogCapture()
	e.stopResourceSampling()
	if e.destroyed {
		return nil
	}
	result, err := e.opts.Session.Destroy(ctx)
	if err != nil {
		return fmt.Errorf("%w: destroy namespace: %w", ErrEnvironment, err)
	}
	if !result.VerifiedGone && !result.AlreadyAbsent {
		return fmt.Errorf("%w: destroy did not verify the namespace is gone", ErrEnvironment)
	}
	e.destroyed = true

	return nil
}

// logDiagnosticsRecorder is a session that can record the continuous log
// capture's diagnostics (D6-LOG-01). Optional: other sessions record none.
type logDiagnosticsRecorder interface {
	RecordLogCaptureDiagnostics(phase liveworld.EpisodeCapturePhase, diagnostics *liveworld.EpisodeLogCaptureDiagnostics) error
}

// recordLogDiagnostics attaches the environment's coverage check to the
// capture's record and writes it. It never changes a plane: the status is
// recorded as decided.
func (e *Environment) recordLogDiagnostics(phase liveworld.EpisodeCapturePhase, read []string, status brainview.CaptureStatus) {
	rec, ok := e.opts.Session.(logDiagnosticsRecorder)
	if !ok {
		return
	}
	e.mu.Lock()
	d := e.logDiagnostics
	e.logDiagnostics = nil
	if d == nil {
		d = &liveworld.EpisodeLogCaptureDiagnostics{SchemaVersion: "arena.episode.log-capture-diagnostics.v1", Reasons: []string{"no continuous capture result"}}
	}
	cov := &liveworld.EpisodeLogCoverageDiagnostic{
		SnapshotPods: len(e.windowPods), ReadPods: len(read),
		PodsUnknown: e.podsUnknown, PodsUnknownReason: e.podsUnknownReason, PlaneStatus: string(status),
	}
	have := make(map[string]bool, len(read))
	for _, uid := range read {
		have[uid] = true
	}
	for uid := range e.windowPods {
		if !have[uid] {
			cov.MissingUIDs = append(cov.MissingUIDs, uid)
		}
	}
	sort.Strings(cov.MissingUIDs)
	cov.Covered = !e.podsUnknown && e.windowPods != nil && len(cov.MissingUIDs) == 0
	d.Coverage = cov
	e.mu.Unlock()
	_ = rec.RecordLogCaptureDiagnostics(phase, d)
}
