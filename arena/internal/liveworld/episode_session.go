package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

var (
	// ErrEpisodeSession reports a misuse of the session protocol.
	ErrEpisodeSession = errors.New("liveworld: episode session")
	// ErrEpisodeNotDeployed is returned when a stage needs a deployed world
	// and there is none. It never means "deployed but empty".
	ErrEpisodeNotDeployed = fmt.Errorf("%w: world is not deployed", ErrEpisodeSession)
)

// episodeTelemetryFinalizer is the production finalize backend's ability to
// return both artifacts. arena-ctl needs only the telemetry one, so the
// EpisodeFinalizeBackend interface keeps its DAY4_FINAL shape and this is
// asserted for instead of widening it.
type episodeTelemetryFinalizer interface {
	FinalizeEpisode(
		ctx context.Context,
		args []string,
	) (episodeTelemetryArtifact, episodeLogArtifact, error)
}

var _ episodeTelemetryFinalizer = productionEpisodeFinalizeBackend{}

// EpisodeMetrics is the metric plane as the Prometheus range collection
// returned it, with the collector's own completeness report.
type EpisodeMetrics struct {
	// Complete is the DAY4_FINAL capture status: false is
	// telemetry_incomplete, which must be reported as an incomplete plane,
	// never as an empty complete one.
	Complete bool
	Series   []EpisodeMetricSeries
}

// EpisodeMetricSeries is one Prometheus series with its full label set and
// its samples in Prometheus lexical form.
type EpisodeMetricSeries struct {
	Labels  map[string]string
	Samples []EpisodeMetricSample
}

// EpisodeMetricSample keeps the exact lexical forms Prometheus returned, so
// nothing is rounded on the way to the observation plane.
type EpisodeMetricSample struct {
	Timestamp string
	Value     string
}

// EpisodeLogs is the log plane as the kubectl runtime log collection
// returned it: one raw structured-logger line per entry.
type EpisodeLogs struct {
	Complete bool
	Lines    []string
	// Pods are the UIDs of the runtime pods a complete capture read.
	Pods []string
}

// EpisodeSession is one episode's live world. It owns nothing of its own:
// every stage is the production dependency arena-ctl uses, driven in the
// same order.
//
//	Deploy             deployWorld (the arena-ctl deploy sequence)
//	CollectTelemetry   EpisodeFinalizeBackend.FinalizeEpisode, per capture phase
//	CollectTraces      the in-namespace trace sink readback
//	CollectKubernetes  the shared kubectl runner
//	Destroy            DestroyBackend (internal/destroy)
type EpisodeSession struct {
	deps Dependencies
	spec EpisodeSpec

	prepared bool
	deployed bool
	outcome  deployOutcome
}

// NewEpisodeSession validates the spec and the dependency set before
// anything is deployed.
func NewEpisodeSession(deps Dependencies, spec EpisodeSpec) (*EpisodeSession, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if deps.EpisodeFinalizeBackend == nil {
		return nil, fmt.Errorf("%w: episode finalize backend is required", ErrEpisodeSession)
	}
	if deps.DestroyBackend == nil {
		return nil, fmt.Errorf("%w: destroy backend is required", ErrEpisodeSession)
	}
	if deps.KubernetesObserver == nil {
		return nil, fmt.Errorf("%w: Kubernetes observer is required", ErrEpisodeSession)
	}
	if deps.portForward == nil {
		return nil, fmt.Errorf("%w: port-forward starter is required", ErrEpisodeSession)
	}
	if !spec.TraceSink {
		return nil, fmt.Errorf("%w: an episode needs the trace plane; deploy with the trace sink", ErrEpisodeSession)
	}
	// An episode's traffic is its plan's, not the generated world's own
	// profile and rate: without a planned rate the world would drive
	// whatever shape it was generated with, which no episode plan
	// describes (DB5-003, DB5-009).
	// A Factory-v4 load-profile episode's traffic is instead the world's
	// own requested healthy load profile, executed exactly.
	if spec.LoadProfileTraffic && spec.SteadyRPS != 0 {
		return nil, fmt.Errorf("%w: an episode drives one traffic plan: steady rate and load profile are exclusive", ErrEpisodeSession)
	}
	if spec.SteadyRPS <= 0 && !spec.LoadProfileTraffic {
		return nil, fmt.Errorf("%w: an episode needs the plan's steady arrival rate or its load-profile traffic", ErrEpisodeSession)
	}

	return &EpisodeSession{deps: deps, spec: spec}, nil
}

// Spec returns the session's episode spec.
func (s *EpisodeSession) Spec() EpisodeSpec { return s.spec }

// Materialize is the first half of the one deploy sequence: generate the
// world, verify build provenance, prepare the immutable Kind runtime image,
// observe cluster identity, verify capacity, provision MinIO credentials,
// record the private world artifact and apply the baseline manifests. It
// returns once the world exists in the cluster, before it is ready.
func (s *EpisodeSession) Materialize(ctx context.Context) error {
	if s.prepared {
		return fmt.Errorf("%w: already materialized", ErrEpisodeSession)
	}
	prepared, failure := prepareWorld(ctx, s.spec.Args(), s.deps, nil)
	if failure != nil {
		return fmt.Errorf("%w: materialize: %s", ErrEpisodeSession, failure.Error())
	}
	s.outcome.Prepared = prepared
	s.prepared = true

	return nil
}

// Deploy is the second half: qualify semantic readiness, qualify traffic
// ingress, qualify async readiness, activate traffic, qualify the complete
// world and qualify post-activation traffic. It returns only once every
// workload of the complete world is ready.
func (s *EpisodeSession) Deploy(ctx context.Context) error {
	if !s.prepared {
		return fmt.Errorf("%w: world is not materialized", ErrEpisodeSession)
	}
	if s.deployed {
		return fmt.Errorf("%w: already deployed", ErrEpisodeSession)
	}
	result, failure := readyWorld(ctx, s.outcome.Prepared, s.deps, nil)
	if failure != nil {
		return fmt.Errorf("%w: deploy: %s", ErrEpisodeSession, failure.Error())
	}
	s.outcome.Readiness = result
	s.deployed = true

	return nil
}

// EffectiveRequestsPerSecond is the rate the in-cluster traffic generator
// actually drives, after the traffic policy clamped the planned rate to what
// the world's async consumers can sustain.
func (s *EpisodeSession) EffectiveRequestsPerSecond() int {
	return s.outcome.Prepared.trafficDecision.EffectiveRPS
}

// EffectiveMilliRPS is the base rate the generator drives, exactly, in
// thousandths of a request per second, for integer and fractional worlds
// alike.
func (s *EpisodeSession) EffectiveMilliRPS() int64 {
	return s.outcome.Prepared.trafficDecision.EffectiveMilliRPS
}

// EpisodeTrafficSteadyProfile is the arrival shape an episode's generator
// runs: a constant-rate plan is a steady arrival process.
const EpisodeTrafficSteadyProfile = "steady"

// EpisodeTraffic is what the deployed world was asked to drive and what it
// drives, kept apart. It is operator/evaluator material: the Brain sees
// traffic only as the world's own telemetry.
type EpisodeTraffic struct {
	// PlannedRPS is the plan's steady arrival rate.
	PlannedRPS int
	// EffectiveRPS is the rate the generator is configured to drive, after
	// the world's async-consumer capacity clamped the planned rate.
	EffectiveRPS int
	// PlannedMilliRPS / EffectiveMilliRPS / EffectivePeakMilliRPS are the
	// planned, driven base and driven peak rates exactly. A fractional
	// load-profile episode has only these; its integer fields are 0.
	PlannedMilliRPS       int64
	EffectiveMilliRPS     int64
	EffectivePeakMilliRPS int64
	// Profile is the arrival shape the generator runs ("steady", or
	// "bursty" for a burst-shaped load profile).
	Profile string
	// EffectiveBurstMultiplier is the burst multiplier the generator runs.
	EffectiveBurstMultiplier float64
	// LoadProfile is the Factory-v4 healthy load profile the traffic
	// executes exactly; empty for a steady-rate episode.
	LoadProfile string
	// LoadPlan and LoadTarget are that profile's episode traffic plan and
	// what the generator must run, from the world's derived request.
	LoadPlan   trafficprofile.Profile
	LoadTarget LoadProfileTraffic
	// WorldRequestedRPS and WorldProfile are the generated world's own
	// traffic, which an episode replaces with the plan's.
	WorldRequestedRPS      int
	WorldRequestedMilliRPS int64
	WorldProfile           string
	// LimitingQueue and LimitingService name the async consumer whose
	// continuation capacity bounded the rate, empty when nothing did.
	LimitingQueue   string
	LimitingService string
	// Reason is the policy's own account of the decision.
	Reason string
	// IngressServices are the services the in-cluster generator sends its
	// requests to: the world's own traffic entry (for a generated world,
	// its front door). The rate they served is the workload the world
	// actually carried; the entry services readiness probes are only the
	// front door's routed targets, which see a share of it (FC-P3-01).
	IngressServices []string
	// TargetedStreams are the V2 targeted-load streams the generator drives
	// in addition to the entry traffic (the deployed world's own
	// traffic.json targeted_streams); none for every world without
	// overrides.
	TargetedStreams []TargetedStream
}

// TargetedStream is the world's targeted-load stream type
// (worldgen.WorldOverrides.TargetedLoad), re-exported so the live
// environment reads it through liveworld only.
type TargetedStream = worldgen.TargetedStream

// Traffic reports the episode's planned and effective traffic. It is valid
// once the world is materialized.
func (s *EpisodeSession) Traffic() EpisodeTraffic {
	d := s.outcome.Prepared.trafficDecision

	var plan trafficprofile.Profile
	var target LoadProfileTraffic
	if r := d.EpisodeLoadRequest; r != nil {
		if p, err := r.TrafficProfile(); err == nil {
			plan = p
			target = LoadProfileTraffic{Shape: r.Shape, TargetMilliRPS: r.TargetMilliRPS, TargetPeakMilliRPS: r.TargetPeakMilliRPS, BurstMultiplier: r.BurstMultiplier}
		}
	}

	return EpisodeTraffic{
		LoadPlan:                 plan,
		LoadTarget:               target,
		PlannedRPS:               d.EpisodePlannedRPS,
		EffectiveRPS:             d.EffectiveRPS,
		PlannedMilliRPS:          d.EpisodePlannedMilliRPS,
		EffectiveMilliRPS:        d.EffectiveMilliRPS,
		EffectivePeakMilliRPS:    d.EffectivePeakMilliRPS,
		WorldRequestedMilliRPS:   d.WorldRequestedMilliRPS,
		Profile:                  d.EffectiveProfile,
		EffectiveBurstMultiplier: d.EffectiveBurstMultiplier,
		LoadProfile:              d.EpisodeLoadProfile,
		WorldRequestedRPS:        d.WorldRequestedRPS,
		WorldProfile:             d.WorldProfile,
		LimitingQueue:            d.LimitingQueue,
		LimitingService:          d.LimitingService,
		Reason:                   d.Reason,
		IngressServices:          append([]string(nil), s.outcome.Prepared.trafficIngress...),
		TargetedStreams:          append([]TargetedStream(nil), s.outcome.Prepared.generatedWorld.Traffic.TargetedStreams...),
	}
}

// World is the deployed world's evaluator-class identity.
func (s *EpisodeSession) World() (EpisodeWorldIdentity, error) {
	if !s.prepared {
		return EpisodeWorldIdentity{}, ErrEpisodeNotDeployed
	}

	return s.outcome.Prepared.episodeWorld.clone(), nil
}

// EvaluatorWorld is the deployed world as the evaluator sees it: the spec
// of the bundle the episode generated and materialized, and its world
// identity with the private slot ground truth. Evaluator-private, never
// Brain-visible; nothing regenerates it.
type EvaluatorWorld struct {
	Spec     worldgen.WorldSpec
	Identity EpisodeWorldIdentity
}

// EvaluatorWorld returns a deep copy of the deployed world for
// evaluator-side Factory-v4 evidence.
func (s *EpisodeSession) EvaluatorWorld() (EvaluatorWorld, error) {
	if !s.prepared {
		return EvaluatorWorld{}, ErrEpisodeNotDeployed
	}
	if w := s.outcome.Prepared.generatedWorld; w.GenerationConfigVersion == "" || w.ServiceCount == 0 || len(w.Services) == 0 {
		// Never an empty spec in place of the deployed one (D7-FV4-011).
		return EvaluatorWorld{}, fmt.Errorf("%w: the deployed world's generated spec was not retained", ErrEpisodeSession)
	}
	raw, err := json.Marshal(s.outcome.Prepared.generatedWorld)
	if err != nil {
		return EvaluatorWorld{}, err
	}
	var spec worldgen.WorldSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return EvaluatorWorld{}, err
	}

	return EvaluatorWorld{Spec: spec, Identity: s.outcome.Prepared.episodeWorld.clone()}, nil
}

// LoadProfileTraffic is what a load-profile episode's generator must run:
// the requested shape, rate and burst of the world's healthy load profile.
type LoadProfileTraffic struct {
	Shape              string
	TargetMilliRPS     int64
	TargetPeakMilliRPS int64
	BurstMultiplier    float64
}

// LoadProfilePlan is the traffic's Factory-v4 load-profile plan and what
// the generator must run. It fails when the traffic is not a load-profile
// episode's or carries no derived request.
func (t EpisodeTraffic) LoadProfilePlan() (trafficprofile.Profile, LoadProfileTraffic, error) {
	if err := worldgen.CheckLoadProfile(worldgen.HealthyLoadProfile(t.LoadProfile)); err != nil {
		return trafficprofile.Profile{}, LoadProfileTraffic{}, err
	}
	if t.LoadPlan == (trafficprofile.Profile{}) || t.LoadTarget.TargetMilliRPS < 1 {
		return trafficprofile.Profile{}, LoadProfileTraffic{}, fmt.Errorf("%w: load profile %s carries no derived request", ErrEpisodeSession, t.LoadProfile)
	}

	return t.LoadPlan, t.LoadTarget, nil
}

// Namespace is the episode namespace. It is derived from the spec by the
// one materialization rule, so it is known before Deploy and still known
// after a Deploy that failed part-way through applying the world.
func (s *EpisodeSession) Namespace() string {
	namespace, err := materialize.EpisodeNamespace(s.spec.EpisodeID)
	if err != nil {
		return ""
	}

	return namespace
}

// EntryServices are the ready entry services the world qualified with.
func (s *EpisodeSession) EntryServices() []string {
	return append([]string(nil), s.outcome.Readiness.EntryServices...)
}

// telemetryArgs renders the episode-finalize arguments for one window. It is
// the same flag set arena-ctl episode-finalize parses, filled from deploy
// truth rather than from an operator.
func (s *EpisodeSession) telemetryArgs(phase EpisodeCapturePhase, start, end time.Time, step time.Duration) []string {
	world := s.outcome.Prepared.episodeWorld
	identity := s.outcome.Prepared.clusterIdentity

	return []string{
		"-episode-id", s.spec.EpisodeID,
		"-world-bundle-sha256", world.WorldBundleSHA256,
		"-materialized-bundle-sha256", world.MaterializedBundleSHA256,
		"-execution-bundle-sha256", s.outcome.Prepared.executionBundleSHA256,
		"-namespace", world.Namespace,
		"-kubectl-context", identity.KubectlContext,
		"-kubernetes-cluster", identity.KubernetesCluster,
		"-kube-system-uid", identity.KubeSystemUID,
		"-start", start.UTC().Format(time.RFC3339Nano),
		"-end", end.UTC().Format(time.RFC3339Nano),
		"-step", strconv.FormatInt(int64(step/time.Second), 10) + "s",
		"-capture-phase", string(phase),
	}
}

// CollectTelemetry runs the DAY4_FINAL episode finalization for the window
// and returns the metric and log planes.
//
// An incomplete capture is NOT an error here: incompleteness is an
// observation-plane fact the caller must report as such. Only a failure that
// leaves no artifact at all is an error.
func (s *EpisodeSession) CollectTelemetry(
	ctx context.Context,
	phase EpisodeCapturePhase,
	start time.Time,
	end time.Time,
	step time.Duration,
) (EpisodeMetrics, EpisodeLogs, error) {
	if !s.deployed {
		return EpisodeMetrics{}, EpisodeLogs{}, ErrEpisodeNotDeployed
	}

	// The baseline readback and the observation-window capture are
	// separate artifacts of the same episode; a capture with no phase
	// would collide with the other's write-once record (DB5-002).
	if !validEpisodeCapturePhase(phase) {
		return EpisodeMetrics{}, EpisodeLogs{}, fmt.Errorf(
			"%w: episode capture phase is invalid", ErrEpisodeSession,
		)
	}

	finalizer, ok := s.deps.EpisodeFinalizeBackend.(episodeTelemetryFinalizer)
	if !ok {
		return EpisodeMetrics{}, EpisodeLogs{}, fmt.Errorf(
			"%w: episode finalize backend does not finalize an episode's telemetry and logs together",
			ErrEpisodeSession,
		)
	}

	telemetry, logs, err := finalizer.FinalizeEpisode(
		ctx,
		s.telemetryArgs(phase, start, end, step),
	)

	if err != nil &&
		!errors.Is(err, ErrTelemetryIncomplete) &&
		!errors.Is(err, ErrEpisodeLogsIncomplete) {

		return EpisodeMetrics{}, EpisodeLogs{}, fmt.Errorf("%w: collect telemetry: %w", ErrEpisodeSession, err)
	}

	return episodeMetricsFromTelemetry(telemetry), EpisodeLogs{
		Complete: logs.CaptureStatus == "logs_complete",
		Lines:    append([]string(nil), logs.RawLines...),
		Pods:     append([]string(nil), logs.CollectedPods...),
	}, nil
}

// CollectTraces reads the episode's spans back out of the in-namespace trace
// sink for the window, as of the sink-clock delivery barrier asOf (zero:
// none, the sink's current state).
func (s *EpisodeSession) CollectTraces(
	ctx context.Context,
	start time.Time,
	end time.Time,
	asOf time.Time,
) (tracesink.Document, error) {
	if !s.deployed {
		return tracesink.Document{}, ErrEpisodeNotDeployed
	}

	return traceReadbackClient{
		starter: s.deps.portForward,
		client:  s.deps.HTTPClient,
	}.Collect(ctx, s.Namespace(), start, end, asOf)
}

// StartLogCapture starts the episode's continuous log capture over the
// namespace's runtime pods (NEW-FS1-01). It returns once pod discovery has
// reported the world, so the capture covers every window that opens after
// it; the caller owns the capture and must Finish or Stop it.
func (s *EpisodeSession) StartLogCapture(ctx context.Context, now func() time.Time) (EpisodeLogCapturer, error) {
	if !s.deployed {
		return nil, ErrEpisodeNotDeployed
	}
	if s.deps.logStreamer == nil {
		return nil, fmt.Errorf("%w: no log streamer for the continuous log capture", ErrEpisodeSession)
	}

	capture, err := startEpisodeLogCapture(ctx, s.deps.logStreamer, s.Namespace(), now)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEpisodeSession, err)
	}

	return capture, nil
}

// CollectKubernetes reads the raw arena-owned Kubernetes objects of the
// episode namespace. They are never archived raw and never reach a
// BrainView except through the allowlist projection.
func (s *EpisodeSession) CollectKubernetes(ctx context.Context) ([]EpisodeKubernetesObject, error) {
	if !s.deployed {
		return nil, ErrEpisodeNotDeployed
	}

	return s.deps.KubernetesObserver.Observe(ctx, s.Namespace())
}

// Destroy deletes the episode namespace and verifies it is gone. The trace
// sink, the collector and every world workload go with it.
//
// It is usable even when Deploy failed part-way: the namespace is derived
// from the spec's episode id by the same materialization rule, so a world
// that was partly applied is still cleaned up.
func (s *EpisodeSession) Destroy(ctx context.Context) (DestroyResult, error) {
	namespace := s.Namespace()
	if namespace == "" {
		return DestroyResult{}, fmt.Errorf("%w: no namespace to destroy", ErrEpisodeSession)
	}

	return s.deps.DestroyBackend.Destroy(ctx, namespace)
}

// RecordLogCaptureDiagnostics writes the continuous log capture's
// operator-side diagnostics for a capture phase (D6-LOG-01). It is a
// diagnostic record only: it never changes any plane's completeness, and
// it writes nothing when no log root is configured.
func (s *EpisodeSession) RecordLogCaptureDiagnostics(phase EpisodeCapturePhase, diagnostics *EpisodeLogCaptureDiagnostics) error {
	if diagnostics == nil || s.deps.logDiagnosticsRoot == "" {
		return nil
	}
	name, err := episodeArtifactName(s.spec.EpisodeID, phase, "log-capture-diagnostics")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrEpisodeSession, err)
	}
	raw, err := json.MarshalIndent(diagnostics, "", " ")
	if err != nil {
		return err
	}
	dir := filepath.Join(s.deps.logDiagnosticsRoot, "episodes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()

		return err
	}

	return f.Close()
}
