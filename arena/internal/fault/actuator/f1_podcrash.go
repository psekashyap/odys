package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ActuatorPodCrash (F1) crashes exactly one intended pod through the
// Kubernetes provider seam.
const ActuatorPodCrash = "F-POD-CRASH"

// SignalTargetPodReplaced is the effect observation of an actuator whose
// fault replaces its target instance: 1 when the Kubernetes plane shows the
// crashed pod terminated and a new pod (a new UID) in its place inside the
// window, else 0.
const SignalTargetPodReplaced = "target_pod_replaced"

var defF1 = Definition{
	ID: ActuatorPodCrash,
	Requirements: Requirements{
		Provider:  provider.KindKubernetes,
		Operation: "kubernetes.pod_crash",
		Params: map[string]ParamBound{
			"pod_count": {Min: 1, Max: 1},
		},
	},
	RecoveryMode:      fault.ControllerReconcile,
	RecoveryRationale: "A deleted pod is recreated by the workload controller, but the fault is only cleared once the controller confirms the workload is back at desired ready replicas; the target does not expire the fault by itself.",
	AffectedSignal:    "crashed_path_ops",
	// A pod crash is observed when the Kubernetes plane shows the target pod
	// terminated and replaced inside the window. Kubernetes self-heals in
	// seconds, so at low traffic no caller may hit the gap; a failed call
	// during the outage is additional evidence, not a requirement.
	ReplacementIsEffect: true,
}

func regF1() Registration {
	return Registration{Definition: defF1, New: func(env Env) fault.Actuator { return newImpl(defF1, env) }}
}
