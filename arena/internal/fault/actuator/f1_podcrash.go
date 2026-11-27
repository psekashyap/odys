package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ActuatorPodCrash (F1) crashes exactly one intended pod through the
// Kubernetes provider seam.
const ActuatorPodCrash = "F-POD-CRASH"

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
}

func regF1() Registration {
	return Registration{Definition: defF1, New: func(env Env) fault.Actuator { return newImpl(defF1, env) }}
}
