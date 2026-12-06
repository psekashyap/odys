package episodeharness

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/drainprobe"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// V2 experiment-contract scenario options (WP1, prospective; nothing in the
// reviewed V1/V2 releases selects them).
//
// A V1 scenario's timing is fixed: the 12-minute window, E2 +3m/TTL 4m (TTL
// 240 s for the v5 overlay), E3 [2m,6m)+[4m,8m), E4 [2m,8m)+[4m,7m), a 1-minute
// recovery observation and a 3-minute grace, and the onset rule of onset.go.
// A V2 experiment contract derives its timing from the world it selected
// (and may add targeted per-member load). ExperimentOptions carry exactly
// that, explicitly, as a scenario version of its own (ExperimentVersion):
// the options are part of the canonical scenario, so its digest and plan ID
// name them, and build re-derives the plan window, the schedule and the
// harness timing from them on every rebuild. Absent options -- every
// existing scenario -- add nothing to the canonical bytes.

// ExperimentVersion is the scenario version of an E1/E2/E3/E4 scenario under
// explicit V2 experiment options.
const ExperimentVersion = 8

// ExperimentOptionsSchema versions the options: v1 is timing (+ targeted
// load) under DefaultPhasePolicy; v2 (ExperimentOptionsSchemaV2) adds the
// explicit, required PhasePolicy. Both are accepted; each schema has exactly
// one shape (a v1 file with a phase_policy is refused, a v2 file without one
// is refused).
const (
	ExperimentOptionsSchema   = "arena.episodeharness.experiment-options.v1"
	ExperimentOptionsSchemaV2 = "arena.episodeharness.experiment-options.v2"
)

// Experiment timing bounds (all fail closed).
const (
	// MaxExperimentWindow is the E2 bound on the observation window.
	MaxExperimentWindow = 3599 * time.Second
	// MinExperimentBaseline is the smallest in-window baseline before the
	// first onset (MinBaselineBeforeOnset).
	MinExperimentBaseline = MinBaselineBeforeOnset
	// MinOnsetAfterBaseline is how far beyond the baseline every declared
	// onset must lie.
	MinOnsetAfterBaseline = 60 * time.Second
)

// The class-S episode wall clock (V2-SC-1 r3 section 0 (S),
// safety_policy.py wallclock.episode_max_s = 3599 s, the driver's episode
// step timeout) bounds the WHOLE arena-gate run, not only the observation
// window (release review r1 m-3). A v8 scenario is admitted only when its
// declared upper bound -- deploy + warm + baseline timeout + observation
// span + teardown + finalization -- fits it. Each overhead is a declared
// upper bound of the executor's own budget, pinned by a test against its
// source (cmd/arena-gate experiment_context_test.go): refused, never clamped.
const (
	// MaxExperimentWallClock is the class-S episode step bound.
	MaxExperimentWallClock = 3599 * time.Second
	// ExperimentDeployOverhead: materialize + apply + the 4-minute semantic
	// readiness budget (liveworld readiness.Options.Timeout) + 60 s margin.
	ExperimentDeployOverhead = 300 * time.Second
	// ExperimentWarmOverhead: liveenv.DefaultWarm (the production
	// environment's warm interval).
	ExperimentWarmOverhead = 120 * time.Second
	// ExperimentTeardownOverhead: arena-gate's detached cleanupTimeout.
	ExperimentTeardownOverhead = 300 * time.Second
	// ExperimentFinalizeOverhead: archive finalization, dataset admission
	// and the report, after the window (declared margin).
	ExperimentFinalizeOverhead = 60 * time.Second
)

// ExperimentBudget is a v8 scenario's declared wall-clock upper bound.
type ExperimentBudget struct {
	// Baseline is the baseline phase's hard bound (timeout + one poll).
	Baseline time.Duration
	// Span is OBSERVING to its close: the capture window, or the latest
	// fault's onset + jitter + TTL + recovery grace + recovery observation
	// when that is later.
	Span time.Duration
	// InRunContext is everything arena-gate runs on its run context:
	// deploy + warm + baseline + span.
	InRunContext time.Duration
	// Total adds the detached teardown and the finalization.
	Total time.Duration
}

// experimentBudget is the declared upper bound of the timing under policy.
func experimentBudget(t ExperimentTiming, p PhasePolicy, tailS int) ExperimentBudget {
	b := ExperimentBudget{Baseline: p.BaselineTimeout + p.BaselinePoll, Span: secs(t.ObservationWindowS)}
	for _, f := range t.Faults {
		if end := secs(f.OnsetS + t.OnsetJitterS + f.TTLS + t.RecoveryGraceS + tailS + t.RecoveryObservationS); end > b.Span {
			b.Span = end
		}
	}
	b.InRunContext = ExperimentDeployOverhead + ExperimentWarmOverhead + b.Baseline + b.Span
	b.Total = b.InRunContext + ExperimentTeardownOverhead + ExperimentFinalizeOverhead

	return b
}

// ExperimentBudget is the scenario's declared wall-clock bound (ok false
// outside ExperimentVersion).
func (s Scenario) ExperimentBudget() (ExperimentBudget, bool) {
	if s.Experiment == nil || s.Experiment.Timing == nil {
		return ExperimentBudget{}, false
	}
	p, _ := s.ExperimentPhasePolicy()

	return experimentBudget(*s.Experiment.Timing, p, s.Experiment.tailS()), true
}

// ExperimentOptions are a V2 experiment contract's scenario options. Timing
// is required; TargetedLoad is optional.
type ExperimentOptions struct {
	Schema string            `json:"schema"`
	Timing *ExperimentTiming `json:"timing"`
	// TargetedLoad records the targeted per-member load the episode's world
	// drives (worldgen.WorldOverrides.TargetedLoad, traffic.json
	// targeted_streams) in addition to the front door. The runner refuses an
	// episode whose world drives other targeted streams than these.
	TargetedLoad []worldgen.TargetedStream `json:"targeted_load,omitempty"`
	// PhasePolicy is the explicit adaptive-phase contract (schema v2 only,
	// required there). The runner must run exactly it (Runner.Phases).
	PhasePolicy *ExperimentPhasePolicy `json:"phase_policy,omitempty"`
	// DrainPolicy is the contract-derived drain criterion of every fault's
	// recovery (drainprobe.Policy; schema v2 only, optional: absent is
	// drainprobe.DefaultPolicy, exactly as before).
	DrainPolicy *ExperimentDrainPolicy `json:"drain_policy,omitempty"`
	// PreInjectionScreen is the amplification safety screen run between
	// the admitted baseline and the first injection (schema v2 only,
	// optional: absent is no screen, exactly as before).
	PreInjectionScreen *ExperimentScreen `json:"pre_injection_screen,omitempty"`
	// RecoveryAnchor moves every fault's RECOVERY phase start to removal +
	// TailS (schema v2 only, optional: absent keeps the removal / effect-end
	// anchor, exactly as before).
	RecoveryAnchor *ExperimentRecoveryAnchor `json:"recovery_anchor,omitempty"`
	// ScrapeIntervalS is the plan's scrape interval (schema v2 only,
	// optional): a faulted scenario's onset jitter must be at least one
	// scrape cycle, so the onset is uniform over the scrape phase (C-F01).
	ScrapeIntervalS float64 `json:"scrape_interval_s,omitempty"`
}

// MaxScrapeIntervalS bounds a declared scrape interval.
const MaxScrapeIntervalS = 60

// RecoveryAnchorEnabled is the lead's anchor gate (delta-3 N-5, delta-4
// G-1): until the tail-label rule is re-reviewed NO BLOCKER, a scenario may
// not carry a recovery_anchor, whatever produced its options file. It is
// pinned to executor_config.RECOVERY_ANCHOR_ENABLED by test.
const RecoveryAnchorEnabled = false

// RecoveryAnchorDisabled is the gate's refusal reason.
const RecoveryAnchorDisabled = "recovery_anchor disabled pending N-5"

// recoveryAnchorTestOverride lets this package's own tests exercise the
// anchor implementation while the gate is closed (export_test.go only).
var recoveryAnchorTestOverride bool

// Recovery anchors an options file may declare.
const (
	RecoveryAnchorModeAfterRestoreTail = "after_restore_tail"
	// RecoveryAnchorModeCallsAfterRemoval is refused: every request and
	// latency metric is stamped at completion, so the evidence cannot
	// select calls by their start instant.
	RecoveryAnchorModeCallsAfterRemoval = "calls_started_after_removal"
	MaxRecoveryTailS                    = 300
	// RecoveryAnchorAfterRestoreTail is the recorded anchor
	// (FaultPhases.RecoveryAnchor).
	RecoveryAnchorAfterRestoreTail = "AFTER_RESTORE_TAIL"
)

// ExperimentRecoveryAnchor is the sealed recovery-window anchor.
type ExperimentRecoveryAnchor struct {
	Mode  string `json:"mode"`
	TailS int    `json:"tail_s"`
	// MaxInflightS is the world-derived maximum in-flight duration of one
	// call across the removal (delta review N-1; executor_config computes it
	// from the I1 world profile: the deepest synchronous path's
	// timeout x (retries + 1) + backoff, plus datastore lock timeouts and
	// queue handler time on the path), with its provenance. TailS may not
	// exceed it, and a confirmation upgrade needs the tail's affected count
	// within rate x MaxInflightS.
	MaxInflightS          float64 `json:"max_inflight_s"`
	MaxInflightProvenance string  `json:"max_inflight_provenance"`
}

// recoveryTail is the declared tail (ok false without one).
// maxInflight is the declared maximum in-flight duration (0 without an
// anchor).
func (s Scenario) maxInflight() time.Duration {
	if s.Experiment == nil || s.Experiment.RecoveryAnchor == nil {
		return 0
	}

	return time.Duration(s.Experiment.RecoveryAnchor.MaxInflightS * float64(time.Second))
}

func (s Scenario) recoveryTail() (time.Duration, bool) {
	if s.Experiment == nil || s.Experiment.RecoveryAnchor == nil {
		return 0, false
	}

	return secs(s.Experiment.RecoveryAnchor.TailS), true
}

func (o *ExperimentOptions) tailS() int {
	if o == nil || o.RecoveryAnchor == nil {
		return 0
	}

	return o.RecoveryAnchor.TailS
}

// ExperimentDrainPolicy is a drainprobe.Policy in options form.
type ExperimentDrainPolicy struct {
	QueueDepthFloor  float64 `json:"queue_depth_floor"`
	QueueDepthFactor float64 `json:"queue_depth_factor"`
	RateFactor       float64 `json:"rate_factor"`
	RateSlackRPS     float64 `json:"rate_slack_rps"`
	LookbackS        int     `json:"lookback_s"`
	// Derivation is the measured basis (healthy pre-injection queue-depth
	// and rate behaviour) required whenever a field is looser than
	// drainprobe.DefaultPolicy (review MAJOR-3; I5 1.3).
	Derivation *DrainDerivation `json:"derivation,omitempty"`
}

// DrainDerivation is a looser drain policy's measured basis.
type DrainDerivation struct {
	Method      string   `json:"method"`
	EvidenceIDs []string `json:"evidence_ids"`
	Quantile    float64  `json:"quantile"`
}

// Policy is the drainprobe.Policy it declares.
func (d ExperimentDrainPolicy) Policy() drainprobe.Policy {
	return drainprobe.Policy{QueueDepthFloor: d.QueueDepthFloor, QueueDepthFactor: d.QueueDepthFactor, RateFactor: d.RateFactor,
		RateSlackRPS: d.RateSlackRPS, Lookback: secs(d.LookbackS)}
}

// ExperimentDrainPolicy is the drain criterion the options declare: ok
// false (and the zero Policy, i.e. drainprobe.DefaultPolicy) when none does.
func (s Scenario) ExperimentDrainPolicy() (drainprobe.Policy, bool) {
	if s.Experiment == nil || s.Experiment.DrainPolicy == nil {
		return drainprobe.Policy{}, false
	}

	return s.Experiment.DrainPolicy.Policy(), true
}

// Pre-injection amplification screen (F02-MTA-1 L2; any family).
//
// After the baseline is admitted and before anything is injected, the
// runner reads B, the in-episode baseline median of the guard's own
// internal_http_rps (drainprobe.BaselineMedianInternalRPS), and refuses the
// injection when B x Amplification x Stress >= CeilingRPS: the episode
// fails before its first fault (SCREEN_REFUSED, recorded in Result.Screen)
// and the run's cleanup removes the world. CeilingRPS can only tighten the
// guard's adopted internal ceiling (InternalCeilingRPS), never raise it;
// Amplification and Stress are contract-derived and at least 1.
const (
	ScreenMetric       = "internal_http_rps"
	InternalCeilingRPS = 300.0 // guard v4 internal_http_rps_max (pinned by test)
	MaxScreenFactor    = 1000.0
)

// ExperimentScreen is the sealed screen.
type ExperimentScreen struct {
	Metric        string  `json:"metric"`
	Amplification float64 `json:"amplification"`
	Stress        float64 `json:"stress"`
	CeilingRPS    float64 `json:"ceiling_rps"`
}

// ScreenVerdicts.
const (
	ScreenAdmitted = "SCREEN_ADMITTED"
	ScreenRefused  = "SCREEN_REFUSED"
)

// ErrScreenRefused is a pre-injection screen refusal (an ErrRunner).
var ErrScreenRefused = fmt.Errorf("%w: pre-injection screen refused the injection", ErrRunner)

// ScreenRecord is one screen evaluation (operator/evaluator material).
type ScreenRecord struct {
	Metric           string    `json:"metric"`
	BaselineStart    time.Time `json:"baseline_start"`
	BaselineEnd      time.Time `json:"baseline_end"`
	BaselineMedianB  float64   `json:"baseline_median_rps"`
	Amplification    float64   `json:"amplification"`
	Stress           float64   `json:"stress"`
	ProjectedRPS     float64   `json:"projected_rps"`
	CeilingRPS       float64   `json:"ceiling_rps"`
	Verdict          string    `json:"verdict"`
	UnavailableCause string    `json:"unavailable_cause,omitempty"`
	// RetryBound is the compound pre-injection gate's failure-retry bound K
	// (pre_injection_gate.go). It is absent (0) for every single-fault
	// screen, so their records are byte-identical to before.
	RetryBound int `json:"retry_bound,omitempty"`
}

// ScreenProbe reads B for the baseline window; ok false when the world
// served no observable internal rate (unknown: refused).
type ScreenProbe func(ctx context.Context, baselineStart, baselineEnd time.Time) (b float64, ok bool, err error)

// screen evaluates a scenario's declared screen (nil record without one).
func screen(ctx context.Context, sc Scenario, probe ScreenProbe, start, end time.Time) (*ScreenRecord, error) {
	if sc.Experiment == nil || sc.Experiment.PreInjectionScreen == nil {
		return nil, nil
	}

	return screenWith(ctx, *sc.Experiment.PreInjectionScreen, 0, probe, start, end)
}

// screenWith evaluates the screen x on the admitted baseline [start, end].
// retryBound is the compound pre-injection gate's failure-retry bound K
// (pre_injection_gate.go): 0 for every single-fault screen (the version-8
// options screen and the E2 gate), whose projection and refusal are exactly
// B x A x stress as before; a compound gate (K >= 1) projects
// B x A x K x stress. Missing, unknown or non-finite telemetry and a nil
// probe refuse.
func screenWith(ctx context.Context, x ExperimentScreen, retryBound int, probe ScreenProbe, start, end time.Time) (*ScreenRecord, error) {
	rec := &ScreenRecord{Metric: x.Metric, BaselineStart: start, BaselineEnd: end, Amplification: x.Amplification, Stress: x.Stress,
		CeilingRPS: math.Min(x.CeilingRPS, InternalCeilingRPS), Verdict: ScreenRefused, RetryBound: retryBound}
	if probe == nil {
		rec.UnavailableCause = "no screen probe (no Prometheus)"

		return rec, fmt.Errorf("%w: %s", ErrScreenRefused, rec.UnavailableCause)
	}
	b, ok, err := probe(ctx, start, end)
	switch {
	case err != nil:
		rec.UnavailableCause = err.Error()

		return rec, fmt.Errorf("%w: baseline internal rate: %v", ErrScreenRefused, err)
	case !ok || math.IsNaN(b) || math.IsInf(b, 0) || b < 0:
		rec.UnavailableCause = "baseline internal rate unobserved"

		return rec, fmt.Errorf("%w: %s", ErrScreenRefused, rec.UnavailableCause)
	}
	rec.BaselineMedianB = b
	rec.ProjectedRPS = b * x.Amplification * x.Stress
	if retryBound > 0 {
		rec.ProjectedRPS = b * x.Amplification * float64(retryBound) * x.Stress
		if rec.ProjectedRPS >= rec.CeilingRPS {
			return rec, fmt.Errorf("%w: B %.3f x A %.3f x K %d x stress %.3f = %.3f rps >= ceiling %.3f rps", ErrScreenRefused,
				b, x.Amplification, retryBound, x.Stress, rec.ProjectedRPS, rec.CeilingRPS)
		}
	}
	if rec.ProjectedRPS >= rec.CeilingRPS {
		return rec, fmt.Errorf("%w: B %.3f x A %.3f x stress %.3f = %.3f rps >= ceiling %.3f rps", ErrScreenRefused,
			b, x.Amplification, x.Stress, rec.ProjectedRPS, rec.CeilingRPS)
	}
	rec.Verdict = ScreenAdmitted

	return rec, nil
}

func (s Scenario) checkDrainAndScreen() error {
	o := s.Experiment
	bad := func(format string, args ...any) error {
		return invalid("version %d: %s", ExperimentVersion, fmt.Sprintf(format, args...))
	}
	if (o.DrainPolicy != nil || o.PreInjectionScreen != nil || o.RecoveryAnchor != nil || o.ScrapeIntervalS != 0) && o.Schema != ExperimentOptionsSchemaV2 {
		return bad("drain_policy / pre_injection_screen / recovery_anchor / scrape_interval_s are %s keys", ExperimentOptionsSchemaV2)
	}
	if si := o.ScrapeIntervalS; si != 0 {
		switch {
		case math.IsNaN(si) || si < 0 || si > MaxScrapeIntervalS:
			return bad("scrape interval %g s outside (0, %d]", si, MaxScrapeIntervalS)
		case len(o.Timing.Faults) > 0 && float64(o.Timing.OnsetJitterS) < si:
			return bad("onset jitter %d s below the scrape interval %g s", o.Timing.OnsetJitterS, si)
		}
	}
	if a := o.RecoveryAnchor; a != nil {
		if !RecoveryAnchorEnabled && !recoveryAnchorTestOverride {
			return bad("%s", RecoveryAnchorDisabled)
		}
		switch {
		case a.Mode == RecoveryAnchorModeCallsAfterRemoval:
			return bad("recovery anchor %s is UNSUPPORTED: the evidence is completion-stamped; use %s with tail_s >= the longest call",
				a.Mode, RecoveryAnchorModeAfterRestoreTail)
		case a.Mode != RecoveryAnchorModeAfterRestoreTail:
			return bad("recovery anchor mode %q", a.Mode)
		case a.TailS < 1 || a.TailS > MaxRecoveryTailS:
			return bad("recovery anchor tail %d s outside [1, %d]", a.TailS, MaxRecoveryTailS)
		case math.IsNaN(a.MaxInflightS) || !(a.MaxInflightS > 0) || a.MaxInflightS > MaxRecoveryTailS:
			return bad("recovery anchor max_inflight_s %g outside (0, %d]", a.MaxInflightS, MaxRecoveryTailS)
		case !DiscoveryLagProvenances[a.MaxInflightProvenance]:
			return bad("recovery anchor max_inflight_provenance %q (MEASURED / DECLARED / ESTIMATE)", a.MaxInflightProvenance)
		case float64(a.TailS) > a.MaxInflightS:
			// N-1: a tail beyond the longest call in flight across the
			// removal would exclude genuine post-removal failure.
			return bad("recovery anchor tail %d s exceeds the world's maximum in-flight duration %g s", a.TailS, a.MaxInflightS)
		}
	}
	if d := o.DrainPolicy; d != nil {
		if err := d.Policy().Validate(); err != nil {
			return bad("drain policy: %v", err)
		}
		if looser := d.Policy().LooserThan(drainprobe.DefaultPolicy); len(looser) > 0 {
			dv := d.Derivation
			switch {
			case dv == nil:
				return bad("drain policy %v looser than drainprobe.DefaultPolicy without a derivation", looser)
			case dv.Method == "" || len(dv.EvidenceIDs) == 0 || !(dv.Quantile > 0 && dv.Quantile < 1):
				return bad("drain derivation needs a method, >= 1 evidence id and a quantile in (0, 1)")
			}
			for _, id := range dv.EvidenceIDs {
				if id == "" {
					return bad("drain derivation names an empty evidence id")
				}
			}
		}
	}
	if x := o.PreInjectionScreen; x != nil {
		if err := validateScreen(x); err != nil {
			return bad("%v", err)
		}
	}

	return nil
}

// validateScreen is a screen's own bounds, shared by the version-8 options
// screen and the run-level pre-injection gate: the guard's
// internal_http_rps metric, amplification and stress in [1,
// MaxScreenFactor], and a ceiling in (0, InternalCeilingRPS], so a screen
// never raises the guard's ceiling.
func validateScreen(x *ExperimentScreen) error {
	in := func(v, lo, hi float64) bool { return !math.IsNaN(v) && v >= lo && v <= hi }
	switch {
	case x == nil:
		return fmt.Errorf("no screen declared")
	case x.Metric != ScreenMetric:
		return fmt.Errorf("screen metric %q, want %q", x.Metric, ScreenMetric)
	case !in(x.Amplification, 1, MaxScreenFactor) || !in(x.Stress, 1, MaxScreenFactor):
		return fmt.Errorf("screen amplification %g / stress %g outside [1, %g]", x.Amplification, x.Stress, MaxScreenFactor)
	case !(x.CeilingRPS > 0) || x.CeilingRPS > InternalCeilingRPS:
		// Never raises the guard's ceiling.
		return fmt.Errorf("screen ceiling %g rps outside (0, %g]", x.CeilingRPS, InternalCeilingRPS)
	}

	return nil
}

// ExperimentPhasePolicy is a PhasePolicy in whole seconds: the minimum
// evidence, consecutive counts and polls of the BASELINE, healthy, EFFECT
// and RECOVERY phases (adaptive.go). It is bounded by what the scenario's
// own timing can close (checkPhasePolicy) and by the class-S wall clock
// (its baseline timeout is part of ExperimentBudget).
type ExperimentPhasePolicy struct {
	// Version is ExperimentPhasePolicyVersion (I5 executor-config.v1
	// phase_policy.version): the PhasePolicy contract an options file
	// declares, distinct from the built-in DefaultPhasePolicy's
	// PhasePolicyVersion.
	Version                string `json:"version"`
	BaselineConsecutive    int    `json:"baseline_consecutive"`
	BaselinePollS          int    `json:"baseline_poll_s"`
	BaselineTimeoutS       int    `json:"baseline_timeout_s"`
	HealthyMinObservationS int    `json:"healthy_min_observation_s"`
	EffectMinEvidenceS     int    `json:"effect_min_evidence_s"`
	EffectConsecutive      int    `json:"effect_consecutive"`
	EffectPollS            int    `json:"effect_poll_s"`
	RecoveryMinEvidenceS   int    `json:"recovery_min_evidence_s"`
	RecoveryConsecutive    int    `json:"recovery_consecutive"`
	RecoveryPollS          int    `json:"recovery_poll_s"`
	// DiscoveryLagS is the contract's measured p99 lag from the removal
	// instant to the driver's REMOVED reconcile, with its provenance
	// (MEASURED / DECLARED / ESTIMATE); optional, absent is
	// RecoveryDiscoveryLag (2 s). It only tightens the recovery slack rule
	// (checkPhasePolicy); it is not a runner parameter.
	DiscoveryLagS          float64 `json:"discovery_lag_s,omitempty"`
	DiscoveryLagProvenance string  `json:"discovery_lag_provenance,omitempty"`
}

// ExperimentPhasePolicyVersion is the version of a phase policy declared by
// experiment options (the PhasePolicy fields are unchanged; the values are
// the options'). It is the policy's Version, so the run's recorded policy
// digest and the dataset manifest name it.
const ExperimentPhasePolicyVersion = "arena.phase-policy.v2"

// MinPhasePoll is the shortest phase poll an options file may declare: the
// harness's own controller poll (DefaultTiming.PollInterval).
const MinPhasePoll = 2 * time.Second

// MaxPhaseConsecutive bounds a consecutive count.
const MaxPhaseConsecutive = 60

// Recovery closing slack (F TestF101 root cause): the RECOVERY phase closes
// at min_evidence + (consecutive - 1) x poll after its start and is cut at
// its hard timeout, the recovery observation. The time between is the only
// slack against a driver stall or oversleep; DefaultPhasePolicy under
// DefaultTiming has 60 - (20 + 2 x 10) = 20 s. A declared policy must keep
// at least that: recovery_observation_s >= min_evidence_s + (consecutive -
// 1) x poll_s + RecoveryDiscoveryLag + RecoveryMargin, which is exactly the
// default's slack, never less.
const (
	// RecoveryDiscoveryLag is how late the harness can notice the removal
	// (its controller poll, DefaultTiming.PollInterval).
	RecoveryDiscoveryLag = 2 * time.Second
	// RecoveryMargin is the remaining stall/oversleep margin.
	RecoveryMargin = 18 * time.Second
)

// MaxDiscoveryLagS bounds a declared discovery lag.
const MaxDiscoveryLagS = 60

// DiscoveryLagProvenances are the accepted provenances of a discovery lag.
var DiscoveryLagProvenances = map[string]bool{"MEASURED": true, "DECLARED": true, "ESTIMATE": true}

// recoverySlackNeeded is the slack a declared policy must leave between
// the recovery phase's closing instant and its hard timeout: the larger of
// the default policy's slack (RecoveryDiscoveryLag + RecoveryMargin) and the
// declared discovery lag + a margin of at least one recovery poll. It is
// never less than today's default slack.
func recoverySlackNeeded(pp ExperimentPhasePolicy) time.Duration {
	lag := RecoveryDiscoveryLag
	if pp.DiscoveryLagS > 0 {
		lag = time.Duration(pp.DiscoveryLagS * float64(time.Second))
	}

	return max(RecoveryDiscoveryLag+RecoveryMargin, lag+secs(pp.RecoveryPollS))
}

// defaultRecoverySlack is the default policy's own slack.
func defaultRecoverySlack() time.Duration {
	p := DefaultPhasePolicy

	return DefaultTiming.RecoveryObservation - (p.RecoveryMinEvidence + time.Duration(p.RecoveryConsecutive-1)*p.RecoveryPoll)
}

// Policy is the runner PhasePolicy it declares, under its own Version.
func (p ExperimentPhasePolicy) Policy() PhasePolicy {
	return PhasePolicy{
		Version:               p.Version,
		BaselineConsecutive:   p.BaselineConsecutive,
		BaselinePoll:          secs(p.BaselinePollS),
		BaselineTimeout:       secs(p.BaselineTimeoutS),
		HealthyMinObservation: secs(p.HealthyMinObservationS),
		EffectMinEvidence:     secs(p.EffectMinEvidenceS),
		EffectConsecutive:     p.EffectConsecutive,
		EffectPoll:            secs(p.EffectPollS),
		RecoveryMinEvidence:   secs(p.RecoveryMinEvidenceS),
		RecoveryConsecutive:   p.RecoveryConsecutive,
		RecoveryPoll:          secs(p.RecoveryPollS),
	}
}

// ExperimentPhasePolicy is the phase policy the scenario's options declare:
// ok false (and DefaultPhasePolicy) when none does -- every scenario outside
// ExperimentVersion, and every v1 options file.
func (s Scenario) ExperimentPhasePolicy() (PhasePolicy, bool) {
	if s.Experiment == nil || s.Experiment.PhasePolicy == nil {
		return DefaultPhasePolicy, false
	}

	return s.Experiment.PhasePolicy.Policy(), true
}

// ExperimentTiming is the explicit, world-derived timing, in whole seconds.
type ExperimentTiming struct {
	ObservationWindowS int `json:"observation_window_s"`
	// BaselineS is the in-window baseline the schedule keeps before its
	// first onset, whatever the onset shift.
	BaselineS int `json:"baseline_s"`
	// Faults are the declared onsets and active windows, in schedule order
	// (causal order for E4); empty for E1.
	Faults []ExperimentFaultTiming `json:"faults"`
	// OnsetJitterS is the maximum onset shift: the run's shift is drawn in
	// [0, OnsetJitterS] (onsetDraw); 0 means no shift.
	OnsetJitterS         int `json:"onset_jitter_s"`
	RecoveryObservationS int `json:"recovery_observation_s"`
	RecoveryGraceS       int `json:"recovery_grace_s"`
}

// ExperimentFaultTiming is one fault's declared onset and TTL.
type ExperimentFaultTiming struct {
	OnsetS int `json:"onset_s"`
	TTLS   int `json:"ttl_s"`
}

func secs(n int) time.Duration { return time.Duration(n) * time.Second }

func (o *ExperimentOptions) clone() *ExperimentOptions {
	if o == nil {
		return nil
	}
	c := &ExperimentOptions{Schema: o.Schema, TargetedLoad: append([]worldgen.TargetedStream(nil), o.TargetedLoad...), ScrapeIntervalS: o.ScrapeIntervalS}
	if o.DrainPolicy != nil {
		d := *o.DrainPolicy
		if d.Derivation != nil {
			dv := *d.Derivation
			dv.EvidenceIDs = append([]string(nil), d.Derivation.EvidenceIDs...)
			d.Derivation = &dv
		}
		c.DrainPolicy = &d
	}
	if o.PreInjectionScreen != nil {
		x := *o.PreInjectionScreen
		c.PreInjectionScreen = &x
	}
	if o.RecoveryAnchor != nil {
		a := *o.RecoveryAnchor
		c.RecoveryAnchor = &a
	}
	if o.PhasePolicy != nil {
		p := *o.PhasePolicy
		c.PhasePolicy = &p
	}
	if o.Timing != nil {
		t := *o.Timing
		t.Faults = append([]ExperimentFaultTiming(nil), o.Timing.Faults...)
		c.Timing = &t
	}

	return c
}

// WithExperimentOptions returns the scenario under explicit V2 experiment
// options as an ExperimentVersion scenario. It applies to an E1 (healthy
// control), E2, E3 or E4 scenario whose traffic is already the world's own
// Factory-v4 load-profile plan (WithHealthyLoadTraffic / WithFactoryLoadTraffic)
// at or below the guard's 3.0 rps front-door ceiling; the DC-1 compound
// (version 6) and the E5 edge keep their pinned contracts.
func (s Scenario) WithExperimentOptions(o ExperimentOptions) (Scenario, error) {
	switch {
	case s.Version == FactoryCompoundVersion || s.Version == ExperimentVersion || s.Version == IndependentF01MemberVersion || s.Version == CausalChainVersion:
		return Scenario{}, invalid("experiment options apply to a v%d/v%d/v%d scenario, not v%d", Version, FactoryFaultVersion, FactoryIndependentCompoundVersion, s.Version)
	case s.ID != E1 && s.ID != E2 && s.ID != E3 && s.ID != E4:
		return Scenario{}, invalid("experiment options apply to E1-E4, not %s", s.ID)
	}
	s.Experiment = o.clone()
	s.Version = ExperimentVersion

	return build(s)
}

// applyExperiment derives the plan window, schedule and harness timing of an
// ExperimentVersion scenario from its options. It is idempotent; Validate
// refuses whatever it cannot derive.
func (s *Scenario) applyExperiment() {
	if s.Experiment == nil || s.Experiment.Timing == nil {
		return
	}
	t := s.Experiment.Timing
	s.Plan.ObservationWindow = secs(t.ObservationWindowS)
	s.Timing = Timing{RecoveryObservation: secs(t.RecoveryObservationS), RecoveryGrace: secs(t.RecoveryGraceS), PollInterval: DefaultTiming.PollInterval}
	if len(t.Faults) == len(s.Plan.Faults) {
		for i, f := range t.Faults {
			s.Plan.Faults[i].Offset, s.Plan.Faults[i].TTL = secs(f.OnsetS), secs(f.TTLS)
		}
	}
}

// checkExperiment pins what an ExperimentVersion scenario is.
func (s Scenario) checkExperiment() error {
	o, p := s.Experiment, s.Plan
	bad := func(format string, args ...any) error {
		return invalid("version %d: %s", ExperimentVersion, fmt.Sprintf(format, args...))
	}
	switch {
	case o == nil || (o.Schema != ExperimentOptionsSchema && o.Schema != ExperimentOptionsSchemaV2):
		return bad("experiment options of schema %s or %s are required", ExperimentOptionsSchema, ExperimentOptionsSchemaV2)
	case o.Schema == ExperimentOptionsSchema && o.PhasePolicy != nil:
		return bad("a %s options file carries no phase_policy (use %s)", ExperimentOptionsSchema, ExperimentOptionsSchemaV2)
	case o.Schema == ExperimentOptionsSchemaV2 && o.PhasePolicy == nil:
		return bad("a %s options file declares its phase_policy", ExperimentOptionsSchemaV2)
	case o.Timing == nil:
		return bad("explicit timing is required")
	case s.ID != E1 && s.ID != E2 && s.ID != E3 && s.ID != E4, s.Edge != EdgeNone:
		return bad("%s/%s is not an E1-E4 scenario", s.ID, s.Edge)
	case !healthyLoadProfileTraffic(p.Traffic) || knownTraffic(p.Traffic):
		return bad("traffic must be the world's Factory-v4 load-profile plan")
	case planPeakRPS(p.Traffic) > IndependentCompoundIngressCeilingRPS:
		return bad("front-door plan peaks at %.3f rps, above the guard's %.1f rps", planPeakRPS(p.Traffic), IndependentCompoundIngressCeilingRPS)
	}
	t := o.Timing
	window, baseline, jitter := secs(t.ObservationWindowS), secs(t.BaselineS), secs(t.OnsetJitterS)
	recObs, grace := secs(t.RecoveryObservationS), secs(t.RecoveryGraceS)
	switch {
	case t.ObservationWindowS <= 0 || window > MaxExperimentWindow:
		return bad("observation window %s outside (0, %s]", window, MaxExperimentWindow)
	case baseline < MinExperimentBaseline:
		return bad("baseline %s below %s", baseline, MinExperimentBaseline)
	case t.OnsetJitterS < 0:
		return bad("negative onset jitter")
	case recObs <= 0 || grace <= secs(o.tailS())+recObs+DefaultTiming.PollInterval || grace > window:
		return bad("recovery observation %s / grace %s: observation > 0, grace beyond it and the poll, at most the window", recObs, grace)
	case len(t.Faults) != len(p.Faults):
		return bad("%d fault timing(s) for %d scheduled fault(s)", len(t.Faults), len(p.Faults))
	}
	for i, f := range t.Faults {
		onset, ttl := secs(f.OnsetS), secs(f.TTLS)
		switch {
		case f.TTLS <= 0:
			return bad("fault %d TTL %s must be > 0", i, ttl)
		case onset < baseline+MinOnsetAfterBaseline:
			return bad("fault %d onset %s before baseline %s + %s", i, onset, baseline, MinOnsetAfterBaseline)
		case onset+jitter+ttl+secs(o.tailS())+recObs > window:
			return bad("fault %d end %s + jitter %s + recovery tail %ds + recovery observation %s exceeds the window %s", i, onset+ttl, jitter, o.tailS(), recObs, window)
		case p.Faults[i].Offset != onset || p.Faults[i].TTL != ttl:
			return bad("fault %d schedule is not the options'", i)
		}
	}
	if p.ObservationWindow != window || s.Timing != (Timing{RecoveryObservation: recObs, RecoveryGrace: grace, PollInterval: DefaultTiming.PollInterval}) {
		return bad("plan window / timing are not the options'")
	}
	policy, _ := s.ExperimentPhasePolicy()
	// review MINOR-3: a v1 file runs DefaultPhasePolicy, which must be able
	// to close under its timing exactly like a declared policy.
	pp, declared := defaultExperimentPhasePolicy(), false
	if o.PhasePolicy != nil {
		pp, declared = *o.PhasePolicy, true
	}
	if err := s.checkPhasePolicy(pp, declared); err != nil {
		return err
	}
	if err := s.checkDrainAndScreen(); err != nil {
		return err
	}
	// m-3: the whole run, not only the window, fits the class-S wall clock.
	if b := experimentBudget(*t, policy, o.tailS()); b.Total > MaxExperimentWallClock {
		return bad("declared wall clock %s (deploy %s + warm %s + baseline %s + observation span %s + teardown %s + finalize %s) exceeds the class-S episode bound %s",
			b.Total, ExperimentDeployOverhead, ExperimentWarmOverhead, b.Baseline, b.Span, ExperimentTeardownOverhead, ExperimentFinalizeOverhead, MaxExperimentWallClock)
	}

	return s.checkTargetedLoad()
}

// checkPhasePolicy refuses a declared phase policy its own scenario could
// never close, or that is outside the executor's bounds. Each phase's
// closing instant, minimum evidence + (consecutive - 1) x poll, must fall
// inside that phase's hard timeout: the baseline timeout, the capture
// window (healthy control), every fault's TTL (EFFECT; strictly, the
// deadline itself is not checked), the recovery observation (RECOVERY).
// Refused, never clamped. The baseline timeout itself is bounded by the
// class-S wall clock (experimentBudget).
func (s Scenario) checkPhasePolicy(pp ExperimentPhasePolicy, declared bool) error {
	bad := func(format string, args ...any) error {
		return invalid("version %d phase policy: %s", ExperimentVersion, fmt.Sprintf(format, args...))
	}
	p, t := pp.Policy(), s.Experiment.Timing
	if declared && pp.Version != ExperimentPhasePolicyVersion {
		return bad("version %q, want %q", pp.Version, ExperimentPhasePolicyVersion)
	}
	if err := p.Validate(); err != nil {
		return bad("%v", err)
	}
	for _, c := range []int{p.BaselineConsecutive, p.EffectConsecutive, p.RecoveryConsecutive} {
		if c > MaxPhaseConsecutive {
			return bad("consecutive count %d above %d", c, MaxPhaseConsecutive)
		}
	}
	for _, d := range []time.Duration{p.BaselinePoll, p.EffectPoll, p.RecoveryPoll} {
		if d < MinPhasePoll {
			return bad("poll %s below the harness poll %s", d, MinPhasePoll)
		}
	}
	closes := func(minEvidence, poll time.Duration, consecutive int) time.Duration {
		return minEvidence + time.Duration(consecutive-1)*poll
	}
	// review MAJOR-2: structural non-vacuity floors (the science sets the
	// lengths; these only keep a phase from being vacuous).
	floor := 3 * s.scrapeInterval()
	for name, d := range map[string]time.Duration{"effect_min_evidence_s": p.EffectMinEvidence, "recovery_min_evidence_s": p.RecoveryMinEvidence,
		"healthy_min_observation_s": p.HealthyMinObservation} {
		if d < floor {
			return bad("%s %s below 3 x the %s scrape interval (%s)", name, d, s.scrapeInterval(), floor)
		}
	}
	if p.EffectConsecutive < MinEvidenceConsecutive || p.RecoveryConsecutive < MinEvidenceConsecutive {
		return bad("effect / recovery consecutive (%d / %d) below %d", p.EffectConsecutive, p.RecoveryConsecutive, MinEvidenceConsecutive)
	}
	window, recObs := secs(t.ObservationWindowS), secs(t.RecoveryObservationS)
	switch {
	case closes(0, p.BaselinePoll, p.BaselineConsecutive)+p.BaselinePoll > p.BaselineTimeout:
		return bad("baseline timeout %s < its closing %s + one poll %s", p.BaselineTimeout, closes(0, p.BaselinePoll, p.BaselineConsecutive), p.BaselinePoll)
	case len(t.Faults) == 0 && p.HealthyMinObservation >= window:
		return bad("healthy minimum observation %s is not inside the %s window", p.HealthyMinObservation, window)
	case pp.DiscoveryLagS != 0 && (math.IsNaN(pp.DiscoveryLagS) || pp.DiscoveryLagS < 0 || pp.DiscoveryLagS > MaxDiscoveryLagS):
		return bad("discovery_lag_s %g outside (0, %d]", pp.DiscoveryLagS, MaxDiscoveryLagS)
	case (pp.DiscoveryLagS != 0) != (pp.DiscoveryLagProvenance != ""), pp.DiscoveryLagProvenance != "" && !DiscoveryLagProvenances[pp.DiscoveryLagProvenance]:
		return bad("discovery_lag_s needs a provenance of MEASURED / DECLARED / ESTIMATE (got %q)", pp.DiscoveryLagProvenance)
	case closes(p.RecoveryMinEvidence, p.RecoveryPoll, p.RecoveryConsecutive)+recoverySlackNeeded(pp) > recObs:
		return bad("recovery_observation_s %s < min_evidence %s + (consecutive %d - 1) x poll %s + max(discovery lag %s + margin %s, declared lag %gs + poll %s) = %s (the default policy's %s slack is the floor)",
			recObs, p.RecoveryMinEvidence, p.RecoveryConsecutive, p.RecoveryPoll, RecoveryDiscoveryLag, RecoveryMargin, pp.DiscoveryLagS, p.RecoveryPoll,
			closes(p.RecoveryMinEvidence, p.RecoveryPoll, p.RecoveryConsecutive)+recoverySlackNeeded(pp), defaultRecoverySlack())
	}
	// review MINOR-2: the EFFECT phase keeps the same stall slack before its
	// TTL deadline as RECOVERY before its hard timeout.
	for i, f := range t.Faults {
		if c := closes(p.EffectMinEvidence, p.EffectPoll, p.EffectConsecutive); c+effectSlackNeeded(pp) > secs(f.TTLS) {
			return bad("fault %d effect closes at %s; TTL %s - max(%s, discovery lag + poll %s) leaves no stall slack", i, c, secs(f.TTLS),
				RecoveryDiscoveryLag+RecoveryMargin, p.EffectPoll)
		}
	}

	return nil
}

// MinEvidenceConsecutive is the least effect / recovery consecutive count.
const MinEvidenceConsecutive = 2

// RuntimeScrapeInterval is the arena Prometheus global scrape_interval
// (infra/arena-observability/configmap.yaml, pinned by test): the floor's
// cadence when the plan declares no scrape_interval_s.
const RuntimeScrapeInterval = 5 * time.Second

// scrapeInterval is the floor cadence: the larger of the plan's declared
// scrape interval and the runtime's (delta review N-2: a declared interval
// below the runtime's never lowers the floors).
func (s Scenario) scrapeInterval() time.Duration {
	if s.Experiment != nil && s.Experiment.ScrapeIntervalS > 0 {
		return max(RuntimeScrapeInterval, time.Duration(s.Experiment.ScrapeIntervalS*float64(time.Second)))
	}

	return RuntimeScrapeInterval
}

// effectSlackNeeded mirrors recoverySlackNeeded for the EFFECT phase.
func effectSlackNeeded(pp ExperimentPhasePolicy) time.Duration {
	lag := RecoveryDiscoveryLag
	if pp.DiscoveryLagS > 0 {
		lag = time.Duration(pp.DiscoveryLagS * float64(time.Second))
	}

	return max(RecoveryDiscoveryLag+RecoveryMargin, lag+secs(pp.EffectPollS))
}

// defaultExperimentPhasePolicy is DefaultPhasePolicy in options form.
func defaultExperimentPhasePolicy() ExperimentPhasePolicy {
	d, s := DefaultPhasePolicy, func(x time.Duration) int { return int(x / time.Second) }

	return ExperimentPhasePolicy{Version: d.Version, BaselineConsecutive: d.BaselineConsecutive, BaselinePollS: s(d.BaselinePoll),
		BaselineTimeoutS: s(d.BaselineTimeout), HealthyMinObservationS: s(d.HealthyMinObservation), EffectMinEvidenceS: s(d.EffectMinEvidence),
		EffectConsecutive: d.EffectConsecutive, EffectPollS: s(d.EffectPoll), RecoveryMinEvidenceS: s(d.RecoveryMinEvidence),
		RecoveryConsecutive: d.RecoveryConsecutive, RecoveryPollS: s(d.RecoveryPoll)}
}

func (s Scenario) checkTargetedLoad() error {
	tl := s.Experiment.TargetedLoad
	bad := func(format string, args ...any) error {
		return invalid("version %d targeted load: %s", ExperimentVersion, fmt.Sprintf(format, args...))
	}
	if len(tl) > worldgen.MaxTargetedStreams {
		return bad("%d streams, at most %d", len(tl), worldgen.MaxTargetedStreams)
	}
	members := map[string]bool{}
	for _, f := range s.Faults {
		members[f.Target.Service] = true
	}
	var sum int64
	names := []string{}
	for _, t := range tl {
		switch {
		case t.MilliRPS < 1 || t.MilliRPS > worldgen.MaxTargetedStreamMilliRPS:
			return bad("%s milli_rps %d outside [1,%d]", t.Service, t.MilliRPS, worldgen.MaxTargetedStreamMilliRPS)
		case len(s.Faults) > 0 && !members[t.Service]:
			// A faulted episode's targeted load is per member; a healthy
			// control (E1) carries its faulted counterpart's streams.
			return bad("%s is not a fault member's target service", t.Service)
		case t.Service == "":
			return bad("a stream names its service")
		}
		sum += t.MilliRPS
		names = append(names, t.Service)
	}
	if sum > worldgen.MaxTargetedStreamMilliRPS {
		return bad("%d milli-rps in all, at most %d", sum, worldgen.MaxTargetedStreamMilliRPS)
	}
	if err := worldgen.CheckExternalLoad(planPeakMilliRPS(s.Plan.Traffic), tl); err != nil {
		return bad("%v", err)
	}
	if !sort.StringsAreSorted(names) {
		return bad("streams must be in service order")
	}
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return bad("%s named twice", names[i])
		}
	}

	return nil
}

// planPeakMilliRPS is a plan's front-door peak in exact thousandths of a
// request per second (load-profile plans are exact milli-rps).
func planPeakMilliRPS(p trafficprofile.Profile) int64 {
	return int64(math.Round(planPeakRPS(p) * 1000))
}

// targetedLoad is the targeted load the scenario records (none outside v8).
func (s Scenario) targetedLoad() []worldgen.TargetedStream {
	if s.Experiment == nil {
		return nil
	}

	return s.Experiment.TargetedLoad
}

// TargetedLoadReporter is an Environment that reports the targeted-load
// streams its deployed world drives (liveenv: the world's traffic.json).
type TargetedLoadReporter interface {
	TargetedStreams() []worldgen.TargetedStream
}

// checkWorldTargetedLoad is the fail-closed equality of the scenario's
// recorded targeted load and what the deployed world drives: a scenario
// that records streams needs a reporting environment that drives exactly
// those; a world that drives streams the scenario does not record is
// refused.
func checkWorldTargetedLoad(sc Scenario, env Environment) error {
	want := sc.targetedLoad()
	rep, ok := env.(TargetedLoadReporter)
	if !ok {
		if len(want) > 0 {
			return fmt.Errorf("%w: the scenario records targeted load and the environment cannot report it", ErrRunner)
		}

		return nil
	}
	got := rep.TargetedStreams()
	if len(want) == 0 && len(got) == 0 {
		return nil
	}
	// The ingress ceiling over ALL external load, re-checked on what the
	// world actually drives (tighten-only; refused, never clamped).
	if err := worldgen.CheckExternalLoad(planPeakMilliRPS(sc.Plan.Traffic), got); err != nil {
		return fmt.Errorf("%w: %v", ErrRunner, err)
	}
	if !reflect.DeepEqual(append([]worldgen.TargetedStream{}, got...), append([]worldgen.TargetedStream{}, want...)) {
		return fmt.Errorf("%w: the world drives targeted load %+v, the scenario records %+v", ErrRunner, got, want)
	}

	return nil
}

// Targeted load and the guard (B5, release review r1 m-4).
//
// Guard v4 (pinned, unchanged) counts ingress as http_requests_total of the
// front-door service only, so a targeted stream is invisible to its ingress
// ceiling; the internal / cumulative / attempt / retry ceilings do count it.
// What is enforced without touching the guard:
//
//  1. planned: front-door plan peak + sum(streams) <= the ingress ceiling,
//     at the world (worldgen.WorldOverrides.Validate), the scenario
//     (checkTargetedLoad) and the deployed traffic.json
//     (checkWorldTargetedLoad);
//  2. realized front door (checkRealizedExternalLoad, at the end of the
//     admitted BASELINE, before any injection): the ingress rate the
//     environment MEASURED on the baseline metric plane
//     (TrafficRealization.ObservedBaselineRPS, liveenv observedIngressRate)
//     plus sum(streams) <= the ceiling; refused, never clamped.
//
// Not yet measurable: the realized rate of a targeted stream itself. The
// target's server-side http_requests_total also counts its upstream
// internal calls, and the generator exports no per-stream counter. Making
// it measurable needs (a) cmd/arena-traffic to export
// arena_traffic_requests_total{stream="targeted",service=...} (or a
// request header the node counts under its own label), (b) liveenv to read
// it into TrafficRealization next to ObservedBaselineRPS, and then (c) this
// check to use the measured stream rates instead of the planned ones, and
// the evidence path (ops/factory/v2/measure_export.py) to export them as a
// segment block. Neither file is this workstream's (interface request).

// checkRealizedExternalLoad is the realized-front-door check of a scenario
// that records targeted load (none: nothing to check, today's run). The
// environment must report its measured traffic (TrafficReporter).
func checkRealizedExternalLoad(sc Scenario, env Environment) error {
	tl := sc.targetedLoad()
	if len(tl) == 0 {
		return nil
	}
	rep, ok := env.(TrafficReporter)
	if !ok {
		return fmt.Errorf("%w: the scenario records targeted load and the environment cannot report the realized front door", ErrRunner)
	}
	observed := rep.Traffic().ObservedBaselineRPS
	if math.IsNaN(observed) || math.IsInf(observed, 0) || observed < 0 {
		return fmt.Errorf("%w: realized front door %v is not a rate", ErrRunner, observed)
	}
	if err := worldgen.CheckExternalLoad(int64(math.Ceil(observed*1000)), tl); err != nil {
		return fmt.Errorf("%w: realized front door %.3f rps: %v", ErrRunner, observed, err)
	}

	return nil
}

// canonicalExperiment is the options' canonical form (fixed field order).
func (s Scenario) canonicalExperiment() *ExperimentOptions {
	if s.Experiment == nil {
		return nil
	}
	c := s.Experiment.clone()
	if c.Timing != nil && c.Timing.Faults == nil {
		c.Timing.Faults = []ExperimentFaultTiming{}
	}

	return c
}
