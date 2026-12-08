package episodeharness

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

// Runner executes one scenario as one episode. Every field is required.
type Runner struct {
	// Registry is the caller's registry. The runner uses only AdmitPlan and
	// SelectForEpisode (the EPISODE_PLAN gate), so only QUALIFIED actuators
	// can run; there is no other path.
	Registry *fault.Registry
	// Journal is the control-state store the fault controller owns for the
	// run (the durable FSStore in a real run).
	Journal controlstate.Store
	// Store is the CP6 local episode store the archive is finalized in.
	Store *episodestore.LocalStore
	Env   Environment
	Clock Clock
	// Live is the opt-in live observation lane (live_lane.go). The zero
	// value is off and changes nothing.
	Live LiveLane
	// Phases is the adaptive-phase contract (adaptive.go). The zero value
	// is DefaultPhasePolicy; either way the policy used is recorded with
	// its digest in Result.Phases.
	Phases PhasePolicy
	// Drain, when set, is part of every fault's recovery criterion
	// (DBLV-003): recovery holds only while the actuator verifies its
	// target recovered AND Drain reports the world drained back to its
	// own baseline phase. An error is not drained.
	Drain DrainCheck
	// Screen reads the baseline internal rate for a scenario whose options
	// declare a pre-injection screen (experiment_options.go); nil refuses such a
	// scenario and is inert for every other.
	Screen ScreenProbe
	// PreInjectionGate, when set, is the run-level pre-injection screen
	// (pre_injection_gate.go): evaluated with Screen on the admitted
	// baseline before anything is injected, outside the scenario (its plan
	// ID and digest do not change). Nil (the default) is fully inert. It is
	// refused, before anything is admitted, on any scenario it does not
	// apply to and together with an options screen.
	PreInjectionGate *PreInjectionGate
	// Remediations, when set, is the ODYS executor's intervention audit
	// (ODYS_INTERVENTION_AUDIT_DIR, INTERFACES section 4): a fault target
	// found replaced or cleared is attributed to an ODYS remediation of it
	// when the audit accounts for the change (REPLACED_BY_REMEDIATION,
	// cleared_by_remediation in the journal), so the episode stays VALID and
	// recovery is measured from that action. It is evidence the harness
	// reads, never a harness state. Nil (the default) is today's behaviour.
	// It needs an environment whose resolver is a RemediationTargeter.
	Remediations RemediationAudit
}

// RemediationAudit attributes a change of a fault target found at instant
// at to an ODYS remediation (remediationaudit.Audit).
type RemediationAudit interface {
	Attribute(t remediationaudit.Target, at time.Time) (controlstate.Remediation, bool)
}

// RemediationTargeter is the optional resolver capability that names what
// an ODYS remediation of a fault target acts on in the bound episode world
// (fault/live.Resolver).
type RemediationTargeter interface {
	RemediationTarget(ref provider.Ref) (remediationaudit.Target, bool)
}

// DrainCheck reports whether the world's queues and request rate are back
// to the baseline phase [baselineStart, baselineEnd] at now.
type DrainCheck func(ctx context.Context, baselineStart, baselineEnd, now time.Time) (bool, error)

// CriterionBacklogNotDrained is the recovery criterion while the target has
// recovered but the world has not drained.
const CriterionBacklogNotDrained = "BACKLOG_NOT_DRAINED"

// phasePolicy is the policy this run uses.
func (r Runner) phasePolicy() PhasePolicy {
	if r.Phases == (PhasePolicy{}) {
		return DefaultPhasePolicy
	}

	return r.Phases
}

// RunInput identifies one run.
type RunInput struct {
	// EpisodeID must be fresh for every run and opaque: it is Brain-visible
	// (episode-inspect --brain-safe prints it), so it must never encode the
	// scenario, arm, fault or relationship.
	EpisodeID   string
	EpisodeSeed int64
}

// Step is one harness step of a fault and its outcome.
type Step struct {
	Name     string
	Status   string
	At       time.Time
	Evidence *fault.Evidence
}

// FaultReport is the harness-side record of one fault's lifecycle. It is
// operator/evaluator material, never archived and never Brain-visible.
type FaultReport struct {
	FaultID             string
	RecoveryMode        fault.RecoveryMode
	Steps               []Step
	AppliedAt           time.Time
	RecoveryRequestedAt time.Time
	RemovedAt           time.Time
	Lifecycle           []episode.FaultState
	Outcome             episode.FaultOutcome
	Journal             controlstate.Record
	// ActuationError is the provider's own refusal or failure text when the
	// target did not resolve or Inject returned an error (EP-ERR-LOST-1).
	// Operator material only, like the rest of this report: it never enters
	// the archive, the journal or the dataset.
	ActuationError string
	// Effect and Recovery are this fault's adaptive phases. Each is owned
	// by the fault's own driver goroutine until the scheduler is done.
	Effect   *PhaseRecord
	Recovery *PhaseRecord
	// RecoveryAnchor is RecoveryAnchorEffectEnd when the RECOVERY phase
	// starts at the end of the EFFECT phase instead of at RemovedAt.
	RecoveryAnchor string
	// anchoredRecoveryConfirmed: for an EFFECT_END-anchored recovery, one
	// read of [recovery start, now) taken after the controller's verdict
	// showed the recovery criterion still holding over everything the
	// controller's own window covered after the EFFECT phase.
	anchoredRecoveryConfirmed bool
	// anchoredConfirmation is that read as recorded evidence (C13, Q01 v3
	// anchored_recovery C11-C14): nil when no read was taken.
	anchoredConfirmation *RecoveryConfirmation
	// drainChecks are the C14 DC-1 drain-term evaluations (O2).
	drainChecks []DrainCheckRecord
	// recoveryDeferral is why a version-11 effect member's recovery read
	// was never taken (CriterionCauseNotRemoved); empty otherwise.
	recoveryDeferral string
}

// Result is the outcome of one run.
type Result struct {
	Scenario       ID
	ScenarioDigest string
	EpisodeID      string
	State          episode.EpisodeState
	History        []episode.EpisodeState
	Verdict        episode.Verdict
	TruthSeal      evaluator.TruthSeal
	Window         fault.ObservationWindow
	Faults         []FaultReport
	// Traffic is what the world was asked to drive and what it drove. It is
	// operator/evaluator material, recorded once the baseline is admitted.
	Traffic TrafficRealization
	// OnsetShift is how far this run moved its scenario's fault schedule.
	// It is operator/evaluator material: the truth is sealed from the
	// shifted plan, and the BrainView never carries it.
	OnsetShift time.Duration
	// ForeignJournalRecords are non-terminal records of OTHER episodes that
	// this run found in the shared journal and left untouched. They are
	// reported so an operator can reconcile them deliberately; this run
	// never does (DB5-006).
	ForeignJournalRecords []controlstate.Key
	// Sealed is set once the episode is ARCHIVED; Cleanup needs it.
	Sealed episode.SealedEpisode
	// Archive is set once the archive is finalized (authoritative).
	Archive episodestore.Result
	// Phases records when and why every adaptive phase ended, under which
	// policy. It is operator/evaluator material, never Brain-visible.
	Phases PhaseReport
	// Screen is the pre-injection screen evaluation; nil unless the
	// scenario's options declare one or the run has a PreInjectionGate.
	Screen *ScreenRecord `json:"Screen,omitempty"`
	// BrainPlane5s (DUAL-CADENCE CANDIDATE) is the Brain plane's outcome:
	// ARCHIVED or why the episode has no BRAIN_5S view; "" when the
	// environment has no Brain plane (disabled). In-process only; the
	// dataset admission records it as brainview_5s_status.
	BrainPlane5s brainview.Plane5sStatus `json:"-"`
	// LiveLane counts the opt-in live observation lane's views (live_lane.go).
	// Operator-side only: not serialized, never sealed, never in a verdict.
	LiveLane LiveLaneResult `json:"-"`
	// Control is a healthy control's action record (healthy_control.go):
	// label-side only, never Brain-visible; nil for every other scenario.
	Control *healthycontrol.Report `json:"Control,omitempty"`
}

// Finalized reports whether the run produced an authoritative archive.
func (r Result) Finalized() bool { return r.Archive.ArchiveSHA256 != "" }

var ErrRunner = errors.New("episodeharness: run failed")

// cleanupBudget bounds the failure path's best-effort recovery. It is
// generous enough for a real revert and rollout, and it runs on a context
// detached from the run's own, so a cancelled run still cleans up.
const cleanupBudget = 3 * time.Minute

func (r Runner) check() error {
	if r.Registry == nil || r.Journal == nil || r.Store == nil || r.Env == nil || r.Clock == nil {
		return fmt.Errorf("%w: registry, journal, store, environment and clock are required", ErrRunner)
	}

	return r.phasePolicy().Validate()
}

// Run executes the scenario. Admission happens first: if any scheduled
// actuator is not QUALIFIED nothing else is touched (no environment stage,
// no journal record, no archive) and the registry's QUALIFICATION_REJECTED
// error is returned.
//
// An INVALID verdict is a legitimate terminal outcome: Run returns the
// result with State INVALID and no error, and nothing is archived. FAILED
// and ABORTED return an error.
func (r Runner) Run(ctx context.Context, sc Scenario, in RunInput) (Result, error) {
	if err := r.check(); err != nil {
		return Result{}, err
	}
	if err := sc.Validate(); err != nil {
		return Result{}, err
	}
	// A healthy control's action needs its actuator: refused before anything
	// is admitted or deployed.
	if c := sc.Control; c != nil && c.Kind != healthycontrol.KindNone {
		if _, ok := r.controlActuator(); !ok {
			return Result{}, fmt.Errorf("%w: the %s control needs an environment with a healthy-control actuator", ErrRunner, c.Kind)
		}
	}
	if !controlstate.ValidEpisodeID(in.EpisodeID) {
		return Result{}, fmt.Errorf("%w: invalid episode id", ErrRunner)
	}
	digest, err := sc.Digest()
	if err != nil {
		return Result{}, err
	}
	policy := r.phasePolicy()
	res := Result{
		Scenario: sc.ID, ScenarioDigest: digest, EpisodeID: in.EpisodeID,
		Phases: PhaseReport{PolicyVersion: policy.Version, PolicyDigest: policy.Digest()},
	}
	// The run-level pre-injection gate applies only to its two shapes and
	// never alongside an options screen: refused before anything is
	// admitted or touched.
	if g := r.PreInjectionGate; g != nil {
		if err := g.check(sc); err != nil {
			return res, fmt.Errorf("%w: %w", ErrScreenRefused, err)
		}
	}
	// A scenario whose V2 options declare a phase policy runs exactly it:
	// any other runner policy is refused before anything is admitted.
	if want, declared := sc.ExperimentPhasePolicy(); declared && policy != want {
		return res, fmt.Errorf("%w: runner phase policy %s, the scenario's options declare %s", ErrRunner, policy.Digest(), want.Digest())
	}

	plan := sc.Plan
	plan.ID = in.EpisodeID
	// The run's own schedule: the scenario's, shifted by an onset derived
	// from this run's identity, so the fault's onset is not the same
	// inferable instant in every episode (DB5-012). The shift is part of
	// the plan, which is sealed into the evaluator truth and is never
	// Brain-visible.
	shift := onsetShift(sc, in)
	plan.Faults = shiftScenarioSchedule(sc, shift)
	if err := checkOnset(sc, plan.Faults); err != nil {
		return res, err
	}
	if sc.isCompound() && shift != CompoundOnsetShift {
		return res, fmt.Errorf("%w: %w, got %s", ErrRunner, errCompoundOnset, shift)
	}
	res.OnsetShift = shift
	admitted, err := r.Registry.AdmitPlan(plan)
	if err != nil {
		return res, fmt.Errorf("episodeharness: admission: %w", err)
	}
	bindings, modes, err := bindFaults(sc, admitted)
	if err != nil {
		return res, err
	}
	ep, err := admitted.NewEpisode()
	if err != nil {
		return res, err
	}

	run := &episodeRun{r: r, sc: sc, plan: plan, admitted: admitted, ep: ep, res: &res, modes: modes}
	err = run.execute(ctx, in, bindings)
	res.State, res.History = ep.State(), ep.History()
	if v, ok := ep.Verdict(); ok {
		res.Verdict = v
	}

	return res, err
}

// bindFaults checks every admitted actuator against the scenario binding and
// takes the RecoveryMode from the registry's declaration, never from input.
func bindFaults(sc Scenario, admitted fault.AdmittedPlan) (map[string]evaluator.FaultBinding, map[string]fault.RecoveryMode, error) {
	bindings := map[string]evaluator.FaultBinding{}
	modes := map[string]fault.RecoveryMode{}
	for _, f := range sc.Faults {
		resolved, ok := admitted.Actuator(f.FaultID)
		if !ok {
			return nil, nil, fmt.Errorf("%w: fault %s was not admitted", ErrRunner, f.FaultID)
		}
		d := resolved.Descriptor()
		if d.Provider != f.Target.ProviderKind {
			return nil, nil, fmt.Errorf("%w: fault %s targets %s but is registered for %s", ErrRunner, f.FaultID, f.Target.ProviderKind, d.Provider)
		}
		params := make(map[string]int64, len(f.Params))
		for k, v := range f.Params {
			params[k] = v
		}
		bindings[f.FaultID] = evaluator.FaultBinding{Target: f.Target, RecoveryMode: d.RecoveryMode, Params: params}
		modes[f.FaultID] = d.RecoveryMode
	}

	return bindings, modes, nil
}

type episodeRun struct {
	r        Runner
	sc       Scenario
	plan     episode.EpisodePlan
	admitted fault.AdmittedPlan
	ep       *episode.Episode
	res      *Result
	modes    map[string]fault.RecoveryMode

	ctl       *fault.Controller
	t0        time.Time
	namespace string // the materialized world namespace
	reports   map[string]*FaultReport
}

func (e *episodeRun) advance(states ...episode.EpisodeState) error {
	for _, s := range states {
		if err := e.ep.Advance(s); err != nil {
			return err
		}
	}

	return nil
}

// fail ends the episode in FAILED (or ABORTED when the caller cancelled)
// and, if fault interventions may exist, asks a best-effort controller
// Resume to move them toward removal. Nothing is archived.
func (e *episodeRun) fail(ctx context.Context, cause error) error {
	terminal := episode.EpisodeFailed
	if ctx.Err() != nil {
		terminal = episode.EpisodeAborted
	}
	if err := e.ep.Advance(terminal); err != nil {
		cause = errors.Join(cause, err)
	}
	if e.ctl != nil {
		// Cleanup outlives the run's context: a cancelled or signalled run
		// is exactly when a landed mutation must still be removed
		// (DB5-005).
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
		defer cancel()
		if err := e.ctl.Cleanup(rctx); err != nil {
			cause = errors.Join(cause, fmt.Errorf("best-effort recovery: %w", err))
		}
		if foreign := e.ctl.ForeignRecords(); len(foreign) > 0 {
			e.res.ForeignJournalRecords = foreign
		}
	}

	return fmt.Errorf("%w: episode %s: %w", ErrRunner, terminal, cause)
}

func (e *episodeRun) execute(ctx context.Context, in RunInput, bindings map[string]evaluator.FaultBinding) error {
	r := e.r

	world, err := r.Env.Materialize(ctx)
	if err != nil {
		return e.fail(ctx, fmt.Errorf("materialize: %w", err))
	}
	e.namespace = world.Namespace
	// An INDEPENDENT compound is only labelled so when the materialized
	// world's own dependency graph proves it, before anything is deployed
	// or injected (F1-10). Target inequality alone is not independence.
	if e.plan.Relationship == episode.RelationshipIndependent && len(e.sc.Faults) > 1 {
		if err := proveIndependent(world.Slots, e.sc.Faults); err != nil {
			return e.fail(ctx, err)
		}
	}
	// C14 DC-1: the dependent pair is labelled so only when the same graph
	// proves the DOWN1 rule (ProveDependent), before anything is deployed.
	if e.sc.isCompound() {
		proof, err := proveDC1(world.Slots, e.sc.Faults)
		if err != nil {
			return e.fail(ctx, err)
		}
		e.res.Phases.Compound = &CompoundRecord{ScenarioID: string(SDependentCompound) + "/" + DependentCompoundDC1, Proof: proof,
			OnsetShiftNS: int64(e.res.OnsetShift), DrainRule: CompoundDrainRule, MemberRule: CompoundMemberRule,
			Windows: []CompoundWindow{}}
	}
	if err := e.advance(episode.EpisodeMaterialized, episode.EpisodeDeploying); err != nil {
		return e.fail(ctx, err)
	}
	if err := r.Env.Deploy(ctx); err != nil {
		return e.fail(ctx, fmt.Errorf("deploy: %w", err))
	}
	if err := e.advance(episode.EpisodeReady, episode.EpisodeWarming); err != nil {
		return e.fail(ctx, err)
	}
	if err := e.baseline(ctx); err != nil {
		return e.fail(ctx, err)
	}
	if reporter, ok := r.Env.(TrafficReporter); ok {
		e.res.Traffic = reporter.Traffic()
	}
	if err := e.advance(episode.EpisodeBaselineCaptured); err != nil {
		return e.fail(ctx, err)
	}

	// The truth is sealed before OBSERVING and never changes afterwards.
	truth, err := evaluator.NewTruth(evaluator.TruthInput{
		EpisodeID: in.EpisodeID,
		Plan:      e.plan,
		Bindings:  bindings,
		Seeds:     evaluator.Seeds{World: world.Seed, Episode: in.EpisodeSeed},
		World:     world.Identity,
		Slots:     world.Slots,
	})
	if err != nil {
		return e.fail(ctx, err)
	}
	sealedTruth, err := evaluator.Seal(truth)
	if err != nil {
		return e.fail(ctx, err)
	}
	e.res.TruthSeal = sealedTruth.Seal()
	worldOwnerID, err := world.OperationalOwnerID()
	if err != nil {
		return e.fail(ctx, err)
	}
	if err := e.advance(episode.EpisodeTruthSealed); err != nil {
		return e.fail(ctx, err)
	}

	ctl, err := fault.NewController(fault.ControllerConfig{
		Store:   r.Journal,
		Resolve: r.Registry.SelectForEpisode,
		Now:     r.Clock.Now,
		// The journal is shared by every run against this environment, so
		// the controller is scoped to this episode: another episode's
		// leftover record belongs to another world and is reported, never
		// driven (DB5-006).
		EpisodeID:     e.plan.ID,
		WorldOwnerID:  worldOwnerID,
		RecoveryGrace: e.sc.Timing.RecoveryGrace,
		Remediation:   e.remediationAttributor(),
	})
	if err != nil {
		return e.fail(ctx, err)
	}
	e.ctl = ctl
	defer func() { _ = ctl.Close() }()

	if err := e.advance(episode.EpisodeObserving); err != nil {
		return e.fail(ctx, err)
	}
	// BLIND-2: the window opens on the next whole second. Fault instants are
	// t0 plus whole seconds (OnsetResolution), so an unaligned t0 gave every
	// journal deadline the sub-second fraction of the Brain-visible window
	// bounds; aligned, no fault instant shares a non-zero fraction with them.
	// The wait is under one second and changes no schedule offset.
	now := r.Clock.Now()
	e.t0 = alignObservationStart(now)
	if e.t0.After(now) {
		if err := r.Clock.SleepUntil(ctx, e.t0); err != nil {
			return e.fail(ctx, err)
		}
	}
	// The plan's ObservationWindow is both the scientific hard maximum and
	// the fixed, arm-independent Brain-visible capture window.
	window := fault.ObservationWindow{Start: e.t0, End: e.t0.Add(e.plan.ObservationWindow)}
	e.res.Window = window

	e.reports = map[string]*FaultReport{}
	for _, f := range e.plan.Faults {
		e.reports[f.FaultID] = &FaultReport{FaultID: f.FaultID, RecoveryMode: e.modes[f.FaultID]}
	}

	trafficCtx, stopTraffic := context.WithCancel(ctx)
	defer stopTraffic()
	trafficDone := make(chan error, 1)
	go func() { trafficDone <- r.Env.DriveTraffic(trafficCtx, e.plan.Traffic, window) }()

	// A healthy control's no-fault action (healthy_control.go) runs on its
	// own schedule underneath OBSERVING; the episode waits for it before the
	// observation closes, and an action that did not complete fails it.
	type controlResult struct {
		rep healthycontrol.Report
		err error
	}
	var controlDone chan controlResult
	if e.sc.Control != nil {
		controlCtx, stopControl := context.WithCancel(ctx)
		defer stopControl()
		controlDone = make(chan controlResult, 1)
		go func() {
			rep, err := e.runControl(controlCtx, e.t0, in.EpisodeID)
			controlDone <- controlResult{rep, err}
		}()
	}

	finishLive, stopLive := r.startLiveLane(ctx, e.t0, window.End)
	liveStopped := false
	endLiveWith := func(f func() LiveLaneResult) {
		if !liveStopped {
			liveStopped = true
			e.res.LiveLane = f()
		}
	}
	endLive := func() { endLiveWith(stopLive) }
	defer endLive()

	sched := e.ep.Scheduler()
	if err := e.ep.StartInterventions(ctx, e.drive); err != nil {
		endLive()
		stopTraffic()
		<-trafficDone

		return e.fail(ctx, err)
	}
	// Fault lifecycles run concurrently underneath OBSERVING.
	// RECOVERY_OBSERVING begins once every fault is in its recovery phase.
	select {
	case <-sched.RecoveryPhaseReached():
	case <-sched.Done():
	}
	if err := e.advance(episode.EpisodeRecoveryObserving); err != nil {
		endLive()
		<-sched.Done()
		stopTraffic()
		<-trafficDone
		e.collectReports()

		return e.fail(ctx, errors.Join(err, driverErrors(sched)))
	}
	<-sched.Done()
	e.collectReports()
	if err := driverErrors(sched); err != nil {
		stopTraffic()
		<-trafficDone

		return e.fail(ctx, err)
	}
	if controlDone != nil {
		out := <-controlDone
		e.res.Control = &out.rep
		if out.err != nil {
			endLive()
			stopTraffic()
			<-trafficDone

			return e.fail(ctx, out.err)
		}
	}
	// The scientific observation closes adaptively (label-side); the
	// Brain-visible capture window stays the predeclared full window.
	window, err = e.closeObservation(ctx, window, trafficDone)
	if err != nil {
		return e.fail(ctx, err)
	}
	// The live lane ends on its own predeclared schedule, after the capture
	// window closed and before the final capture: never with the fault
	// schedule, whose end is fault timing (rule I).
	endLiveWith(finishLive)
	e.res.Window = window
	if e.sc.isCompound() {
		e.compoundReads(ctx, window)
	}

	bvWindow := brainview.Window{Start: window.Start, End: window.End}
	raw, err := r.Env.Collect(ctx, bvWindow)
	if err != nil {
		return e.fail(ctx, fmt.Errorf("collect: %w", err))
	}
	raw.Window = bvWindow
	view, err := brainview.Build(raw)
	if err != nil {
		return e.fail(ctx, fmt.Errorf("brainview: %w", err))
	}
	observations, err := encodeObservations(raw, view)
	if err != nil {
		return e.fail(ctx, err)
	}
	// DUAL-CADENCE CANDIDATE: the BRAIN_5S view of the same window, or
	// nothing; it never fails or changes the episode (dual_cadence.go).
	brain5s, brain5sRecord, brain5sStatus := brainPlane5s(r.Env, raw)
	observations.BrainMetrics5s = brain5sRecord
	e.res.BrainPlane5s = brain5sStatus
	// Required telemetry is checked before VALIDATING: an episode whose
	// required planes are missing, empty, partial or malformed is not a
	// dataset, whatever its fault outcomes, so it ends FAILED and nothing is
	// archived. The verdict rules and the sealed truth are untouched.
	if err := e.sc.Telemetry.Check(raw, view); err != nil {
		return e.fail(ctx, err)
	}

	if err := e.advance(episode.EpisodeValidating); err != nil {
		return e.fail(ctx, err)
	}
	verdict, err := e.ep.Validate()
	if err != nil {
		return e.fail(ctx, err)
	}
	outcome, err := evaluator.DeriveOutcome(sealedTruth, e.results())
	if err != nil {
		return e.fail(ctx, err)
	}
	if !reflect.DeepEqual(outcome.Verdict, verdict) {
		return e.fail(ctx, fmt.Errorf("evaluator outcome verdict %+v disagrees with the episode verdict %+v", outcome.Verdict, verdict))
	}
	if verdict.Validity == episode.Invalid {
		if err := e.advance(episode.EpisodeInvalid); err != nil {
			return e.fail(ctx, err)
		}

		return nil
	}

	if err := e.advance(episode.EpisodeArchiving); err != nil {
		return e.fail(ctx, err)
	}
	// Everything the archive holds is encodable before the episode is
	// declared ARCHIVED, so what remains is the store's own durability.
	if _, err := brainview.Marshal(view); err != nil {
		return e.fail(ctx, err)
	}
	if _, err := evaluator.MarshalOutcome(outcome); err != nil {
		return e.fail(ctx, err)
	}
	if err := e.advance(episode.EpisodeArchived); err != nil {
		return e.fail(ctx, err)
	}
	sealed, err := e.ep.Seal()
	if err != nil {
		return err
	}
	e.res.Sealed = sealed

	// Authoritative completion is the CP6 commit, not the in-memory state.
	archived, err := r.Store.Finalize(ctx, episodestore.Input{
		Sealed:       sealed,
		BrainView:    view,
		Truth:        sealedTruth,
		Outcome:      outcome,
		Observations: observations,
		BrainView5s:  brain5s,
	})
	if err != nil {
		return fmt.Errorf("%w: episode ARCHIVED but the archive is not finalized: %w", ErrRunner, err)
	}
	e.res.Archive = archived
	if brain5s != nil {
		// DUAL-CADENCE CANDIDATE: ARCHIVED, or why the store dropped it.
		e.res.BrainPlane5s = archived.BrainPlane5s
	}

	return nil
}

func driverErrors(s *episode.InterventionScheduler) error {
	var errs []error
	for id, err := range s.DriverErrors() {
		errs = append(errs, fmt.Errorf("fault %s: %w", id, err))
	}

	return errors.Join(errs...)
}

// collectReports copies each lifecycle into its report once every driver
// has returned.
func (e *episodeRun) collectReports() {
	for _, lc := range e.ep.Scheduler().Faults() {
		rep := e.reports[lc.ID()]
		rep.Lifecycle = lc.History()
		rep.Outcome = lc.Outcome()
	}
	for _, f := range e.plan.Faults {
		rep := e.reports[f.FaultID]
		e.res.Faults = append(e.res.Faults, *rep)
		fp := FaultPhases{
			FaultID: f.FaultID, AppliedAt: rep.AppliedAt, ClearedAt: rep.RemovedAt,
			Effect: rep.Effect, Recovery: rep.Recovery,
		}
		if rep.RecoveryAnchor != "" {
			fp.RecoveryAnchor, fp.RecoveryMode = rep.RecoveryAnchor, rep.RecoveryMode
			fp.RecoveryConfirmation = rep.anchoredConfirmation
		}
		if rep.RecoveryAnchor == RecoveryAnchorAfterRestoreTail {
			tail, _ := e.sc.recoveryTail()
			fp.RecoveryTailNS = int64(tail)
		}
		if e.sc.isCompound() {
			fp.DrainChecks = append([]DrainCheckRecord{}, rep.drainChecks...)
		}
		fp.RecoveryDeferral = rep.recoveryDeferral
		e.res.Phases.Faults = append(e.res.Phases.Faults, fp)
	}
}

// baseline is the adaptive BASELINE phase. The environment's warm interval
// is its minimum evidence; baseline admission (the scenario's telemetry
// policy and the world's observed workload, decided by the environment) is
// its stability criterion, which must hold for the policy's consecutive
// checks. A check the environment reports as not admitted is retried until
// the hard timeout, after which the baseline fails closed with the last
// admission error; any other error ends the run at once.
func (e *episodeRun) baseline(ctx context.Context) error {
	r, policy := e.r, e.r.phasePolicy()
	rec := &PhaseRecord{Phase: PhaseBaseline, Start: r.Clock.Now()}
	e.res.Phases.Baseline = rec
	// V2 targeted load: the deployed world must drive exactly the streams
	// the scenario records (none for every scenario without options).
	if err := checkWorldTargetedLoad(e.sc, r.Env); err != nil {
		rec.close(r.Clock.Now(), StopEvidenceIncomplete)

		return err
	}
	if err := r.Env.Warm(ctx, e.plan.Traffic); err != nil {
		rec.close(r.Clock.Now(), StopEvidenceIncomplete)

		return fmt.Errorf("warm: %w", err)
	}
	deadline := r.Clock.Now().Add(policy.BaselineTimeout)
	var lastErr error
	check := func(ctx context.Context, _ time.Time) (bool, bool, error) {
		err := r.Env.CaptureBaseline(ctx, e.sc.Telemetry)
		if err == nil {
			rec.Criterion = "ADMITTED"

			return true, false, nil
		}
		rec.Criterion = "NOT_ADMITTED"
		if ctx.Err() != nil || !errors.Is(err, ErrBaselineNotAdmitted) {
			return false, false, err
		}
		lastErr = err

		return false, false, nil
	}
	ok, err := awaitCriterion(ctx, r.Clock, rec, 0, policy.BaselinePoll, policy.BaselineConsecutive,
		deadline, check, StopMinimumEvidenceAndStable)
	if err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	if !ok {
		rec.StopReason = StopEvidenceIncomplete
		if lastErr == nil {
			lastErr = ErrBaselineTimeout
		}

		return fmt.Errorf("baseline: %w", lastErr)
	}
	// B5 (review m-4): with targeted load, the REALIZED front door the
	// environment measured across the admitted baseline plus the streams
	// stays within the ingress ceiling, before anything is injected.
	if err := checkRealizedExternalLoad(e.sc, r.Env); err != nil {
		rec.StopReason = StopEvidenceIncomplete

		return fmt.Errorf("baseline: %w", err)
	}
	// The pre-injection screen, on the admitted baseline, before the truth
	// is sealed and anything is injected (none declared: nothing). The
	// run-level gate, when set, is that screen for an unoptioned scenario
	// (Run refused the gate on any other).
	var sr *ScreenRecord
	if g := r.PreInjectionGate; g != nil {
		sr, err = g.screen(ctx, r.Screen, rec.Start, r.Clock.Now())
	} else {
		sr, err = screen(ctx, e.sc, r.Screen, rec.Start, r.Clock.Now())
	}
	e.res.Screen = sr
	if err != nil {
		return fmt.Errorf("pre-injection screen: %w", err)
	}

	return nil
}

// closeObservation ends OBSERVING. Two things close here and they are kept
// apart (F1-01):
//
//   - the SCIENTIFIC observation closes adaptively and is label-side only:
//     a control once its minimum stable healthy evidence has been observed,
//     a faulted episode as soon as every fault lifecycle is terminal (their
//     EFFECT and RECOVERY phases carry their own minimum evidence and
//     timeouts), never past the plan's hard maximum;
//   - the Brain-visible CAPTURE window never does: it is always the plan's
//     full ObservationWindow from the start of OBSERVING, one predeclared
//     length every scenario shares whatever its arm, so the BrainView's
//     duration, end and sample shape cannot reveal healthy vs faulted, the
//     fault timing or the recovery mode.
//
// The traffic driver holds the world open to the capture end (reading the
// Kubernetes snapshot inside it) while the real workload keeps flowing;
// nothing is padded, fabricated or duplicated.
func (e *episodeRun) closeObservation(
	ctx context.Context,
	window fault.ObservationWindow,
	trafficDone <-chan error,
) (fault.ObservationWindow, error) {
	r, policy := e.r, e.r.phasePolicy()
	rec := &PhaseRecord{Phase: PhaseObservation, Start: window.Start}
	e.res.Phases.Observation = rec
	reason, end := StopFaultPhasesComplete, r.Clock.Now()
	if len(e.plan.Faults) == 0 {
		reason, end = StopMinimumEvidenceAndStable, window.Start.Add(policy.HealthyMinObservation)
	}
	if !end.Before(window.End) {
		// The hard maximum was reached first.
		reason, end = StopPhaseTimeout, window.End
	}

	if err := <-trafficDone; err != nil {
		stop := StopEvidenceIncomplete
		if ctx.Err() != nil {
			stop = StopCancelled
		}
		rec.close(r.Clock.Now(), stop)

		return window, fmt.Errorf("traffic: %w", err)
	}
	rec.close(end, reason)
	rec.Criterion = string(reason)

	return window, nil
}

// results are the recorded CP1 outcomes with the applied/removed instants.
func (e *episodeRun) results() []evaluator.FaultResult {
	out := make([]evaluator.FaultResult, 0, len(e.res.Faults))
	for _, rep := range e.res.Faults {
		out = append(out, evaluator.FaultResult{
			FaultID:   rep.FaultID,
			Actuation: rep.Outcome.Actuation,
			Effect:    rep.Outcome.Effect,
			Recovery:  rep.Outcome.Recovery,
			AppliedAt: rep.AppliedAt,
			RemovedAt: rep.RemovedAt,
		})
	}

	return out
}

// drive is the FaultDriver of one fault. It runs on its own goroutine, so
// overlapping faults progress independently. The control-state journal is
// authoritative; the CP1 lifecycle mirrors it along frozen edges only.
//
//	offset:    Controller.Inject (Prepare, write-ahead PREPARED, Inject)
//	           then ObserveActuation
//	deadline:  ObserveEffect over [applied, min(deadline, cleared)), then RequestRecovery;
//	           the controller removes (CONTROLLER_RECONCILE) or awaits the
//	           target/lease expiry (TTL modes)
//	removal +  VerifyRecovery through the controller over [removed, now)
//	RecoveryObservation
func (e *episodeRun) drive(ctx context.Context, lc *episode.FaultLifecycle) error {
	var sched episode.FaultSchedule
	for _, f := range e.plan.Faults {
		if f.FaultID == lc.ID() {
			sched = f
		}
	}
	var choice FaultChoice
	for _, f := range e.sc.Faults {
		if f.FaultID == lc.ID() {
			choice = f
		}
	}
	rep := e.reports[lc.ID()]
	resolved, ok := e.admitted.Actuator(lc.ID())
	if !ok {
		return fmt.Errorf("fault %s was not admitted", lc.ID())
	}
	clock, ctl := e.r.Clock, e.ctl
	step := func(name, status string, ev *fault.Evidence) {
		rep.Steps = append(rep.Steps, Step{Name: name, Status: status, At: clock.Now(), Evidence: ev})
	}
	key := controlstate.Key{EpisodeID: e.plan.ID, FaultID: lc.ID()}
	applyAt := e.t0.Add(sched.Offset)
	deadline := applyAt.Add(sched.TTL)

	if err := clock.SleepUntil(ctx, applyAt); err != nil {
		return err
	}
	// Compound safety: a later mutation never starts while an earlier one
	// of this episode is not provably owned (still PREPARED, or landed
	// with an UNVERIFIABLE actuation). Nothing is injected; the earlier
	// fault stays with its own lifecycle owner, the controller.
	if earlier, ambiguous := e.earlierOwnershipAmbiguous(ctx, sched); ambiguous {
		step(actuator.StepPrepare, statusEarlierOwnershipAmbiguous+":"+earlier, nil)

		return lc.Advance(episode.FaultActuationFailed)
	}
	ph, err := e.r.Env.Resolver().Resolve(ctx, choice.Target.ProviderRef)
	if err != nil {
		step(actuator.StepPrepare, "TARGET_UNRESOLVED", nil)
		rep.ActuationError = "resolve target: " + err.Error()
		rep.Journal = controlstate.Record{}

		return lc.Advance(episode.FaultActuationFailed)
	}
	spec := fault.FaultSpec{
		EpisodeID:      key.EpisodeID,
		FaultID:        key.FaultID,
		IdempotencyKey: fault.IdempotencyKeyFor(key.EpisodeID, key.FaultID),
		Params:         choice.Params,
		Deadline:       deadline,
	}
	rec, injectErr := ctl.Inject(ctx, resolved, spec, ph)
	if injectErr != nil {
		rep.ActuationError = injectErr.Error()
	}
	if rec.EpisodeID == "" {
		// Nothing settled. With no journal record nothing was injected;
		// with one, a restartable controller owns it and the run fails.
		if _, err := e.r.Journal.Get(ctx, key); errors.Is(err, controlstate.ErrNotFound) {
			step(actuator.StepPrepare, "NOT_JOURNALED", nil)
			if aerr := lc.Advance(episode.FaultActuationFailed); aerr != nil {
				return errors.Join(injectErr, aerr)
			}

			return nil
		}

		return fmt.Errorf("inject did not settle: %w", injectErr)
	}
	step(actuator.StepPrepare, "JOURNALED", nil)
	step(actuator.StepInject, string(rec.Actuation), nil)
	if rec.Actuation == episode.ActuationApplied {
		rep.AppliedAt = clock.Now()
	}
	if err := e.mirror(lc, rep, rec); err != nil {
		return err
	}
	if rec.State == episode.FaultActuationFailed {
		return nil
	}

	h := fault.HandleFromRecord(rec)
	as, aev, err := resolved.Actuator().ObserveActuation(ctx, h)
	if err != nil {
		return fmt.Errorf("observe actuation: %w", err)
	}
	step(actuator.StepObserveActuation, string(as), &aev)

	start := applyAt
	if !rep.AppliedAt.IsZero() {
		start = rep.AppliedAt
	}
	policy := e.r.phasePolicy()
	effectRec := &PhaseRecord{Phase: PhaseEffect, Start: start}
	rep.Effect = effectRec
	// Adaptive EFFECT: the actuator's own effect criterion over the natural
	// workload window [applied, now), evaluated once minimum evidence has
	// elapsed and every poll after, closes the phase early. Its hard
	// timeout is the planned deadline, where the phase ends exactly as it
	// always did.
	var (
		established   bool
		earlyStatus   episode.EffectStatus
		earlyEvidence fault.Evidence
	)
	// Early closure must not break the scenario's own timing semantics: a
	// fault whose planned active interval overlaps another fault's (an
	// independent overlap, a causal chain) or whose scenario is a timing
	// edge (recovery beyond the window) keeps its planned interval, and for
	// it the predeclared criterion is the observation over that interval.
	// C14 DC-1 (FactoryCompoundVersion), the E3 F01-member variant
	// (IndependentF01MemberVersion) and the E4 causal chain
	// (CausalChainVersion) only: the last member, the self-clearing
	// F-POD-CRASH, keeps the C13 single-family adaptive EFFECT phase
	// (compoundAdaptiveMember, C13_ADAPTIVE_EFFECT_MEMBER_V1).
	adaptive := deadline.After(start) && e.sc.Edge == EdgeNone && (!overlapsAnother(sched, e.plan.Faults) || e.compoundAdaptiveMember(lc.ID()))
	if adaptive {
		check := func(ctx context.Context, now time.Time) (bool, bool, error) {
			w := fault.ObservationWindow{Start: start, End: now}
			if !now.Before(deadline) || w.Validate() != nil {
				return false, false, nil
			}
			es, ev, err := resolved.Actuator().ObserveEffect(ctx, h, w)
			if err != nil {
				return false, false, fmt.Errorf("observe effect: %w", err)
			}
			effectRec.Criterion = string(es)
			if targetReplaced(rec, ev) {
				// Leave it to the deadline path, which handles replacement.
				return false, true, nil
			}
			ok := es == episode.EffectObserved && naturalEvidence(ev, fault.EvidenceEffect, w)
			if ok {
				earlyStatus, earlyEvidence = es, ev
			}

			return ok, false, nil
		}
		established, err = awaitCriterion(ctx, clock, effectRec, policy.EffectMinEvidence, policy.EffectPoll,
			policy.EffectConsecutive, deadline, check, StopEffectEstablished)
		if err != nil {
			return err
		}
	}
	if established {
		step(actuator.StepObserveEffect, string(earlyStatus), &earlyEvidence)
		if err := lc.RecordEffect(earlyStatus); err != nil {
			return err
		}
		if e.sc.holdsToBackstop() {
			if err := e.holdToBackstop(ctx, resolved, h, rec, deadline, step); err != nil {
				return err
			}
		}

		return e.recover(ctx, lc, rep, key, resolved, h, step)
	}
	// A fault that keeps its planned interval (an overlapping compound member)
	// is read on the instance it was applied to while that instance holds it,
	// so an ODYS remediation that replaces the instance inside the interval
	// (a restart of the cause's service) leaves the effect read up to that
	// replacement instead of no read at all. The replacement ends the
	// interval's read at once: recovery (from the replacement, when the
	// journal attributes it to the remediation) is read from then, not from
	// the planned deadline.
	var orig *originalEffectRead
	replacedEarly := false
	if !adaptive {
		var err error
		if orig, replacedEarly, err = e.readEffectOnOriginal(ctx, resolved, h, rec, start, deadline); err != nil {
			effectRec.close(clock.Now(), StopCancelled)

			return err
		}
	}
	readEnd := deadline
	if replacedEarly {
		readEnd = clock.Now()
	} else if err := clock.SleepUntil(ctx, deadline); err != nil {
		effectRec.close(clock.Now(), StopCancelled)

		return err
	}
	// A self-clearing fault such as F1 can end before its scheduled TTL.
	// Read the target's own clearing instant before selecting the effect
	// window; otherwise healthy post-replacement traffic dilutes the fault.
	_, current, err := resolved.Actuator().ObserveActuation(ctx, h)
	if err != nil {
		return fmt.Errorf("observe actuation at effect deadline: %w", err)
	}
	effectEnd := readEnd
	effectReason := StopPhaseTimeout
	if !current.ClearedAt.IsZero() && !current.ClearedAt.After(readEnd) {
		if !current.ClearedAt.After(start) {
			return fmt.Errorf("fault %s cleared before its effect window opened", lc.ID())
		}
		effectEnd = current.ClearedAt
		effectReason = StopTargetCleared
	}
	effect := episode.EffectUnverifiable
	var eev *fault.Evidence
	if w := (fault.ObservationWindow{Start: start, End: effectEnd}); w.Validate() == nil {
		es, ev, err := resolved.Actuator().ObserveEffect(ctx, h, w)
		if err != nil {
			return fmt.Errorf("observe effect: %w", err)
		}
		effect, eev = es, &ev
		// Evidence from an instance other than the one the mutation landed
		// on describes a process that never held the fault. That is not an
		// absence of effect, it is an absence of evidence (DB5-010).
		if targetReplaced(rec, ev) && orig != nil {
			// The effect criterion was met on the original instance before it
			// was replaced: that read, over [applied, read), is the effect,
			// and recovery starts from the replacement.
			effectRec.Samples, effectRec.Consecutive = orig.samples, orig.consecutive
			effectRec.Criterion = string(orig.status)
			effectRec.close(orig.at, StopEffectEstablished)
			step(actuator.StepObserveEffect, string(orig.status), &orig.ev)
			if err := lc.RecordEffect(orig.status); err != nil {
				return err
			}

			return e.recover(ctx, lc, rep, key, resolved, h, step)
		}
		if targetReplaced(rec, ev) {
			effect = episode.EffectUnverifiable
			effectRec.Criterion = string(effect)
			effectRec.close(effectEnd, StopTargetReplaced)
			step(actuator.StepObserveEffect, statusTargetReplaced, eev)
			if err := lc.RecordEffect(effect); err != nil {
				return err
			}

			return e.finishReplacedTarget(ctx, lc, rep, key, step)
		}
	}
	// F1-03: where the adaptive effect criterion was the predeclared one and
	// it did not hold, the effect is not scientifically established. One
	// terminal observation may confirm a failure, never upgrade it: an
	// unstable sequence ending in a favourable read is UNVERIFIABLE.
	if adaptive && effect == episode.EffectObserved {
		effect = episode.EffectUnverifiable
	}
	effectRec.Criterion = string(effect)
	effectRec.close(effectEnd, effectReason)
	step(actuator.StepObserveEffect, string(effect), eev)
	if err := lc.RecordEffect(effect); err != nil {
		return err
	}

	return e.recover(ctx, lc, rep, key, resolved, h, step)
}

// originalEffectRead is the effect read on the instance a fault was applied
// to at which the adaptive effect criterion held there, when it was taken, and
// the samples and consecutive OBSERVED reads that established it.
type originalEffectRead struct {
	status      episode.EffectStatus
	ev          fault.Evidence
	at          time.Time
	samples     int
	consecutive int
}

// readEffectOnOriginal applies the adaptive effect criterion (EffectMinEvidence
// of natural workload, then EffectConsecutive consecutive natural OBSERVED
// reads EffectPoll apart) to the instance the fault was applied to, without
// ending the fault's planned interval, and keeps reading every EffectPoll
// until the deadline or the first read from another instance: the instance
// holding the fault was replaced, and nothing after that is evidence about it.
// It returns the read at which the criterion held (nil when it did not hold
// before the deadline or the replacement) and whether the instance was
// replaced before the deadline. A read that fails is a sample that does not
// meet the criterion. The phase record is left to the caller, which uses the
// read only when the instance was replaced.
func (e *episodeRun) readEffectOnOriginal(
	ctx context.Context,
	resolved fault.Resolved,
	h fault.FaultHandle,
	rec controlstate.Record,
	start, deadline time.Time,
) (*originalEffectRead, bool, error) {
	clock, policy := e.r.Clock, e.r.phasePolicy()
	first := start.Add(policy.EffectMinEvidence)
	if !first.Before(deadline) {
		return nil, false, nil
	}
	if err := clock.SleepUntil(ctx, first); err != nil {
		return nil, false, err
	}
	var established *originalEffectRead
	samples, consecutive := 0, 0
	for {
		at := clock.Now()
		w := fault.ObservationWindow{Start: start, End: at}
		if !at.Before(deadline) || w.Validate() != nil {
			return established, false, nil
		}
		es, ev, err := resolved.Actuator().ObserveEffect(ctx, h, w)
		if err == nil && targetReplaced(rec, ev) {
			return established, true, nil
		}
		if established == nil {
			samples++
			if err == nil && es == episode.EffectObserved && naturalEvidence(ev, fault.EvidenceEffect, w) {
				consecutive++
			} else {
				consecutive = 0
			}
			if consecutive >= policy.EffectConsecutive {
				established = &originalEffectRead{status: es, ev: ev, at: at, samples: samples, consecutive: consecutive}
			}
		}
		next := at.Add(policy.EffectPoll)
		if next.After(deadline) {
			next = deadline
		}
		if err := clock.SleepUntil(ctx, next); err != nil {
			return nil, false, err
		}
	}
}

// StepHoldToBackstop is the harness step of a FactoryFaultVersion fault held
// in place after its effect was established. Its status is
// HoldReachedBackstop, HoldTargetCleared or HoldTargetChanged.
const (
	StepHoldToBackstop  = "HOLD_TO_BACKSTOP"
	HoldReachedBackstop = "BACKSTOP"
	HoldTargetCleared   = "TARGET_CLEARED"
	HoldTargetChanged   = "TARGET_INSTANCE_CHANGED"
)

// holdsToBackstop reports whether adaptive early removal is off for s: a
// FactoryFaultVersion fault, once its effect is established, stays in place
// until its backstop deadline (FactoryFaultTTL) unless something else -- an
// ODYS remediation -- clears it or replaces the instance that holds it first.
// Every other scenario removes it once the effect is established.
func (s Scenario) holdsToBackstop() bool { return s.Version == FactoryFaultVersion }

// holdToBackstop keeps an established fault in place until its deadline,
// reading the target every EffectPoll: it returns early once the mutation is
// no longer present or the instance that holds it was replaced, so recovery
// starts from that change rather than from the backstop. A read that fails
// is not a change; the deadline still bounds the hold.
func (e *episodeRun) holdToBackstop(
	ctx context.Context,
	resolved fault.Resolved,
	h fault.FaultHandle,
	rec controlstate.Record,
	deadline time.Time,
	step func(name, status string, ev *fault.Evidence),
) error {
	clock, poll := e.r.Clock, e.r.phasePolicy().EffectPoll
	for {
		now := clock.Now()
		if !now.Before(deadline) {
			step(StepHoldToBackstop, HoldReachedBackstop, nil)

			return nil
		}
		next := now.Add(poll)
		if next.After(deadline) {
			next = deadline
		}
		if err := clock.SleepUntil(ctx, next); err != nil {
			return err
		}
		if !clock.Now().Before(deadline) {
			continue
		}
		status, ev, err := resolved.Actuator().ObserveActuation(ctx, h)
		if err != nil || status == episode.ActuationUnverifiable {
			continue
		}
		if targetReplaced(rec, ev) {
			step(StepHoldToBackstop, HoldTargetChanged, &ev)

			return nil
		}
		if status == episode.ActuationNotApplied {
			step(StepHoldToBackstop, HoldTargetCleared, &ev)

			return nil
		}
	}
}

// recover requests recovery and drives the fault to its terminal state.
// Adaptive RECOVERY: once the target is removed, the actuator's own
// recovery criterion over the natural window [removed, now) must hold for
// the policy's consecutive checks, after minimum evidence, before the
// controller is asked for its authoritative verification; the scenario's
// RecoveryObservation after removal is the hard timeout, after which the
// controller verifies anyway and its verdict (RECOVERY_NOT_OBSERVED,
// RECOVERY_FAILED...) stands. One clean sample never closes recovery.
func (e *episodeRun) recover(
	ctx context.Context,
	lc *episode.FaultLifecycle,
	rep *FaultReport,
	key controlstate.Key,
	resolved fault.Resolved,
	h fault.FaultHandle,
	step func(name, status string, ev *fault.Evidence),
) error {
	clock, ctl, policy := e.r.Clock, e.ctl, e.r.phasePolicy()
	rec, err := ctl.RequestRecovery(ctx, key)
	if err != nil {
		return fmt.Errorf("request recovery: %w", err)
	}
	rep.RecoveryRequestedAt = clock.Now()
	if err := e.mirror(lc, rep, rec); err != nil {
		return err
	}
	step(actuator.StepRecover, string(rec.RecoveryMode), nil)

	for !rec.State.Terminal() {
		if !rec.RecoveryDeadline.IsZero() && clock.Now().After(rec.RecoveryDeadline.Add(e.sc.Timing.RecoveryGrace)) {
			return fmt.Errorf("fault %s stuck in %s past its recovery deadline", lc.ID(), rec.State)
		}
		if rec.State == episode.FaultRemoved && rep.Recovery == nil {
			removed, anchor := recoveryStart(rep, rec)
			if tail, ok := e.sc.recoveryTail(); ok && anchor == "" && !removed.IsZero() {
				// V2 recovery_anchor: calls in flight across the removal
				// finish inside the tail and never enter the recovery read.
				removed, anchor = removed.Add(tail), RecoveryAnchorAfterRestoreTail
			}
			// E4 v11: the effect member's recovery read waits for the cause's
			// removal and then reads post-cause traffic only.
			postCause := true
			if e.defersToCause(lc.ID()) {
				var err error
				if removed, anchor, postCause, err = e.awaitCauseRemoval(ctx, lc.ID(), removed, anchor); err != nil {
					return err
				}
			}
			rep.RecoveryAnchor = anchor
			recoveryRec := &PhaseRecord{Phase: PhaseRecovery, Start: removed}
			if !rec.RemovedAt.IsZero() {
				recoveryRec.RecoveryEntryLagS = max(0, clock.Now().Sub(rec.RemovedAt).Seconds())
			}
			rep.Recovery = recoveryRec
			handle := fault.HandleFromRecord(rec)
			journal := rec
			check := func(ctx context.Context, now time.Time) (bool, bool, error) {
				w := fault.ObservationWindow{Start: removed, End: now}
				if w.Validate() != nil {
					return false, false, nil
				}
				outcome, ev, err := resolved.Actuator().VerifyRecovery(ctx, handle, w)
				if err != nil {
					// Not a verdict: the authoritative verification decides.
					return false, false, nil
				}
				recoveryRec.Criterion = string(outcome)
				if replaced(journal, ev) {
					return false, true, nil
				}

				met := outcome == episode.RecoveryRecovered && naturalEvidence(ev, fault.EvidenceRecovery, w)
				// C14 DC-1 O2: the namespace drain is never credited to one
				// member while the other is not yet removed (E4 v11: nor the
				// effect member's recovery).
				if met && (e.sc.isCompound() || e.defersToCause(lc.ID())) {
					if other, deferred := e.otherMemberNotRemoved(ctx, lc.ID()); deferred {
						rep.drainChecks = append(rep.drainChecks, DrainCheckRecord{At: now.UTC(), Deferred: true, OtherFault: other})
						recoveryRec.Criterion = CriterionDrainDeferred

						return false, false, nil
					}
				}
				if met && e.r.Drain != nil {
					base := e.res.Phases.Baseline
					drained := false
					if base != nil && !base.End.IsZero() {
						drained, err = e.r.Drain(ctx, base.Start, base.End, now)
					}
					if e.sc.isCompound() {
						rep.drainChecks = append(rep.drainChecks, DrainCheckRecord{At: now.UTC(), Drained: err == nil && drained, Error: err != nil})
					}
					if err != nil || !drained {
						recoveryRec.Criterion = CriterionBacklogNotDrained

						return false, false, nil
					}
				}

				return met, false, nil
			}
			hard := removed.Add(e.sc.Timing.RecoveryObservation)
			if e.sc.isCompound() || e.defersToCause(lc.ID()) {
				hard = e.compoundRecoveryTimeout(lc.ID(), removed)
			}
			if !postCause {
				// Fail closed: no post-cause read, nothing is established.
				// The reason is recorded on its own (RecoveryDeferral): the
				// phase criterion becomes the scientific outcome below.
				recoveryRec.Criterion = CriterionCauseNotRemoved
				rep.recoveryDeferral = CriterionCauseNotRemoved
				recoveryRec.close(clock.Now(), StopPhaseTimeout)
			} else if _, err := awaitCriterion(ctx, clock, recoveryRec, policy.RecoveryMinEvidence, policy.RecoveryPoll,
				policy.RecoveryConsecutive, hard, check,
				StopRecoveryEstablished); err != nil {
				return err
			}
		} else if err := clock.SleepUntil(ctx, clock.Now().Add(e.sc.Timing.PollInterval)); err != nil {
			return err
		}
		next, err := ctl.Reconcile(ctx, key)
		if next.EpisodeID == "" {
			if err == nil {
				err = errors.New("reconcile returned no record")
			}

			return fmt.Errorf("reconcile: %w", err)
		}
		if next.State == episode.FaultRecoveryVerified && next.Recovery == episode.RecoveryNotObserved {
			rep.anchoredConfirmation = e.confirmAnchoredRecovery(ctx, rep, resolved, next)
			rep.anchoredRecoveryConfirmed = rep.anchoredConfirmation != nil && rep.anchoredConfirmation.Confirmed
		}
		// A reconcile error before the recovery deadline is retried; the
		// controller bounds every recovery path by that deadline.
		rec = next
		if err := e.mirror(lc, rep, rec); err != nil {
			return err
		}
	}
	if rep.Recovery != nil {
		rep.Recovery.Criterion = string(scientificRecovery(rep, rec))
	}
	step(actuator.StepVerifyRecovery, string(rec.Recovery), nil)

	return nil
}

// recoveryStart is where the RECOVERY phase of a REMOVED fault starts. It is
// the journal's removal instant (the target's own clearing instant), except
// for a self-clearing CONTROLLER_RECONCILE fault whose workload controller
// cleared it while its EFFECT phase was still collecting the minimum natural
// evidence and that phase then established the effect (DEF-033): there the
// EFFECT phase is the observed impact window, so RECOVERY starts where it
// ended and the two never overlap. Recovery then gets its full
// RecoveryObservation after that instant. The removal instant itself is
// unchanged and stays the fault's ground-truth clearance (ClearedAt).
// Every other fault (TTL modes, a controller removal after the effect, an
// effect that was not established) keeps the removal instant.
func recoveryStart(rep *FaultReport, rec controlstate.Record) (time.Time, string) {
	removed := rec.RemovedAt
	eff := rep.Effect
	if rep.RecoveryMode == fault.ControllerReconcile && rec.RecoveryMode == fault.ControllerReconcile &&
		eff != nil && eff.StopReason == StopEffectEstablished &&
		!removed.IsZero() && removed.Before(eff.End) {
		return eff.End, RecoveryAnchorEffectEnd
	}

	return removed, ""
}

// confirmAnchoredRecovery re-reads an EFFECT_END-anchored recovery once the
// controller has verified it RECOVERY_NOT_OBSERVED over [removed, now). The
// read covers [recovery start, now), so it spans every instant of the
// controller's window after the EFFECT phase. It confirms only a RECOVERED
// report on natural evidence of exactly that window from the instance the
// fault was applied to, after an adaptive criterion that already held.
//
// C13: the read is returned as a record (nil when none was taken), so the
// manifest carries the evidence the scientific upgrade rests on, with the
// target's clearing instant and an attribution read over [journal removal,
// recovery start). The decision is unchanged: Confirmed is exactly the C12
// boolean, and the attribution read decides nothing.
func (e *episodeRun) confirmAnchoredRecovery(ctx context.Context, rep *FaultReport, resolved fault.Resolved, rec controlstate.Record) *RecoveryConfirmation {
	r := rep.Recovery
	// review MAJOR-1: an AFTER_RESTORE_TAIL recovery is confirmed the same
	// way: the controller verifies [removed, now), which includes the tail
	// (calls in flight across the removal, stamped at completion); the
	// label is decided over the anchored window [removed + tail, now) the
	// manifest records, and the attribution read is the tail itself.
	if !anchoredRecovery(rep.RecoveryAnchor) || r == nil || r.StopReason != StopRecoveryEstablished {
		return nil
	}
	handle := fault.HandleFromRecord(rec)
	read := func(w fault.ObservationWindow) (ConfirmationRead, episode.RecoveryOutcome, fault.Evidence) {
		c := ConfirmationRead{WindowStart: w.Start.UTC(), WindowEnd: w.End.UTC()}
		if w.Validate() != nil {
			c.Reason = ConfirmationInvalidWindow
			return c, "", fault.Evidence{}
		}
		outcome, ev, err := resolved.Actuator().VerifyRecovery(ctx, handle, w)
		if err != nil {
			c.Reason = ConfirmationVerifyError
			return c, "", fault.Evidence{}
		}
		c.Outcome = string(outcome)
		c.NaturalEvidence = naturalEvidence(ev, fault.EvidenceRecovery, w)
		c.TargetReplaced = replaced(rec, ev)
		for _, o := range ev.Observations {
			if c.Observations == nil {
				c.Observations = map[string]int64{}
			}
			c.Observations[o.Signal] = o.Value
		}
		return c, outcome, ev
	}
	conf, outcome, ev := read(fault.ObservationWindow{Start: r.Start, End: e.r.Clock.Now()})
	c := &RecoveryConfirmation{ConfirmationRead: conf, AfterVerdictAt: rec.LastProgressAt.UTC()}
	if conf.Reason != "" {
		return c
	}
	if !ev.ClearedAt.IsZero() {
		c.TargetClearedAt = ev.ClearedAt.UTC()
	}
	c.Confirmed = !conf.TargetReplaced && outcome == episode.RecoveryRecovered && conf.NaturalEvidence
	attr, _, _ := read(fault.ObservationWindow{Start: rec.RemovedAt, End: r.Start})
	c.Attribution = &attr
	if rep.RecoveryAnchor == RecoveryAnchorAfterRestoreTail {
		// N-1 / delta-2 R-1 / delta-3 N-5: the tail is excluded only when its
		// failures are clearly explained by calls in flight at the removal
		// (TailVerdictFor: a fixed, conservative counting rule over the whole
		// fault-active period's rate). Anything the counts cannot separate
		// from a target still broken through the tail is NOT_OBSERVED.
		//
		// Residual (accepted, documented): failures that are both few enough
		// to reject "broken through the tail" and within the in-flight bound
		// are labelled in-flight; with completion-stamped evidence nothing
		// finer is possible.
		tail := r.Start.Sub(rec.RemovedAt)
		pre, _, _ := read(fault.ObservationWindow{Start: rep.AppliedAt, End: rec.RemovedAt})
		c.PreRemoval = &pre
		affected := tailAffected(attr)
		d := TailVerdictFor(pre.Observations["exercised_ops"], tailAffected(pre), rec.RemovedAt.Sub(rep.AppliedAt), tail, e.sc.maxInflight(),
			attr.Observations["exercised_ops"], affected)
		if attr.Reason != "" || pre.Reason != "" {
			d.Verdict = TailReadFailed
		}
		c.TailAffected, c.InflightBound, c.TailDecision = &affected, &d.InflightBound, &d
		if d.Verdict != TailInFlightOnly {
			c.Confirmed = false
		}
	}

	return c
}

// confirmationSignals are the recovery evidence observations that are not
// affected-call counts.
var confirmationSignals = map[string]bool{"exercised_ops": true, "mutation_present": true, "target_reachable": true, "mutation_applied": true}

// tailAffected is the attribution read's affected-call count: every count
// observation other than exercised_ops and the boolean signals.
func tailAffected(a ConfirmationRead) int64 {
	var n int64
	for k, v := range a.Observations {
		if !confirmationSignals[k] {
			n += v
		}
	}

	return n
}

// Tail verdicts (delta-3 N-5).
const (
	TailInFlightOnly = "IN_FLIGHT_ONLY"
	TailNotSeparable = "NOT_SEPARABLE"
	TailPreCountLow  = "PRE_COUNT_LOW"
	TailAboveBound   = "ABOVE_IN_FLIGHT_BOUND"
	TailReadFailed   = "READ_FAILED"
	// TailAlpha is the one-sided level of both the rate's lower bound and
	// the "broken through the tail" rejection.
	TailAlpha = 0.05
	// TailMinPreCount is the least pre-removal exercised count the rate
	// estimate needs; below it the tail is NOT_OBSERVED.
	TailMinPreCount = 20
)

// TailDecision is the recorded tail-label decision.
type TailDecision struct {
	PreCount      int64   `json:"pre_count"`
	PreFailures   int64   `json:"pre_failures"`
	PreWindowNS   int64   `json:"pre_window_ns"`
	FailureLowerP float64 `json:"failure_lower_p"`
	TailExercised int64   `json:"tail_exercised"`
	BrokenCDF     float64 `json:"broken_cdf"`
	RateLowerPerS float64 `json:"rate_lower_per_s"`
	InflightBound int64   `json:"inflight_bound"`
	Alpha         float64 `json:"alpha"`
	MinPreCount   int64   `json:"min_pre_count"`
	Verdict       string  `json:"verdict"`
}

// TailVerdictFor is the fixed tail-label rule (delta-3 N-5, delta-4 N5-a),
// conservative by construction and free of any arrival-rate assumption for
// the broken hypothesis:
//
//  1. Over the fault-active window the target exercised nPre calls, fPre of
//     them affected; fewer than TailMinPreCount: PRE_COUNT_LOW.
//  2. pLo = the one-sided (1 - TailAlpha) Wilson lower bound of the
//     fault's failure fraction fPre / nPre (0: NOT_SEPARABLE). "Still
//     broken through the tail" means the tail's calls fail at >= pLo.
//  3. The tail exercised nTail calls, k of them affected. Broken is rejected
//     only on enough successes: P(Binomial(nTail, pLo) <= k) <= TailAlpha
//     (nTail 0: NOT_SEPARABLE). The tail's own counts are used, so a lower
//     post-removal arrival rate cannot make a broken tail look healthy.
//  4. k must also be within the in-flight bound ceil(rateLo x maxInflight),
//     rateLo the Poisson lower bound of nPre / preWindow; otherwise
//     ABOVE_IN_FLIGHT_BOUND.
//
// Only IN_FLIGHT_ONLY lets the tail be excluded. The false-RECOVERED rate for
// a target still failing at >= pLo is at most TailAlpha, at any tail rate.
func TailVerdictFor(nPre, fPre int64, preWindow, tail, maxInflight time.Duration, nTail, k int64) TailDecision {
	d := TailDecision{PreCount: nPre, PreFailures: fPre, PreWindowNS: int64(preWindow), TailExercised: nTail, Alpha: TailAlpha,
		MinPreCount: TailMinPreCount, BrokenCDF: 1}
	if preWindow <= 0 || tail <= 0 || maxInflight <= 0 || fPre < 0 || fPre > nPre || k < 0 || k > nTail {
		d.Verdict = TailReadFailed

		return d
	}
	d.RateLowerPerS = poissonLower(nPre, TailAlpha) / preWindow.Seconds()
	d.InflightBound = int64(math.Ceil(d.RateLowerPerS * maxInflight.Seconds()))
	if nPre < TailMinPreCount {
		d.Verdict = TailPreCountLow

		return d
	}
	d.FailureLowerP = wilsonLower(fPre, nPre, TailAlpha)
	if d.FailureLowerP <= 0 || nTail == 0 {
		d.Verdict = TailNotSeparable

		return d
	}
	d.BrokenCDF = binomialCDF(k, nTail, d.FailureLowerP)
	switch {
	case d.BrokenCDF > TailAlpha:
		d.Verdict = TailNotSeparable
	case k > d.InflightBound:
		d.Verdict = TailAboveBound
	default:
		d.Verdict = TailInFlightOnly
	}

	return d
}

// zOneSided is the standard normal (1 - TailAlpha) quantile.
const zOneSided = 1.6448536269514722

// wilsonLower is the one-sided Wilson score lower bound of x / n (closed
// form; alpha fixed at TailAlpha).
func wilsonLower(x, n int64, _ float64) float64 {
	if n <= 0 || x <= 0 {
		return 0
	}
	p, nn, z := float64(x)/float64(n), float64(n), zOneSided
	lo := (p + z*z/(2*nn) - z*math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn))) / (1 + z*z/nn)

	return math.Max(0, lo)
}

// binomialCDF is P(X <= k) for X ~ Binomial(n, p), summed in log space.
func binomialCDF(k, n int64, p float64) float64 {
	switch {
	case k < 0:
		return 0
	case k >= n || p <= 0:
		return 1
	case p >= 1:
		return 0
	}
	lgN, _ := math.Lgamma(float64(n) + 1)
	var c float64
	for i := int64(0); i <= k; i++ {
		lgI, _ := math.Lgamma(float64(i) + 1)
		lgR, _ := math.Lgamma(float64(n-i) + 1)
		c += math.Exp(lgN - lgI - lgR + float64(i)*math.Log(p) + float64(n-i)*math.Log1p(-p))
	}

	return math.Min(1, c)
}

// poissonCDF is P(X <= k) for X ~ Poisson(mu), summed in log space.
func poissonCDF(k int64, mu float64) float64 {
	if k < 0 {
		return 0
	}
	if mu <= 0 {
		return 1
	}
	var p float64
	for i := int64(0); i <= k; i++ {
		lg, _ := math.Lgamma(float64(i) + 1)
		p += math.Exp(float64(i)*math.Log(mu) - mu - lg)
	}

	return math.Min(1, p)
}

// poissonLower is the one-sided (1 - TailAlpha) lower confidence bound of a
// Poisson mean from n observed events, chi2_{alpha}(2n) / 2, in closed form
// (Wilson-Hilferty; delta-4 N5-b).
func poissonLower(n int64, _ float64) float64 {
	if n <= 0 {
		return 0
	}
	nu := 2 * float64(n)
	q := 1 - 2/(9*nu) - zOneSided*math.Sqrt(2/(9*nu))

	return math.Max(0, nu*q*q*q/2)
}

// scientificRecovery is the recovery outcome the episode records. The
// controller's authoritative Reconcile verdict is OPERATIONAL: it decides
// removal and cleanup, and the journal keeps it. It becomes the SCIENTIFIC
// outcome only when the predeclared adaptive recovery criterion itself held
// (RECOVERY_ESTABLISHED); a recovery phase that timed out, stopped or never
// ran cannot be upgraded to RECOVERED by one successful reconcile, it is
// RECOVERY_NOT_OBSERVED (F1-03). Unfavourable verdicts pass through.
//
// One bounded exception (DEF-033): for a RECOVERY phase anchored at the end
// of the EFFECT phase, the controller verifies over [removed, now), which
// starts inside the EFFECT phase and so counts the fault's own impact
// (callers still failing behind a replacement the control plane already
// reports Ready) against its recovery. When the predeclared adaptive
// criterion held over the non-overlapping RECOVERY phase -- mutation
// absent, natural traffic exercised, nothing affected, for the policy's
// consecutive checks -- and one read over [recovery start, now) taken after
// the verdict still holds (confirmAnchoredRecovery), the only evidence the
// controller's RECOVERY_NOT_OBSERVED can rest on lies inside the EFFECT
// phase, so the scientific outcome is RECOVERED. RECOVERY_FAILED,
// UNVERIFIABLE and every other unfavourable verdict still pass through, and
// an unestablished criterion is still RECOVERY_NOT_OBSERVED.
// anchoredRecovery: a RECOVERY phase that does not start at the journal
// removal (EFFECT_END, AFTER_RESTORE_TAIL, E4 v11 AFTER_CAUSE_REMOVAL); the
// controller's [removed, now) verdict is then confirmed over [start, now).
func anchoredRecovery(anchor string) bool {
	return anchor == RecoveryAnchorEffectEnd || anchor == RecoveryAnchorAfterRestoreTail || anchor == RecoveryAnchorAfterCauseRemoval
}

func scientificRecovery(rep *FaultReport, rec controlstate.Record) episode.RecoveryOutcome {
	established := rep.Recovery != nil && rep.Recovery.StopReason == StopRecoveryEstablished
	anchored := anchoredRecovery(rep.RecoveryAnchor)
	if anchored && established && rec.Recovery == episode.RecoveryNotObserved &&
		rep.anchoredRecoveryConfirmed {
		return episode.RecoveryRecovered
	}
	if rec.Recovery == episode.RecoveryRecovered &&
		(rep.Recovery == nil || rep.Recovery.StopReason != StopRecoveryEstablished) {
		return episode.RecoveryNotObserved
	}

	return rec.Recovery
}

// statusEarlierOwnershipAmbiguous is the step status of a compound fault
// refused because an earlier fault's ownership is not established.
const statusEarlierOwnershipAmbiguous = "EARLIER_OWNERSHIP_AMBIGUOUS"

// earlierOwnershipAmbiguous reads the authoritative journal for every fault
// scheduled before f in this episode. A record that is still PREPARED (the
// mutation may or may not have landed) or whose actuation is UNVERIFIABLE
// is ambiguous ownership. A fault with no record never mutated anything.
func (e *episodeRun) earlierOwnershipAmbiguous(ctx context.Context, f episode.FaultSchedule) (string, bool) {
	for _, g := range e.plan.Faults {
		if g.FaultID == f.FaultID || g.Offset >= f.Offset {
			continue
		}
		rec, err := e.r.Journal.Get(ctx, controlstate.Key{EpisodeID: e.plan.ID, FaultID: g.FaultID})
		if errors.Is(err, controlstate.ErrNotFound) {
			continue
		}
		if err != nil || rec.State == episode.FaultPrepared || rec.Actuation == episode.ActuationUnverifiable {
			return g.FaultID, true
		}
	}

	return "", false
}

// overlapsAnother reports whether f's planned active interval overlaps any
// other planned fault's.
func overlapsAnother(f episode.FaultSchedule, all []episode.FaultSchedule) bool {
	for _, g := range all {
		if g.FaultID == f.FaultID {
			continue
		}
		if g.Offset < f.Offset+f.TTL && f.Offset < g.Offset+g.TTL {
			return true
		}
	}

	return false
}

// replaced reports whether recovery evidence came from another instance
// than the journal's target, other than the replacement an ODYS remediation
// made (REPLACED_BY_REMEDIATION: recovery is then read on the replacement).
func replaced(rec controlstate.Record, ev fault.Evidence) bool {
	return rec.ReplacedByRemediation == nil &&
		rec.TargetIdentity != "" && ev.TargetIdentity != "" && ev.TargetIdentity != rec.TargetIdentity
}

// remediationAttributor is the controller's view of Runner.Remediations for
// this episode: a journal record of one of the scenario's faults is matched
// against the audit by the target the environment's resolver names for its
// provider ref. Nil (no attribution at all) without an audit or without a
// RemediationTargeter resolver.
func (e *episodeRun) remediationAttributor() fault.RemediationAttributor {
	audit := e.r.Remediations
	if audit == nil {
		return nil
	}
	targeter, ok := e.r.Env.Resolver().(RemediationTargeter)
	if !ok {
		return nil
	}
	refs := map[string]provider.Ref{}
	for _, f := range e.sc.Faults {
		refs[f.FaultID] = f.Target.ProviderRef
	}

	return func(rec controlstate.Record, at time.Time) (controlstate.Remediation, bool) {
		ref, ok := refs[rec.FaultID]
		if !ok || ref != rec.ProviderRef {
			return controlstate.Remediation{}, false
		}
		t, ok := targeter.RemediationTarget(ref)
		if !ok {
			return controlstate.Remediation{}, false
		}

		return audit.Attribute(t, at)
	}
}

// statusTargetReplaced is the step status of evidence that came from a
// target instance other than the one the fault was applied to.
const statusTargetReplaced = "TARGET_REPLACED"

// targetReplaced reports whether this evidence came from a different target
// instance than the mutation was applied to. A target that reports no
// identity (its mutation outlives any one instance) is never replaced in
// this sense.
func targetReplaced(rec controlstate.Record, ev fault.Evidence) bool {
	if !rec.TargetIdentityKnown && rec.TargetIdentity == "" && rec.Actuation == episode.ActuationUnverifiable {
		return ev.TargetIdentity != ""
	}

	return rec.TargetIdentity != "" && ev.TargetIdentity != "" &&
		ev.TargetIdentity != rec.TargetIdentity
}

// finishReplacedTarget takes a fault whose target instance was replaced
// under it to its terminal state. The controller reconciles the record,
// which reaches RECOVERY_FAILED/UNVERIFIABLE for the same reason, and the
// lifecycle mirrors it: the episode is then INVALID rather than carrying a
// recovery nobody could have observed.
func (e *episodeRun) finishReplacedTarget(
	ctx context.Context,
	lc *episode.FaultLifecycle,
	rep *FaultReport,
	key controlstate.Key,
	step func(name, status string, ev *fault.Evidence),
) error {
	rec, err := e.ctl.RequestRecovery(ctx, key)
	if err != nil {
		return fmt.Errorf("request recovery: %w", err)
	}
	if err := e.mirror(lc, rep, rec); err != nil {
		return err
	}
	step(actuator.StepRecover, string(rec.RecoveryMode), nil)

	for !rec.State.Terminal() {
		next, err := e.ctl.Reconcile(ctx, key)
		if next.EpisodeID == "" {
			if err == nil {
				err = errors.New("reconcile returned no record")
			}

			return fmt.Errorf("reconcile: %w", err)
		}
		rec = next
		if err := e.mirror(lc, rep, rec); err != nil {
			return err
		}
		if rec.State.Terminal() {
			break
		}
		if err := e.r.Clock.SleepUntil(ctx, e.r.Clock.Now().Add(e.sc.Timing.PollInterval)); err != nil {
			return err
		}
		if e.r.Clock.Now().After(rec.RecoveryDeadline.Add(e.sc.Timing.RecoveryGrace)) {
			return fmt.Errorf("fault %s stuck in %s after its target was replaced", lc.ID(), rec.State)
		}
	}
	step(actuator.StepVerifyRecovery, string(rec.Recovery), nil)

	return nil
}

// mirror advances the CP1 lifecycle along the frozen per-fault path until it
// matches the journal record. The lifecycle never runs ahead of the journal.
func (e *episodeRun) mirror(lc *episode.FaultLifecycle, rep *FaultReport, rec controlstate.Record) error {
	rep.Journal = rec
	if !rec.RemovedAt.IsZero() {
		rep.RemovedAt = rec.RemovedAt
	}
	for lc.State() != rec.State {
		next, ok := mirrorStep(lc.State(), rec.State)
		if !ok {
			return fmt.Errorf("lifecycle %s cannot follow journal %s", lc.State(), rec.State)
		}
		if next == episode.FaultRecoveryVerified {
			if err := lc.RecordRecovery(scientificRecovery(rep, rec)); err != nil {
				return err
			}
		}
		if err := lc.Advance(next); err != nil {
			return err
		}
		if next == episode.FaultActive {
			if err := lc.RecordActuation(rec.Actuation); err != nil {
				return err
			}
		}
	}

	return nil
}

// mirrorStep is the next frozen edge from one lifecycle state toward the
// journal's state.
func mirrorStep(from, to episode.FaultState) (episode.FaultState, bool) {
	switch from {
	case episode.FaultPlanned:
		return episode.FaultPrepared, true
	case episode.FaultPrepared:
		if to == episode.FaultActuationFailed {
			return episode.FaultActuationFailed, true
		}

		return episode.FaultActive, true
	case episode.FaultActive:
		return episode.FaultRecoveryRequested, true
	case episode.FaultRecoveryRequested:
		if to == episode.FaultRecoveryFailed {
			return episode.FaultRecoveryFailed, true
		}

		return episode.FaultRemoved, true
	case episode.FaultRemoved:
		if to == episode.FaultRecoveryFailed {
			return episode.FaultRecoveryFailed, true
		}

		return episode.FaultRecoveryVerified, true
	default:
		return "", false
	}
}
