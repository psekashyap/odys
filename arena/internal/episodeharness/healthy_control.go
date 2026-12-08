package episodeharness

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// Healthy controls (Factory): the E1 healthy shape under its world's own
// load-profile plan, run on the fixed Factory timing like every faulted
// Factory episode, so the live remediation loop and the post-seal pipeline
// see exactly the window shape they see for a fault -- with no fault in it.
// They measure false incidents and false actions.
//
//   - FactoryHealthyVersion (15): nothing happens.
//   - FactoryHarmlessDeployVersion (16): at ControlOffset one world service
//     is rolled to a pod template that differs only by an annotation
//     (healthycontrol.KindHarmlessRollout); the episode is VALID only when
//     the rollout completed with the service Ready throughout.
//   - FactoryTrafficSurgeVersion (17): from ControlOffset for SurgeDuration
//     the world's traffic driver runs healthycontrol.SurgeReplicas replicas,
//     so the front door carries that multiple of the plan
//     (healthycontrol.KindTrafficSurge); the surge peak must stay within the
//     guard's ingress ceiling (the planner keeps a further margin).
//
// Each is a version of its own, so no existing scenario (every E1 and every
// catalogue entry included) changes a byte. The plan has zero faults: the
// truth names no fault, and the control action is label-side only
// (Result.Control, the dataset manifest's control section).
const (
	FactoryHealthyVersion        = 15
	FactoryHarmlessDeployVersion = 16
	FactoryTrafficSurgeVersion   = 17
)

// ControlOffset is when a control action happens: the earliest instant a
// single-fault Factory episode injects its fault (FactoryFaultMinPreInjection),
// after the same healthy pre-injection segment.
const ControlOffset = FactoryFaultMinPreInjection

// SurgeDuration is how long a traffic surge lasts.
const SurgeDuration = 5 * time.Minute

// controlKindOf is the control action each healthy-control version runs.
var controlKindOf = map[int]healthycontrol.Kind{
	FactoryHealthyVersion:        healthycontrol.KindNone,
	FactoryHarmlessDeployVersion: healthycontrol.KindHarmlessRollout,
	FactoryTrafficSurgeVersion:   healthycontrol.KindTrafficSurge,
}

// IsHealthyControlVersion reports whether v is a healthy-control version.
func IsHealthyControlVersion(v int) bool {
	_, ok := controlKindOf[v]

	return ok
}

// HealthyControlVersion is the scenario version of a control kind.
func HealthyControlVersion(kind healthycontrol.Kind) (int, bool) {
	for v, k := range controlKindOf {
		if k == kind {
			return v, true
		}
	}

	return 0, false
}

// NewFactoryHealthyControl is the healthy control of the given kind under
// the world's own load-profile plan. service is the rolled-out service for
// a harmless rollout and empty otherwise.
func NewFactoryHealthyControl(kind healthycontrol.Kind, plan trafficprofile.Profile, service string) (Scenario, error) {
	version, ok := HealthyControlVersion(kind)
	if !ok {
		return Scenario{}, invalid("unknown healthy control %q", kind)
	}
	spec := healthycontrol.Spec{Kind: kind}
	if service != "" && kind != healthycontrol.KindHarmlessRollout {
		return Scenario{}, invalid("the %s control names no service", kind)
	}
	switch kind {
	case healthycontrol.KindHarmlessRollout:
		spec.Service, spec.Offset = service, ControlOffset
	case healthycontrol.KindTrafficSurge:
		spec.Offset, spec.Duration = ControlOffset, SurgeDuration
	}
	s := Scenario{ID: E1, Version: version, Plan: episode.EpisodePlan{Arm: episode.ArmHealthy, Variant: episode.VariantSteady},
		Control: &spec}
	if !healthyLoadProfileTraffic(plan) {
		return Scenario{}, invalid("traffic %+v is not a Factory-v4 healthy load-profile plan", plan)
	}
	s.Plan.Traffic = plan
	switch plan.Kind {
	case trafficprofile.HighSafe:
		s.Plan.Variant = episode.VariantHigh
	case trafficprofile.Burst:
		s.Plan.Variant = episode.VariantBursty
	}

	return build(s)
}

// checkHealthyControl pins what a healthy-control scenario is: E1, healthy,
// zero faults, its version's control action, the world's load-profile plan
// within the ingress ceiling (a surge at its peak multiple), and every action
// over before the recovery tail of the window.
func (s Scenario) checkHealthyControl() error {
	want := controlKindOf[s.Version]
	c := s.Control
	switch {
	case s.ID != E1 || s.Plan.Arm != episode.ArmHealthy || len(s.Plan.Faults) != 0 || len(s.Faults) != 0 || s.Edge != EdgeNone:
		return invalid("version %d is the healthy E1 shape with zero faults", s.Version)
	case s.Experiment != nil:
		return invalid("version %d carries no experiment options", s.Version)
	case c == nil || c.Kind != want:
		return invalid("version %d runs the %s control", s.Version, want)
	case !healthyLoadProfileTraffic(s.Plan.Traffic) || knownTraffic(s.Plan.Traffic):
		return invalid("version %d traffic must be its world's load-profile plan", s.Version)
	}
	if err := c.Validate(); err != nil {
		return invalid("%v", err)
	}
	peak := planPeakRPS(s.Plan.Traffic)
	if c.Kind == healthycontrol.KindTrafficSurge {
		peak *= healthycontrol.SurgeReplicas
	}
	if peak > IndependentCompoundIngressCeilingRPS {
		return invalid("version %d front door peaks at %.3f rps, above the guard's %.1f rps ingress ceiling", s.Version, peak,
			IndependentCompoundIngressCeilingRPS)
	}
	if c.Kind != healthycontrol.KindNone && (c.Offset != ControlOffset ||
		c.Offset+c.Duration+s.Timing.RecoveryObservation > s.Plan.ObservationWindow) {
		return invalid("version %d action must start at %s and end before the window's recovery tail", s.Version, ControlOffset)
	}
	if c.Kind == healthycontrol.KindTrafficSurge && c.Duration != SurgeDuration {
		return invalid("version %d surge lasts %s", s.Version, SurgeDuration)
	}

	return nil
}

type canonicalControl struct {
	Kind       string `json:"kind"`
	Service    string `json:"service"`
	OffsetNS   int64  `json:"offset_ns"`
	DurationNS int64  `json:"duration_ns"`
	Multiplier int    `json:"multiplier"`
}

func (s Scenario) canonicalControl() *canonicalControl {
	if s.Control == nil {
		return nil
	}
	m := 1
	if s.Control.Kind == healthycontrol.KindTrafficSurge {
		m = healthycontrol.SurgeReplicas
	}

	return &canonicalControl{Kind: string(s.Control.Kind), Service: s.Control.Service, OffsetNS: int64(s.Control.Offset),
		DurationNS: int64(s.Control.Duration), Multiplier: m}
}

// controlActuator is the actuator a control scenario's action needs: the
// environment's resolver (fault/live.Resolver) or the environment itself.
func (r Runner) controlActuator() (healthycontrol.Actuator, bool) {
	if a, ok := r.Env.Resolver().(healthycontrol.Actuator); ok {
		return a, true
	}
	a, ok := r.Env.(healthycontrol.Actuator)

	return a, ok
}

// runControl performs the scenario's control action against the window
// starting at t0 and returns its report. Any action that does not complete
// as planned fails the control (and so the episode); a surge that was raised
// is always lowered again, even when the run is cancelled meanwhile.
func (e *episodeRun) runControl(ctx context.Context, t0 time.Time, value string) (healthycontrol.Report, error) {
	c := *e.sc.Control
	rep := healthycontrol.Report{Kind: c.Kind, Service: c.Service, OffsetNS: int64(c.Offset), DurationNS: int64(c.Duration),
		Steps: []healthycontrol.Step{}, Status: healthycontrol.StatusCompleted}
	if c.Kind == healthycontrol.KindTrafficSurge {
		rep.Multiplier = healthycontrol.SurgeReplicas
	}
	if c.Kind == healthycontrol.KindNone {
		return rep, nil
	}
	act, ok := e.r.controlActuator()
	if !ok {
		return e.controlFailed(rep, fmt.Errorf("the environment has no healthy-control actuator"))
	}
	clock := e.r.Clock
	step := func(name string, at time.Time, do func(context.Context) (healthycontrol.Step, error)) error {
		if err := clock.SleepUntil(ctx, at); err != nil {
			return err
		}
		st, err := do(ctx)
		st.Action, st.RequestedAt, st.CompletedAt = name, at, clock.Now()
		st.Status = healthycontrol.StatusCompleted
		if err != nil {
			st.Status, st.Reason = healthycontrol.StatusFailed, err.Error()
		}
		rep.Steps = append(rep.Steps, st)

		return err
	}
	switch c.Kind {
	case healthycontrol.KindHarmlessRollout:
		err := step("ROLLOUT", t0.Add(c.Offset), func(ctx context.Context) (healthycontrol.Step, error) {
			ev, err := act.HarmlessRollout(ctx, c.Service, value)

			return healthycontrol.Step{Rollout: &ev}, err
		})
		if err != nil {
			return e.controlFailed(rep, err)
		}
	case healthycontrol.KindTrafficSurge:
		scale := func(n int) func(context.Context) (healthycontrol.Step, error) {
			return func(ctx context.Context) (healthycontrol.Step, error) {
				ev, err := act.ScaleTraffic(ctx, n)

				return healthycontrol.Step{Scale: &ev}, err
			}
		}
		up := step("SURGE_START", t0.Add(c.Offset), scale(healthycontrol.SurgeReplicas))
		// The surge is lowered at its planned end whatever happened to the
		// raise (a partial raise is still more traffic than planned), and on
		// a cancelled run immediately, outside the cancelled context.
		end := t0.Add(c.Offset + c.Duration)
		downCtx := ctx
		if ctx.Err() != nil {
			downCtx, end = context.WithoutCancel(ctx), clock.Now()
		}
		down := func() error {
			if err := clock.SleepUntil(downCtx, end); err != nil {
				downCtx, end = context.WithoutCancel(ctx), clock.Now()
			}
			st, err := scale(healthycontrol.TrafficReplicas)(downCtx)
			st.Action, st.RequestedAt, st.CompletedAt, st.Status = "SURGE_END", end, clock.Now(), healthycontrol.StatusCompleted
			if err != nil {
				st.Status, st.Reason = healthycontrol.StatusFailed, err.Error()
			}
			rep.Steps = append(rep.Steps, st)

			return err
		}()
		if up != nil || down != nil {
			return e.controlFailed(rep, fmt.Errorf("traffic surge: %w", errors.Join(up, down)))
		}
	}

	return rep, nil
}

func (e *episodeRun) controlFailed(rep healthycontrol.Report, err error) (healthycontrol.Report, error) {
	rep.Status, rep.Reason = healthycontrol.StatusFailed, err.Error()

	return rep, fmt.Errorf("healthy control %s: %w", rep.Kind, err)
}
