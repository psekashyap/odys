// Package healthycontrol is the no-fault control action of the Factory's
// healthy-control scenarios (episodeharness FactoryHealthyVersion,
// FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion).
//
// A healthy control measures false incidents and false actions: the world
// stays healthy for the whole window, and at the instant a fault would be
// injected one of two harmless operating events may happen instead:
//
//   - HARMLESS_ROLLOUT: a rolling update of one world service to a pod
//     template that differs from the running one only by an annotation
//     (RolloutAnnotation). The image, command, environment, resources and
//     replica count are unchanged, so the new revision behaves exactly as
//     the old one; the Deployment controller replaces the pods under its
//     default RollingUpdate strategy (maxUnavailable rounds to 0, so the
//     service always has a Ready pod).
//   - TRAFFIC_SURGE: the world's own in-cluster traffic driver
//     (TrafficDeployment) runs SurgeReplicas replicas instead of one for the
//     surge, each driving the world's own load-profile plan, so the front
//     door carries SurgeReplicas times the planned rate; then it is scaled
//     back to one replica. The planner admits a surge only when that peak
//     stays within its front-door margin of the guard's ingress ceiling.
//
// None of this is a fault: the episode plan has zero faults, the evaluator
// truth names no fault, and nothing here reaches the BrainView. The action
// and its evidence are label-side records (the episode manifest's control
// section) the evaluator scores a control with.
package healthycontrol

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// Kind is the control action of a healthy-control scenario.
type Kind string

const (
	// KindNone is the plain healthy control: no action at all.
	KindNone Kind = "NONE"
	// KindHarmlessRollout is a behaviour-preserving rolling update.
	KindHarmlessRollout Kind = "HARMLESS_ROLLOUT"
	// KindTrafficSurge is a bounded front-door traffic surge.
	KindTrafficSurge Kind = "TRAFFIC_SURGE"
)

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool {
	return k == KindNone || k == KindHarmlessRollout || k == KindTrafficSurge
}

const (
	// RolloutAnnotation is the pod-template annotation the harmless rollout
	// sets (its value names the episode run, so the rollout is a real
	// template change every time). Nothing in the runtime reads it.
	RolloutAnnotation = "arena.aiops/harmless-rollout"
	// TrafficDeployment is the world's in-cluster traffic driver
	// (worldgen renderTrafficDeployment).
	TrafficDeployment = "arena-traffic"
	// TrafficReplicas is the driver's normal replica count.
	TrafficReplicas = 1
	// SurgeReplicas is the driver's replica count during a surge: the front
	// door carries SurgeReplicas times the planned rate.
	SurgeReplicas = 2
	// MaxRolloutWait bounds the wait for a rollout (or a scale) to complete.
	MaxRolloutWait = 4 * time.Minute
)

// ServicePattern is a generated world service name.
var ServicePattern = regexp.MustCompile(`^svc-[0-9]{3}$`)

// RolloutEvidence is what a completed harmless rollout proved.
type RolloutEvidence struct {
	Service    string `json:"service"`
	Annotation string `json:"annotation"`
	Value      string `json:"value"`
	// Images are the template images before the rollout; the rollout
	// completed only when they are unchanged after it.
	Images map[string]string `json:"images"`
	// Replicas is the desired replica count (unchanged); ReadyPods the
	// serving pods Ready on the unchanged images once the rollout completed.
	Replicas  int `json:"replicas"`
	ReadyPods int `json:"ready_pods"`
	// PodsBefore and PodsAfter are the serving pod names before and after:
	// a completed rollout replaced every one of them.
	PodsBefore []string `json:"pods_before"`
	PodsAfter  []string `json:"pods_after"`
}

// ScaleEvidence is what a completed traffic-driver scale proved.
type ScaleEvidence struct {
	Deployment string `json:"deployment"`
	From       int    `json:"from"`
	To         int    `json:"to"`
	ReadyPods  int    `json:"ready_pods"`
}

// Actuator performs the control actions on the bound episode world. The live
// implementation is fault/live.Resolver; it refuses anything outside the
// episode namespace and any workload arena-ctl does not own.
type Actuator interface {
	HarmlessRollout(ctx context.Context, service, value string) (RolloutEvidence, error)
	ScaleTraffic(ctx context.Context, replicas int) (ScaleEvidence, error)
}

// Step is one recorded control action.
type Step struct {
	Action      string           `json:"action"`
	Status      string           `json:"status"`
	RequestedAt time.Time        `json:"requested_at"`
	CompletedAt time.Time        `json:"completed_at,omitzero"`
	Reason      string           `json:"reason,omitempty"`
	Rollout     *RolloutEvidence `json:"rollout,omitempty"`
	Scale       *ScaleEvidence   `json:"scale,omitempty"`
}

// Step statuses.
const (
	StatusCompleted = "COMPLETED"
	StatusFailed    = "FAILED"
)

// Report is the control record of one healthy-control episode: what was
// planned and what each action proved. Status is COMPLETED when every
// planned action completed (always for KindNone), else FAILED with the
// reason.
type Report struct {
	Kind       Kind   `json:"kind"`
	Service    string `json:"service,omitempty"`
	OffsetNS   int64  `json:"offset_ns"`
	DurationNS int64  `json:"duration_ns"`
	Multiplier int    `json:"multiplier,omitempty"`
	Steps      []Step `json:"steps"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
}

// Spec is the planned control action of a scenario.
type Spec struct {
	Kind Kind
	// Service is the rolled-out service (HARMLESS_ROLLOUT only).
	Service string
	// Offset is the action's instant from the start of the observation
	// window; Duration the surge's length (TRAFFIC_SURGE only).
	Offset   time.Duration
	Duration time.Duration
}

// Validate checks the spec is one of the three control shapes.
func (s Spec) Validate() error {
	switch s.Kind {
	case KindNone:
		if s.Service != "" || s.Offset != 0 || s.Duration != 0 {
			return fmt.Errorf("healthycontrol: a plain healthy control has no action")
		}
	case KindHarmlessRollout:
		if !ServicePattern.MatchString(s.Service) || s.Offset <= 0 || s.Duration != 0 {
			return fmt.Errorf("healthycontrol: a harmless rollout names one world service and a positive offset")
		}
	case KindTrafficSurge:
		if s.Service != "" || s.Offset <= 0 || s.Duration <= 0 {
			return fmt.Errorf("healthycontrol: a traffic surge has a positive offset and duration")
		}
	default:
		return fmt.Errorf("healthycontrol: unknown control kind %q", s.Kind)
	}

	return nil
}
